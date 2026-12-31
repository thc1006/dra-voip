/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package m04

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// TestJudgedCrash judges G0b's recorded call, 20 s long, as one that failed,
// with ua-b's packets and those that the relay made of them cut 10 s in.
func TestJudgedCrash(t *testing.T) {
	const recorded = "../../../media/g0b/testdata/m01-20261212T125517Z-5ade"
	whole, _, err := capture.ReadUDP(filepath.Join(recorded, "capture", "bridge.pcap"))
	if err != nil {
		t.Fatal(err)
	}
	top := topology.G0b()
	a, _ := top.UA("ua-a")
	b, _ := top.UA("ua-b")
	aRTP := netip.AddrPortFrom(a.IP, a.RTPPort)
	media := slices.IndexFunc(whole, func(u capture.UDP) bool { return u.Dst == aRTP })
	at := whole[media].At.Add(10 * time.Second)
	after := func(d time.Duration, drop func(capture.UDP) bool) func([]capture.UDP) []capture.UDP {
		return func(udps []capture.UDP) []capture.UDP {
			return slices.DeleteFunc(udps, func(u capture.UDP) bool { return u.At.After(at.Add(d)) && drop(u) })
		}
	}
	ofB := func(u capture.UDP) bool { return u.Src.Addr() == b.IP || u.Dst == aRTP }
	stopped := after(0, ofB)
	for _, tc := range []struct {
		name  string
		kind  string // of the judgment that failed
		exit  string // of ua-b
		udps  func([]capture.UDP) []capture.UDP
		short int // how many frames the capture lacks
		void  bool
	}{
		{name: "ua-b crashed", kind: "pass", exit: "139\n", udps: stopped, void: true},
		{name: "and its recording is short", kind: "recording-length", exit: "139\n", udps: stopped, void: true},
		{name: "ua-b exited with 0", kind: "pass", exit: "0\n", udps: stopped},
		{name: "no exit status", kind: "pass", udps: stopped},
		{name: "crosstalk too", kind: "crosstalk", exit: "139\n", udps: stopped},
		{name: "the capture lost a frame", kind: "pass", exit: "139\n", udps: stopped, short: 1},
		{name: "ua-b crashed after the call", kind: "pass", exit: "139\n", udps: slices.Clone[[]capture.UDP]},
		{name: "the relay stopped first", kind: "pass", exit: "139\n", udps: func(udps []capture.UDP) []capture.UDP {
			return after(-time.Second, func(u capture.UDP) bool { return u.Dst == aRTP })(stopped(udps))
		}},
		{name: "the relay stopped to ua-b first", kind: "pass", exit: "139\n", udps: func(udps []capture.UDP) []capture.UDP {
			return after(-time.Second, func(u capture.UDP) bool { return u.Dst == netip.AddrPortFrom(b.IP, b.RTPPort) })(stopped(udps))
		}},
		{name: "ua-a stopped with it", kind: "pass", exit: "139\n", udps: after(0, func(u capture.UDP) bool { return true })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			call := filepath.Join(dir, "call-a")
			if err := os.CopyFS(call, os.DirFS(recorded)); err != nil {
				t.Fatal(err)
			}
			udps := tc.udps(slices.Clone(whole))
			pcaptest.WriteUDP(t, filepath.Join(call, "capture", "bridge.pcap"), udps)
			n := len(udps) + tc.short
			write(t, call, map[string]string{"ua-b/out/exit-status": tc.exit, "capture/tcpdump.stderr": fmt.Sprintf(
				"tcpdump: listening on lm-media, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n%d packets captured\n%d packets received by filter\n0 packets dropped by kernel\n", n, n)})
			old := judgeCall
			t.Cleanup(func() { judgeCall = old })
			judgeCall = func(string, string, *runjson.G2) (runjson.Run, error) {
				return runjson.Run{Purpose: "formal", Verdict: &runjson.Verdict{Value: "FAIL"},
					Judgments: []runjson.Judgment{{Kind: runjson.JudgmentKind(tc.kind), Result: "fail"}}}, nil
			}
			err := Run{Dir: dir, Purpose: "formal"}.Judged("call-a", nil)
			if err == nil || strings.HasPrefix(err.Error(), "ua-b's pjsua exited with 139 and sent nothing after ") != tc.void || errors.Is(err, ErrVoid) != tc.void {
				t.Errorf("Judged() = %v, want void: %v", err, tc.void)
			}
		})
	}
}

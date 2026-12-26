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

package g0b

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g2"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

var m20Stop = baseline.Item{CaseID: "M20", Variant: "stop-relay"}

// The relay of ua-a's call is kept when that of ua-c's, which is not in the
// capture, is not known, and media after its stop still fails the run.
func TestStopRelayOneKnown(t *testing.T) {
	d, rc := recordedG2(t, m20Stop)
	r := stopRun(t, d, rc)
	if err := (labOps{d}).chooseRelay(rc, m01); err == nil {
		t.Error("chooseRelay() without a call of ua-c: no error")
	}
	var kept map[string]any
	if _, err := readTopology(filepath.Join(rc.Dir, topologyFile), &kept); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(kept["Sets"], kept["RelayUnknown"]); got != "map[ua-a:1 ua-c:1] [ua-c]" {
		t.Errorf("topology.json: sets and callers without a known relay %s; want ua-a in relay-1's set 1, and ua-c", got)
	}
	if v, failed := stopVerdict(t, rc, r); v != "FAIL" || !slices.Contains(failed, judge.NegativeArrival) {
		t.Errorf("verdict %s, failed %q; want FAIL by negative-arrival", v, failed)
	}
}

// stopRun returns rc's run.json, after its stop read the relay of ua-a's call.
func stopRun(t *testing.T, d Deps, rc RunContext) runjson.Run {
	t.Helper()
	if _, err := watchPick(t.Context(), d, rc, m01, time.Second); err == nil || !strings.Contains(err.Error(), "Pods of relay relay-1") {
		t.Fatalf("watchPick() without a Pod = %v, want that relay-1 has none", err)
	}
	return readRun(t, rc.Dir)
}

// stopVerdict is the verdict of rc's analysis, with the kinds that failed.
func stopVerdict(t *testing.T, rc RunContext, r runjson.Run) (string, []judge.Kind) {
	t.Helper()
	res, err := analyzeItem(rc.Dir, rc.Item.Item, rc.Item.Oracle)
	if err != nil {
		t.Fatal(err)
	}
	r.Judgments = nil
	var failed []judge.Kind
	for _, j := range res.Seen.Judgments {
		r.Judgments = append(r.Judgments, g0a.Judgment(j))
		if j.Result == judge.Fail {
			failed = append(failed, j.Kind)
		}
	}
	return string(g2.Verdict(r, nil, "judgment").Value), failed
}

// The run also fails when the relay of ua-c's call is not known or is the
// same. When the media ends at the stop, ua-c's call through that relay ends
// too, and the run is INVALID.
func TestStopRelayLeak(t *testing.T) {
	for _, tc := range []struct {
		name, second string
		lost, leak   bool // relay-2's NG replies are; the media goes on
		want         string
	}{
		{"ua-c's relay not known", "10.77.0.12", true, true, "FAIL"},
		{"both on relay-1", "10.77.0.11", false, true, "FAIL"},
		{"both on relay-1, no leak", "10.77.0.11", false, false, "INVALID"},
	} {
		d, rc := recordedG2(t, m20Stop)
		addSecondCall(t, rc.Dir, tc.second)
		if tc.lost {
			dropNGReplies(t, filepath.Join(rc.Dir, "capture", "bridge.pcap"), d.Topology.Relays[1])
		}
		r := stopRun(t, d, rc)
		if !tc.leak {
			stopMedia(t, rc.Dir, d.Topology.Relays[0].IP, *r.Injections[0].EMinMain)
		}
		if err := (labOps{d}).chooseRelay(rc, m01); (err != nil) != tc.lost {
			t.Fatalf("%s: chooseRelay() = %v", tc.name, err)
		}
		if v, failed := stopVerdict(t, rc, r); v != tc.want || slices.Contains(failed, judge.NegativeArrival) != tc.leak {
			t.Errorf("%s: verdict %s, failed %q; want %s", tc.name, v, failed, tc.want)
		}
	}
}

// stopMedia takes the RTP of the relay at ip after at out of the captures
// in dir.
func stopMedia(t *testing.T, dir string, ip netip.Addr, at time.Time) {
	t.Helper()
	editPCAPs(t, dir, func(seen *time.Time, data []byte) [][]byte {
		p := gopacket.NewPacket(data, layers.LayerTypeEthernet, gopacket.Default)
		udp, ok := p.Layer(layers.LayerTypeUDP).(*layers.UDP)
		if ok && seen.After(at) && udp.DstPort == 4000 && p.NetworkLayer().NetworkFlow().Src().String() == ip.String() {
			return nil
		}
		return [][]byte{data}
	})
}

// A stop that was not observed is invalid on any relay, so its run.json can
// be written without the relay of ua-c's call, or of either.
func TestStopRelayUnobserved(t *testing.T) {
	for _, none := range []bool{false, true} {
		d, rc := recordedG2(t, m20Stop)
		if none {
			dropNGReplies(t, filepath.Join(rc.Dir, "capture", "bridge.pcap"), d.Topology.Relays[0])
		} else {
			stopRun(t, d, rc)
		}
		r := readRun(t, rc.Dir)
		if err := (labOps{d}).chooseRelay(rc, m01); err == nil {
			t.Fatal("chooseRelay() without a call of ua-c: no error")
		}
		if _, err := os.Stat(filepath.Join(rc.Dir, topologyFile)); (err != nil) != none {
			t.Errorf("no relay known %v: topology.json: %v", none, err)
		}
		in := &r.Injections[0]
		in.Observed, in.NotObservedReason = false, "the relay still ran when pidwatch was ended"
		in.EMin, in.EMax, in.EMinMain, in.EMaxMain, in.WidthMs, in.FinishedAt, in.DiedEvent = nil, nil, nil, nil, nil, nil, nil
		r.Judgments = nil
		r.Files = slices.DeleteFunc(r.Files, func(f runjson.File) bool { return f.ID == "analysis" })
		if err := judgeUnobserved(&r, rc); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(r.Validate(), r.Encode(&bytes.Buffer{})); err != nil {
			t.Errorf("no relay known %v: run.json refused: %v", none, err)
		}
	}
}

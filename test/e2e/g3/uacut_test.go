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

package g3

import (
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

const (
	kamSIP = "10.77.0.10:5060"
	uaSIP  = "10.77.0.22:5060" // ua-b's
	bye    = "BYE sip:ua-b@10.77.0.22 SIP/2.0\r\nCall-ID: c1\r\nCSeq: 2 BYE\r\n\r\n"
	byeOK  = "SIP/2.0 200 OK\r\nCall-ID: c1\r\nCSeq: 2 BYE\r\n\r\n"
)

// cleanStop is how a capture ends that g0run stopped and that lost nothing.
var cleanStop = g0a.StopResult{Signaled: true, DropsKnown: true}

// udpAt is a packet from src to dst at second s.
func udpAt(s int64, src, dst, payload string) capture.UDP {
	return capture.UDP{At: time.Unix(s, 0), Src: netip.MustParseAddrPort(src), Dst: netip.MustParseAddrPort(dst), Payload: []byte(payload)}
}

// writeTap writes the capture of tap, which ended as stop says, and its
// record under run directory call.
func writeTap(t *testing.T, call, tap string, stop g0a.StopResult, udps ...capture.UDP) {
	t.Helper()
	b, err := json.Marshal(g0a.CaptureRecord{Stop: stop})
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(call, "capture", "tap-"+tap)
	labfake.WriteFiles(t, map[string]string{base + ".json": string(b)})
	pcaptest.WriteUDP(t, base+".pcap", udps)
}

func TestCutLacks(t *testing.T) {
	end := time.Unix(1060, 0)
	ok := udpAt(1001, uaSIP, kamSIP, "SIP/2.0 200 OK\r\nCall-ID: c1\r\nCSeq: 1 INVITE\r\n\r\n")
	sent := udpAt(1030, kamSIP, uaSIP, bye)
	for _, tc := range []struct {
		name string
		kam  []capture.UDP
		ua   []capture.UDP
		stop g0a.StopResult
		want string // "" when the BYE was lost
	}{
		{"lost", []capture.UDP{ok, sent}, []capture.UDP{ok}, cleanStop, ""},
		{"no BYE sent", []capture.UDP{ok}, []capture.UDP{ok}, cleanStop, "tap-lm-cp.pcap has no BYE to ua-b"},
		{"a retransmit reached ua-b", []capture.UDP{ok, sent}, []capture.UDP{ok, udpAt(1034, kamSIP, uaSIP, bye)}, cleanStop, "a BYE reached ua-b at 1970-01-01 00:17:14"},
		{"ua-b answered", []capture.UDP{ok, sent}, []capture.UDP{ok, udpAt(1034, uaSIP, kamSIP, byeOK)}, cleanStop, "was answered at 1970-01-01 00:17:14"},
		{"ua-b's own BYE was answered", []capture.UDP{ok, sent}, []capture.UDP{ok, udpAt(1035, kamSIP, uaSIP, byeOK)}, cleanStop, "was answered at"},
		{"ua-b's own BYE was lost too", []capture.UDP{ok, sent}, []capture.UDP{ok, udpAt(1035, uaSIP, kamSIP, bye)}, cleanStop, ""},
		{"another UA answered one", []capture.UDP{ok, sent}, []capture.UDP{ok, udpAt(1034, "10.77.0.24:5060", kamSIP, byeOK)}, cleanStop, ""},
		{"answered after that", []capture.UDP{ok, sent}, []capture.UDP{ok, udpAt(1061, uaSIP, kamSIP, byeOK)}, cleanStop, ""},
		{"ua-b's capture empty", []capture.UDP{ok, sent}, nil, cleanStop, "tap-lm-ua-2.pcap has no packet"},
		{"ua-b's capture broke off", []capture.UDP{ok, sent}, []capture.UDP{ok}, g0a.StopResult{DropsKnown: true}, "tap-lm-ua-2.pcap broke off"},
		{"broke off after that", []capture.UDP{ok, sent}, []capture.UDP{ok, udpAt(1061, uaSIP, kamSIP, "x")}, g0a.StopResult{DropsKnown: true}, ""},
		{"packets dropped", []capture.UDP{ok, sent}, []capture.UDP{ok}, g0a.StopResult{Signaled: true, DropsKnown: true, KernelDrops: 3}, "tap-lm-ua-2.pcap may lack packets"},
		{"drops not known", []capture.UDP{ok, sent}, []capture.UDP{ok}, g0a.StopResult{Signaled: true}, "tap-lm-ua-2.pcap may lack packets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := t.TempDir()
			writeTap(t, call, "lm-cp", cleanStop, tc.kam...)
			writeTap(t, call, "lm-ua-2", tc.stop, tc.ua...)
			checkLacks(t, cutLacks(call, "ua-b", end), tc.want)
		})
	}
	for _, file := range []string{"tap-lm-cp.pcap", "tap-lm-ua-2.pcap", "tap-lm-ua-2.json"} {
		t.Run("no "+file, func(t *testing.T) {
			call := t.TempDir()
			writeTap(t, call, "lm-cp", cleanStop, ok, sent)
			writeTap(t, call, "lm-ua-2", cleanStop, ok)
			if err := os.Remove(filepath.Join(call, "capture", file)); err != nil {
				t.Fatal(err)
			}
			// The directory has file in its name too.
			checkLacks(t, cutLacks(call, "ua-b", end), "capture/"+file)
		})
	}
}

// A packet cut short, or a cut end of the file, may have been a BYE.
func TestCutLacksShort(t *testing.T) {
	for want, cut := range map[string]func(pcap []byte) []byte{
		// The first packet's IPv4 total length, after the file's, the
		// record's and the Ethernet header, claims more than the frame holds.
		"tap-lm-ua-2.pcap has 1 packets cut short": func(b []byte) []byte { b[24+16+14+2] = 0xff; return b },
		"tap-lm-ua-2.pcap broke off at":            func(b []byte) []byte { return b[:len(b)-1] },
	} {
		call := t.TempDir()
		writeTap(t, call, "lm-cp", cleanStop, udpAt(1030, kamSIP, uaSIP, bye))
		writeTap(t, call, "lm-ua-2", cleanStop, udpAt(1030, kamSIP, uaSIP, bye), udpAt(1031, uaSIP, kamSIP, "x"), udpAt(1032, kamSIP, uaSIP, bye))
		pcap := filepath.Join(call, "capture", "tap-lm-ua-2.pcap")
		b, err := os.ReadFile(pcap)
		if err != nil {
			t.Fatal(err)
		}
		labfake.WriteFiles(t, map[string]string{pcap: string(cut(b))})
		if lacks := cutLacks(call, "ua-b", time.Unix(1060, 0)); len(lacks) == 0 || !strings.Contains(lacks[0], want) {
			t.Errorf("cutLacks() = %q, want %q first", lacks, want)
		}
	}
}

// checkLacks checks that lacks is one reason with want in it, or none with
// want "".
func checkLacks(t *testing.T, lacks []string, want string) {
	t.Helper()
	if want == "" && len(lacks) > 0 || want != "" && (len(lacks) != 1 || !strings.Contains(lacks[0], want)) {
		t.Errorf("cutLacks() = %q, want %q", lacks, want)
	}
}

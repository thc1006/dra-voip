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

package g2

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipua"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// labHops are the hops of the lab M01 call in g0b's testdata, a pjsua
// call through Kamailio with --use-timer=0 on both UAs.
func labHops(t *testing.T) [2]sipHop {
	t.Helper()
	udps, _, err := capture.ReadUDP(filepath.Join("..", "..", "media", "g0b", "testdata", "m01-20261212T125517Z-5ade", "capture", "bridge.pcap"))
	if err != nil {
		t.Fatal(err)
	}
	hops, err := hopsOf(udps, topology.G0b(), netip.MustParseAddrPort("10.77.0.10:5060"))
	if err != nil {
		t.Fatal(err)
	}
	return hops
}

func TestSessionTimers(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*[2]sipHop)
		st   capture.Stats
		want string
		// in is part of the reason, if any.
		in string
	}{
		{"pjsua without timers", func(*[2]sipHop) {}, capture.Stats{}, "holds", ""},
		{"Kamailio adds Session-Expires", func(h *[2]sipHop) { addHeader(h, 1, "INVITE ", "session-expires", "1800") }, capture.Stats{}, "fail", "from 10.77.0.10:5060 on hop 2"},
		{"compact form", func(h *[2]sipHop) {
			m, err := sipua.Parse([]byte("SIP/2.0 200 OK\r\nCSeq: 2 INVITE\r\nx: 90;refresher=uac\r\n\r\n"))
			if err != nil {
				panic(err)
			}
			h[0].msgs, h[0].from = append(h[0].msgs, m), append(h[0].from, h[0].from[0])
		}, capture.Stats{}, "fail", ""},
		{"Min-SE", func(h *[2]sipHop) { addHeader(h, 0, "INVITE ", "min-se", "90") }, capture.Stats{}, "fail", "from 10.77.0.21:5060 on hop 1"},
		{"timer supported", func(h *[2]sipHop) { addHeader(h, 1, "SIP/2.0 200", "supported", "replaces, Timer") }, capture.Stats{}, "fail", ""},
		{"timer in a list without spaces", func(h *[2]sipHop) { addHeader(h, 1, "INVITE ", "supported", "100rel,timer") }, capture.Stats{}, "fail", ""},
		{"an option that starts with timer", func(h *[2]sipHop) { addHeader(h, 1, "INVITE ", "supported", "timerx") }, capture.Stats{}, "holds", ""},
		{"timer required", func(h *[2]sipHop) { addHeader(h, 1, "INVITE ", "require", "timer") }, capture.Stats{}, "fail", ""},
		{"no 2xx", func(h *[2]sipHop) {
			h[1].msgs = slices.DeleteFunc(h[1].msgs, func(m sipua.Msg) bool {
				return strings.HasPrefix(m.Start, "SIP/2.0 200") && strings.HasSuffix(m.Get("cseq"), " INVITE")
			})
		}, capture.Stats{}, "void", ""},
		{"no INVITE", func(h *[2]sipHop) {
			h[0].msgs = slices.DeleteFunc(h[0].msgs, func(m sipua.Msg) bool { return strings.HasPrefix(m.Start, "INVITE ") })
		}, capture.Stats{}, "void", ""},
		{"frames cut short", func(*[2]sipHop) {}, capture.Stats{Truncated: 1}, "void", ""},
		{"fragments dropped", func(*[2]sipHop) {}, capture.Stats{FragmentsDropped: 1}, "void", ""},
		{"capture ends inside a record", func(*[2]sipHop) {}, capture.Stats{IncompleteTail: true}, "void", ""},
	} {
		hops := labHops(t)
		tc.edit(&hops)
		o := sessionTimers(hops, tc.st)
		if string(o.Result) != tc.want || !strings.Contains(fmt.Sprint(o.Reasons), tc.in) {
			t.Errorf("%s: %s is %s, want %s with %q: %v", tc.name, o.Kind, o.Result, tc.want, tc.in, o.Reasons)
		}
	}
}

// addHeader adds header name: v to the first message of hop i whose start
// line begins with start.
func addHeader(h *[2]sipHop, i int, start, name, v string) {
	j := slices.IndexFunc(h[i].msgs, func(m sipua.Msg) bool { return strings.HasPrefix(m.Start, start) })
	h[i].msgs[j].Hdrs = append(h[i].msgs[j].Hdrs, [2]string{name, v})
}

func TestHopsOf(t *testing.T) {
	k := netip.MustParseAddrPort("10.77.0.10:5060")
	caller := netip.MustParseAddrPort("10.77.0.21:5060")
	invite := []byte("INVITE sip:ua-b@10.77.0.22 SIP/2.0\r\nCSeq: 1 INVITE\r\n\r\n")
	udps := []capture.UDP{
		{Src: caller, Dst: k, Payload: invite},
		{Src: caller, Dst: netip.MustParseAddrPort("10.77.0.22:5060"), Payload: invite},
		{Src: netip.MustParseAddrPort("10.77.0.21:4000"), Dst: k, Payload: []byte{0x80, 0}},
		{Src: caller, Dst: k, Payload: []byte("\r\n\r\n")},
		{Src: k, Dst: caller, Payload: []byte("\r\n")},
	}
	hops, err := hopsOf(udps, topology.G0b(), k)
	if err != nil || len(hops[0].msgs) != 1 || len(hops[1].msgs) != 0 {
		t.Errorf("hopsOf: %d and %d messages, %v; want 1 and 0, no error", len(hops[0].msgs), len(hops[1].msgs), err)
	}
	if _, err := hopsOf(udps, topology.Topology{}, k); err == nil {
		t.Error("hopsOf without the UAs: no error, want one")
	}
	bad := []byte("INVITE sip:ua-b@10.77.0.22 SIP/2.0\r\nno colon\r\n\r\n")
	if _, err := hopsOf([]capture.UDP{{Src: caller, Dst: k, Payload: bad}}, topology.G0b(), k); err == nil {
		t.Error("hopsOf with a header line without a colon: no error, want one")
	}
}

func TestM15(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "media", "g0b", "testdata", "m01-20261212T125517Z-5ade", "capture", "bridge.pcap"))
	if err != nil {
		t.Fatal(err)
	}
	obs, err := M15(writeFiles(t, map[string]any{"topology.json": topology.G0b(), "capture/bridge.pcap": string(b)}))
	if err != nil || len(obs) != 1 || obs[0].Result != "holds" {
		t.Errorf("M15 of the lab call: %+v, %v; want m15-session-timers holding", obs, err)
	}
	for name, files := range map[string]map[string]any{
		"no topology.json": {"capture/bridge.pcap": string(b)},
		"no bridge.pcap":   {"topology.json": topology.G0b()},
	} {
		if obs, err := M15(writeFiles(t, files)); err == nil {
			t.Errorf("M15 with %s: %+v, no error; want one", name, obs)
		}
	}
}

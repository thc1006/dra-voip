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

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/runjson"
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
		o := sessionTimers(hops, tc.st, nil)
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
	hops, err = hopsOf([]capture.UDP{{Src: caller, Dst: k, Payload: bad}, {Src: caller, Dst: k, Payload: invite}}, topology.G0b(), k)
	if err == nil || len(hops[0].msgs) != 1 {
		t.Errorf("hopsOf with a header line without a colon, then an INVITE: %d messages, %v; want the INVITE and an error", len(hops[0].msgs), err)
	}
}

// m15Run is a judged formal run of M01 with verdict v and a whole bridge
// capture of frames frames.
func m15Run(v runjson.Verdict, frames int) runjson.Run {
	return runjson.Run{CaseID: "M01", Variant: "x", Purpose: "formal", Verdict: &v, G2: &runjson.G2{WitnessSource: "kamailio"},
		UAs:       []runjson.UA{{Name: "ua-a"}, {Name: "ua-b"}},
		Judgments: []runjson.Judgment{{ID: "pass-ua-a", Kind: "pass", Result: "holds"}},
		Files:     []runjson.File{{ID: "bridge-pcap", Path: "capture/bridge.pcap"}},
		Captures: []runjson.Capture{{ID: "bridge", Stderr: runjson.Text(fmt.Sprintf("tcpdump: listening on lab-media, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n"+
			"%d packets captured\n%[1]d packets received by filter\n0 packets dropped by kernel\n", frames))}},
		CaptureHealth: []runjson.CaptureHealth{{Capture: "bridge", Ready: runjson.Ready{OK: true}, Stop: runjson.StopHealth{OK: true}, Drops: runjson.Drops{OK: true}}}}
}

func TestM15(t *testing.T) {
	pcap := filepath.Join("..", "..", "media", "g0b", "testdata", "m01-20261212T125517Z-5ade", "capture", "bridge.pcap")
	b, err := os.ReadFile(pcap)
	if err != nil {
		t.Fatal(err)
	}
	_, st, err := capture.ReadUDP(pcap)
	if err != nil {
		t.Fatal(err)
	}
	lab := map[string]any{"topology.json": topology.G0b(), "capture/bridge.pcap": string(b)}
	// "timer " is as long as 100rel, so the records keep their lengths.
	timer := strings.ReplaceAll(string(b), "Supported: replaces, 100rel, norefersub", "Supported: replaces, timer , norefersub")
	netem := runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: []runjson.Reason{"execution/netem: the delay on ua-1 was 0 ms"}}
	for _, tc := range []struct {
		name    string
		files   map[string]any
		m01     runjson.Verdict
		result  runjson.JudgmentResult
		verdict runjson.VerdictValue
	}{
		{"holds", lab, runjson.Verdict{Value: "PASS"}, "holds", "PASS"},
		{"M01 failed", lab, runjson.Verdict{Value: "FAIL", Cause: "unknown"}, "holds", "PASS"},
		{"M01 INVALID for its netem", lab, netem, "holds", "INVALID"},
		{"timer supported", map[string]any{"topology.json": topology.G0b(), "capture/bridge.pcap": timer}, runjson.Verdict{Value: "PASS"}, "fail", "FAIL"},
		{"a capture cut by one byte", map[string]any{"topology.json": topology.G0b(), "capture/bridge.pcap": string(b[:len(b)-1])}, runjson.Verdict{Value: "PASS"}, "void", "INVALID"},
		{"no topology.json", map[string]any{"capture/bridge.pcap": string(b)}, runjson.Verdict{Value: "PASS"}, "void", "INVALID"},
		{"no bridge.pcap", map[string]any{"topology.json": topology.G0b()}, runjson.Verdict{Value: "PASS"}, "void", "INVALID"},
	} {
		r := m15Run(tc.m01, st.Frames)
		m, err := M15(writeFiles(t, tc.files), r)
		if err != nil || m.CaseID != "M15-MVP" || m.Variant != "" || m.G2 != r.G2 || len(m.Judgments) != 1 {
			t.Errorf("%s: M15 = %+v, %v; want M15-MVP without variant, M01's g2, one judgment", tc.name, m, err)
			continue
		}
		j := m.Judgments[0]
		if j.ID != "m15-session-timers" || j.Result != tc.result || m.Verdict.Value != tc.verdict || !slices.Equal(j.Evidence, []runjson.ID{"bridge-pcap"}) {
			t.Errorf("%s: judgment %+v, verdict %+v; want m15-session-timers %s on bridge-pcap, %s", tc.name, j, m.Verdict, tc.result, tc.verdict)
		}
	}
}

// run.json takes a reason once. A UA that sends an INVITE again gives the
// same one twice.
func TestObservedReasons(t *testing.T) {
	invite := `"INVITE sip:ua-b@10.77.0.22 SIP/2.0" from 10.77.0.21:5060 on hop 1 has min-se "90"`
	o := g1.NewObservation("m15-session-timers", []string{invite, invite}, []string{"the capture ends inside a record"})
	j := Observed(o, "packets", m15Run(runjson.Verdict{}, 0), "bridge-pcap", "ua-a-wav")
	want := []runjson.Reason{runjson.Reason("acceptance-limit/m15-session-timers: " + invite), "observation-requirement/m15-session-timers: the capture ends inside a record"}
	if !slices.Equal(j.Reasons, want) || !slices.Equal(j.Evidence, []runjson.ID{"bridge-pcap"}) {
		t.Errorf("Observed() = %+v, want the reasons %q and the one file the run has", j, want)
	}
}

// A bridge capture that may lack part of the call voids M15-MVP, unless
// the rest of it asks for session timers.
func TestM15CaptureNotWhole(t *testing.T) {
	invite := "INVITE sip:ua-b@10.77.0.22 SIP/2.0\r\nCSeq: 1 INVITE\r\n"
	ok := "SIP/2.0 200 OK\r\nCSeq: 1 INVITE\r\n"
	uaA, uaB, k := netip.MustParseAddrPort("10.77.0.21:5060"), netip.MustParseAddrPort("10.77.0.22:5060"), netip.MustParseAddrPort("10.77.0.10:5060")
	call := func(header, last string) string {
		file := filepath.Join(t.TempDir(), "bridge.pcap")
		pcaptest.WriteUDP(t, file, []capture.UDP{
			{Src: uaA, Dst: k, Payload: []byte(invite + header + "\r\n")}, {Src: k, Dst: uaB, Payload: []byte(invite + "\r\n")},
			{Src: uaB, Dst: k, Payload: []byte(ok + "\r\n")}, {Src: k, Dst: uaA, Payload: []byte(ok + "\r\n")},
			{Src: uaA, Dst: k, Payload: []byte("BYE sip:ua-b@10.77.0.22 SIP/2.0\r\n" + last + "\r\n\r\n")},
		})
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	whole, timers := call("", "CSeq: 2 BYE"), call("Min-SE: 90\r\n", "CSeq: 2 BYE")
	for _, tc := range []struct {
		name, pcap string
		edit       func(*runjson.Run)
		result     runjson.JudgmentResult
	}{
		{"whole", whole, func(*runjson.Run) {}, "holds"},
		{"not ready before the call", whole, func(r *runjson.Run) { r.CaptureHealth[0].Ready.OK = false }, "void"},
		{"stopped early", whole, func(r *runjson.Run) { r.CaptureHealth[0].Stop.OK = false }, "void"},
		{"dropped packets", whole, func(r *runjson.Run) { r.CaptureHealth[0].Drops.OK = false }, "void"},
		{"no health in run.json", whole, func(r *runjson.Run) { r.CaptureHealth = nil }, "void"},
		{"no counts", whole, func(r *runjson.Run) { r.Captures[0].Stderr = "" }, "void"},
		{"a record lost at the end", whole, func(r *runjson.Run) { r.Captures = m15Run(runjson.Verdict{}, 6).Captures }, "void"},
		{"a message that does not parse", call("", "no colon"), func(*runjson.Run) {}, "void"},
		{"timers, then a message that does not parse", call("Min-SE: 90\r\n", "no colon"), func(*runjson.Run) {}, "fail"},
		{"a cut capture", whole[:len(whole)-1], func(*runjson.Run) {}, "void"},
		{"timers in a cut capture", timers[:len(timers)-1], func(*runjson.Run) {}, "fail"},
	} {
		r := m15Run(runjson.Verdict{Value: "PASS"}, 5)
		tc.edit(&r)
		m, err := M15(writeFiles(t, map[string]any{"topology.json": topology.G0b(), "capture/bridge.pcap": tc.pcap}), r)
		if err != nil || m.Judgments[0].Result != tc.result {
			t.Errorf("%s: %+v, %v; want %s", tc.name, m.Judgments, err, tc.result)
		}
	}
}

func TestM15Runs(t *testing.T) {
	for name, bad := range map[string]func(*runjson.Run){"a run of M20": func(r *runjson.Run) { r.CaseID = "M20" },
		"a check run": func(r *runjson.Run) { r.Purpose = "check" }, "a run not judged": func(r *runjson.Run) { r.Verdict = nil }} {
		r := m15Run(runjson.Verdict{Value: "PASS"}, 1)
		bad(&r)
		if _, err := M15(t.TempDir(), r); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	r := m15Run(runjson.Verdict{Value: "BLOCKED"}, 1)
	r.NotStarted = []runjson.Reason{"precondition/lab: down"}
	if m, err := M15(t.TempDir(), r); err != nil || m.CaseID != "M15-MVP" || m.Verdict != r.Verdict || len(m.Judgments) > 0 {
		t.Errorf("a run that did not start: %+v, %v; want M15-MVP, its verdict and no judgment", m, err)
	}
}

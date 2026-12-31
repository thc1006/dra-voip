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

package offline

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/srtp"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// TestAnalyzeOpenCall judges ua-a's media toward ua-b in a call of 6 s
// whose capture may lack the ACK, the BYE or both. What needs the missing
// end of the call is void; RTP at a wrong address's UA and a tone that
// should not be there still fail.
func TestAnalyzeOpenCall(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	m01 := baseline.Item{CaseID: "M01", Declared: "pass"}
	wrongIP := baseline.Item{CaseID: "M20", Variant: "wrong-advertised-ip", Declared: "negative"}
	const input = " void observation-requirement/input"
	const gaps = "capture-completeness void observation-requirement/capture-continuity"
	const short = "pass fail acceptance-limit/p-percent"
	const stop = "capture-completeness void observation-requirement/capture-stop"
	void := []string{gaps, "pass" + input, "own-frequency" + input, "crosstalk" + input}
	echo := []string{gaps, short, "own-frequency fail content/own-frequency", "crosstalk" + input}
	leak := []string{"negative-arrival fail acceptance-limit/d-dir", "negative-audio fail content/negative-audio"}
	for _, tc := range []struct {
		name  string
		item  baseline.Item
		hears string // whose tone ua-b gets
		lacks string
		// The recording is silent from and to these seconds.
		silent [2]int
		want   []string
	}{
		{"M01", m01, "ua-a", "", [2]int{}, []string{"pass holds", "own-frequency holds", "crosstalk holds"}},
		{"M01, no ACK", m01, "ua-a", "ACK", [2]int{}, void},
		{"M01, no BYE", m01, "ua-a", "BYE", [2]int{}, append([]string{stop}, void[1:]...)},
		{"M01, neither", m01, "ua-a", "ACK BYE", [2]int{}, append([]string{stop}, void[1:]...)},
		{"silent from 3 s", m01, "ua-a", "", [2]int{3, 7}, []string{short, "own-frequency holds", "crosstalk holds"}},
		{"silent from 3 s, no ACK", m01, "ua-a", "ACK", [2]int{3, 7}, []string{gaps, short, "own-frequency" + input, "crosstalk" + input}},
		{"silent from 3 s, no BYE", m01, "ua-a", "BYE", [2]int{3, 7}, append([]string{stop}, void[1:]...)},
		{"silent up to 3 s", m01, "ua-a", "", [2]int{0, 3}, []string{short, "own-frequency holds", "crosstalk holds"}},
		{"silent up to 3 s, no ACK", m01, "ua-a", "ACK", [2]int{0, 3}, void},
		{"silent up to 3 s, no BYE", m01, "ua-a", "BYE", [2]int{0, 3}, []string{stop, short, "own-frequency" + input, "crosstalk" + input}},
		{"silent from 3 s, neither", m01, "ua-a", "ACK BYE", [2]int{3, 7}, append([]string{stop}, void[1:]...)},
		{"silent, neither", m01, "ua-a", "ACK BYE", [2]int{0, 7}, []string{stop, short, "own-frequency" + input, "crosstalk" + input}},
		{"echo", m01, "ua-b", "", [2]int{}, []string{short, "own-frequency fail content/own-frequency", "crosstalk holds"}},
		{"echo, no ACK", m01, "ua-b", "ACK", [2]int{}, echo},
		{"echo, no BYE", m01, "ua-b", "BYE", [2]int{}, append([]string{stop}, echo[1:]...)},
		{"echo, neither", m01, "ua-b", "ACK BYE", [2]int{}, append([]string{stop}, echo[1:]...)},
		{"wrong address", wrongIP, "", "", [2]int{}, []string{"negative-arrival holds", "negative-audio" + input, "sender-evidence holds"}},
		{"wrong address, no ACK", wrongIP, "", "ACK", [2]int{}, []string{"negative-audio" + input, "sender-evidence" + input, gaps}},
		{"wrong address, no BYE", wrongIP, "", "BYE", [2]int{}, []string{"negative-audio" + input, "sender-evidence" + input, stop}},
		{"leak", wrongIP, "ua-a", "", [2]int{}, append(slices.Clone(leak), "sender-evidence holds")},
		{"leak, no ACK", wrongIP, "ua-a", "ACK", [2]int{}, append(slices.Clone(leak), "sender-evidence"+input, gaps)},
		{"leak, no BYE", wrongIP, "ua-a", "BYE", [2]int{}, append(slices.Clone(leak), "sender-evidence"+input, stop)},
	} {
		in := openCall(t, p, tc.hears, tc.lacks)
		if tc.silent != [2]int{} {
			name := filepath.Join(in.Dir, "ua-b", "out", "rec.wav")
			_, s, err := wav.Read(name)
			if err != nil {
				t.Fatal(err)
			}
			clear(s[tc.silent[0]*8000 : min(tc.silent[1]*8000, len(s))])
			if err := wav.Write(name, 8000, s); err != nil {
				t.Fatal(err)
			}
		}
		in.Oracle, in.Item = p, tc.item
		res, err := Analyze(in)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var got []string
		for _, j := range res.Analysis.Judgments {
			if j.Direction.To != "ua-b" || !slices.Contains([]judge.Kind{judge.Pass, judge.OwnFrequency, judge.Crosstalk,
				judge.NegativeArrival, judge.NegativeAudio, judge.SenderEvidence, judge.CaptureCompleteness}, j.Kind) {
				continue
			}
			s := fmt.Sprintf("%s %s", j.Kind, j.Result)
			if len(j.Reasons) > 0 {
				s += " " + string(judge.KeyOf(j.Reasons[0]))
			}
			got = append(got, s)
			if j.Result == judge.Fail && (j.EvidenceFrom.IsZero() || j.EvidenceTo.Before(j.EvidenceFrom)) {
				t.Errorf("%s: %s fails on evidence from %v to %v", tc.name, j.Kind, j.EvidenceFrom, j.EvidenceTo)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: judgments %q, want %q", tc.name, got, tc.want)
		}
		if tc.lacks != "" && res.Outcome.Holds {
			t.Errorf("%s: the item holds", tc.name)
		}
	}
}

// run.json takes the judgments of a call whose capture has no BYE.
func TestJudgeRunNoBYE(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	in := openCall(t, p, "ua-a", "BYE")
	in.Oracle, in.Item = p, baseline.Item{CaseID: "M01", Declared: "pass"}
	r, _, _, _, err := load(Input{Dir: in.Dir, Topology: in.Topology})
	if err != nil {
		t.Fatal(err)
	}
	c, h := r.Captures[0], r.CaptureHealth[0]
	c.ID, h.Capture = "tap-cp", "tap-cp"
	r.Captures, r.CaptureHealth = append(r.Captures, c), append(r.CaptureHealth, h)
	g0a.AddIncomplete(&r, h.Capture)
	if err := g0a.WriteRunJSON(in.Dir, r); err != nil {
		t.Fatal(err)
	}
	if _, err := JudgeRun(in.Dir, func(baseline.Item) (Result, error) { return Analyze(in) }, nil); err != nil {
		t.Error(err)
	}
}

// run.json also takes a packet that reaches ua-b after a port block in a
// call whose capture has no BYE, and the leak fails.
func TestJudgeRunLeakNoBYE(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	run, pcaps, udps := portBlockG0b(t)
	udps["tap-ua-2"][1].At = udps["tap-ua-2"][1].At.Add(time.Second) // past the relay's d_dir
	c, h := run.Captures[0], run.CaptureHealth[0]
	h.Stop.OK, h.Stop.IntervalEnd = false, nil
	for _, pt := range pcaps {
		c.ID, h.Capture = runjson.ID(pt.ID), runjson.ID(pt.ID)
		run.Captures, run.CaptureHealth = append(run.Captures, c), append(run.CaptureHealth, h)
		g0a.AddIncomplete(&run, h.Capture)
	}
	in := g0bRunDir(t, run, pcaps, udps)
	in.Oracle, in.Item = p, baseline.Item{CaseID: "M20", Variant: "port-block", Declared: "negative"}
	if _, err := JudgeRun(in.Dir, func(baseline.Item) (Result, error) { return Analyze(in) }, nil); err != nil {
		t.Fatal(err)
	}
	r, _, _, _, err := load(Input{Dir: in.Dir, Topology: in.Topology})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(r.Judgments, func(j runjson.Judgment) bool { return j.Kind == runjson.JudgmentKind(judge.NegativeArrival) })
	if i < 0 || r.Judgments[i].Result != runjson.JudgmentResult(judge.Fail) {
		t.Errorf("negative-arrival is not a fail in run.json: %+v", r.Judgments)
	}
}

// TestAnalyzeUnwhole judges a call in which one tap, tap, may have
// missed packets. That tap's packet and RTCP checks are void, naming it;
// the other taps' hold, or fail on a packet sent past the relay.
func TestAnalyzeUnwhole(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	drop := func(c *runjson.Capture, h *runjson.CaptureHealth) { c.KernelDrops, h.Drops.OK = new(1), false }
	short := func(c *runjson.Capture, h *runjson.CaptureHealth) {
		c.Lost, h.Drops.OK = "has 1 frames cut short", false
	}
	stop := func(c *runjson.Capture, h *runjson.CaptureHealth) { c.Stop.ExitCode, h.Stop.OK = 1, false }
	late := func(c *runjson.Capture, h *runjson.CaptureHealth) {
		c.Start = h.Ready.CallStartAt.Add(time.Millisecond)
		h.Ready.ListeningAt, h.Ready.OK = &c.Start, false
	}
	gap := func(c *runjson.Capture, h *runjson.CaptureHealth) {
		h.Continuity = runjson.Continuity{Control: "ua-b rtp", Gaps: []runjson.Gap{{From: c.Start, To: c.End}}}
	}
	empty := func(c *runjson.Capture, h *runjson.CaptureHealth) {
		c.LastPacketAt, h.Stop.OK = nil, false
		h.Ready.InviteAndOK, h.Ready.RTPBothWays, h.Ready.OK = false, false, false
	}
	asIs := func(*runjson.Capture, *runjson.CaptureHealth) {}
	const notOK = ": not ok in run.json"
	for _, tc := range []struct {
		tap    string
		edit   func(*runjson.Capture, *runjson.CaptureHealth)
		direct bool   // relay-1's tap has a packet from UA to UA
		why    string // of the void at tap; none if empty
	}{
		{"tap-ua-1", asIs, false, ""},
		{"tap-ua-1", drop, false, "observation-requirement/capture-drops: tap-ua-1" + notOK},
		{"tap-ua-1", short, false, "observation-requirement/capture-drops: tap-ua-1" + notOK},
		{"tap-ua-1", late, false, "observation-requirement/capture-ready: tap-ua-1" + notOK},
		{"tap-ua-1", stop, false, "observation-requirement/capture-stop: tap-ua-1" + notOK},
		{"tap-ua-1", gap, false, "observation-requirement/capture-continuity: tap-ua-1: no control packet from "},
		{"tap-ua-1", empty, false, "observation-requirement/capture-ready: tap-ua-1" + notOK},
		{"tap-cp", empty, false, "observation-requirement/input: the capture has no message with the offer"},
		{"tap-cp", drop, false, "observation-requirement/capture-drops: tap-cp" + notOK},
		{"tap-cp", stop, false, "observation-requirement/capture-stop: tap-cp" + notOK},
		{"tap-ua-1", asIs, true, ""},
		{"tap-ua-1", drop, true, "observation-requirement/capture-drops: tap-ua-1" + notOK},
		{"tap-worker-b", asIs, false, ""},
		{"tap-worker-b", drop, false, "observation-requirement/capture-ready: tap-worker-b" + notOK +
			"; observation-requirement/capture-stop: tap-worker-b" + notOK + "; observation-requirement/capture-drops: tap-worker-b" + notOK},
		{"tap-worker-b", late, false, "observation-requirement/capture-ready: tap-worker-b" + notOK},
		{"tap-worker-b", stop, false, "observation-requirement/capture-ready: tap-worker-b" + notOK},
		{"tap-worker-a", drop, false, "observation-requirement/capture-drops: tap-worker-a" + notOK},
		{"tap-worker-a", short, true, "observation-requirement/capture-drops: tap-worker-a" + notOK},
		{"tap-worker-a", drop, true, "observation-requirement/capture-drops: tap-worker-a" + notOK},
		{"tap-worker-a", late, false, "observation-requirement/capture-ready: tap-worker-a" + notOK},
		{"tap-worker-a", stop, false, "observation-requirement/capture-stop: tap-worker-a" + notOK},
		{"tap-worker-a", empty, false, "observation-requirement/capture-ready: tap-worker-a" + notOK},
	} {
		in := openCall(t, p, "ua-a", "")
		in.Oracle, in.Item = p, baseline.Item{CaseID: "crosstalk"}
		in.Points = append(slices.Clone(in.Points), Point{ID: "tap-worker-b", Path: "capture/worker-b.pcap"})
		in.HostPoints["relay-2"] = "tap-worker-b"
		r, _, _, _, err := load(Input{Dir: in.Dir, Topology: in.Topology})
		if err != nil {
			t.Fatal(err)
		}
		// Kamailio's tap is whole; a relay's has RTP and no SIP.
		c, h := r.Captures[0], r.CaptureHealth[0]
		c.ID, h.Capture = "tap-cp", "tap-cp"
		r.Captures, r.CaptureHealth = append(r.Captures, c), append(r.CaptureHealth, h)
		a := &r.CaptureHealth[slices.IndexFunc(r.CaptureHealth, func(h runjson.CaptureHealth) bool { return h.Capture == "tap-worker-a" })].Ready
		a.CarriesSIP, a.InviteAndOK, a.RTPBothWays = false, false, true
		// relay-2's tap is idle: one packet, and none of the call.
		c.ID, h.Capture = "tap-worker-b", "tap-worker-b"
		h.Ready.CarriesSIP, h.Ready.InviteAndOK, h.Ready.RTPBothWays, h.Ready.OK = false, false, false, false
		c.LastPacketAt, h.Stop.OK = new(h.Ready.CallStartAt.Add(time.Millisecond)), false
		r.Captures, r.CaptureHealth = append(r.Captures, c), append(r.CaptureHealth, h)
		writePcap(t, in.Dir, "capture/worker-b.pcap", []capture.UDP{{At: r.Start, Src: netip.MustParseAddrPort("10.77.0.10:5060"), Dst: netip.MustParseAddrPort("10.77.0.12:5060")}})
		if tc.direct {
			writePcap(t, in.Dir, "capture/worker-a.pcap", []capture.UDP{{At: r.Start, Src: netip.MustParseAddrPort("10.77.0.21:4000"), Dst: netip.MustParseAddrPort("10.77.0.22:4000")}})
		}
		i := slices.IndexFunc(r.Captures, func(c runjson.Capture) bool { return string(c.ID) == tc.tap })
		tc.edit(&r.Captures[i], &r.CaptureHealth[i])
		if r.Captures[i].LastPacketAt == nil {
			pt := slices.IndexFunc(in.Points, func(p Point) bool { return p.ID == tc.tap })
			writePcap(t, in.Dir, in.Points[pt].Path, nil)
		}
		for _, h := range r.CaptureHealth {
			if !h.Whole() {
				g0a.AddIncomplete(&r, h.Capture)
			}
		}
		if err := g0a.WriteRunJSON(in.Dir, r); err != nil {
			t.Fatal(err)
		}
		res, err := Analyze(in)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, j := range res.Analysis.Judgments {
			// The call's SDPs have no a=rtcp.
			if j.Kind != judge.Packets && j.Kind != judge.RTCP || len(j.Reasons) > 0 && judge.KeyOf(j.Reasons[0]) == judge.ObservationRTCPAttr {
				continue
			}
			n++
			want, why := judge.Holds, ""
			// Without an SDP a check has no tap.
			if tc.why != "" && (j.Evidence == nil || j.Evidence[0] == tc.tap) {
				want, why = judge.Void, tc.why
			}
			if tc.direct && j.Kind == judge.Packets && j.Evidence[0] == "tap-worker-a" {
				want, why = judge.Fail, "content/packets: 1 direct between the UAs"
			}
			if j.Result != want || !strings.HasPrefix(strings.Join(j.Reasons, "; "), why) || why == "" && j.Reasons != nil {
				t.Errorf("%s, want %q: %s at %s is %s %q", tc.tap, tc.why, j.Kind, j.Evidence[0], j.Result, j.Reasons)
			}
		}
		if n < 2 {
			t.Errorf("%s: %d packets and rtcp judgments", tc.tap, n)
		}
	}
}

// But for the gaps row, relay-2's tap was not ready. A check there then holds
// only if the first call's SDPs name relay-1, or each relay there has the
// wrong address, and a second call by relay-2 has RTP there to both its ports.
func TestVoidUnseen(t *testing.T) {
	type relays = []topology.Relay
	r1, r2 := topology.G0b().Relays[0], topology.G0b().Relays[1]
	off, set := r2, r2
	off.IP, set.Name, set.MediaMin, set.MediaMax = g0a.WrongAdvertisedIP, "relay-2-set-3", 30000, 30255
	by := func(caller, callee string) callLegs {
		at := func(s string) judge.Endpoint { return judge.Endpoint{RTP: netip.MustParseAddrPort(s)} }
		return callLegs{Legs: judge.Legs{RelayForCaller: at(caller), RelayForCallee: at(callee)}}
	}
	by1, by2 := by("10.77.0.11:20000", "10.77.0.11:20002"), by("10.77.0.12:20000", "10.77.0.12:20002")
	wrong, bySet := by("192.0.2.1:20000", "192.0.2.1:20002"), by("10.77.0.12:30000", "10.77.0.12:30002")
	at := func(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }
	notReady := []runjson.CaptureHealth{{Capture: "tap-worker-b", Drops: runjson.Drops{OK: true}}}
	gaps := []runjson.CaptureHealth{{Capture: "tap-worker-b", Ready: runjson.Ready{OK: true}, Stop: runjson.StopHealth{OK: true}, Drops: runjson.Drops{OK: true},
		Continuity: runjson.Continuity{Gaps: []runjson.Gap{{From: at(0), To: at(1)}, {From: at(2), To: at(3)}}}}}
	for _, tc := range []struct {
		name        string
		hs          []runjson.CaptureHealth
		here        relays // at the tap
		first, call callLegs
		to          []judge.Endpoint // where the tap's RTP went
		want        judge.Result
	}{
		{"idle", notReady, relays{r2}, by1, by1, nil, judge.Holds},
		{"no health", nil, relays{r2}, by1, by1, nil, judge.Void},
		{"no SDP", notReady, relays{r2}, callLegs{}, callLegs{}, nil, judge.Void},
		{"caller by relay-2", notReady, relays{r2}, by("10.77.0.12:20000", "10.77.0.11:20002"), by1, nil, judge.Void},
		{"callee by relay-2", notReady, relays{r2}, by("10.77.0.11:20000", "10.77.0.12:20002"), by1, nil, judge.Void},
		{"wrong address", notReady, relays{off}, wrong, wrong, nil, judge.Holds},
		{"wrong address in the SDPs only", notReady, relays{r2}, wrong, wrong, nil, judge.Void},
		{"two relays, idle", notReady, relays{r2, set}, by1, by1, nil, judge.Holds},
		{"two relays, call by the second", notReady, relays{r2, set}, bySet, bySet, nil, judge.Void},
		{"two relays, the first with the wrong address", notReady, relays{off, set}, wrong, wrong, nil, judge.Void},
		{"two relays, the second with the wrong address", notReady, relays{set, off}, wrong, wrong, nil, judge.Void},
		{"second call, gaps before and after it", gaps, relays{r2}, by2, by2, nil, judge.Holds},
		{"second call, no RTP", notReady, relays{r2}, by1, by2, nil, judge.Void},
		{"second call, the caller's RTP", notReady, relays{r2}, by1, by2, []judge.Endpoint{by2.RelayForCaller}, judge.Void},
		{"second call, the callee's RTP", notReady, relays{r2}, by1, by2, []judge.Endpoint{by2.RelayForCallee}, judge.Void},
		{"second call", notReady, relays{r2}, by1, by2, []judge.Endpoint{by2.RelayForCaller, by2.RelayForCallee}, judge.Holds},
	} {
		// relay-2 always sends to both UAs.
		seen := []rtp.Leg{{Key: rtp.Key{Src: by2.RelayForCaller.RTP}}, {Key: rtp.Key{Src: by2.RelayForCallee.RTP}}}
		for _, to := range tc.to {
			seen = append(seen, rtp.Leg{Key: rtp.Key{Dst: to.RTP}})
		}
		s := sights{legs: map[string][]rtp.Leg{"tap-worker-b": seen},
			hosts: map[string]string{"relay-1": "tap-worker-a", "relay-2": "tap-worker-b", "relay-2-set-3": "tap-worker-b"}}
		top := topology.Topology{Relays: append(relays{r1}, tc.here...)}
		for _, ran := range []bool{true, false} {
			want := tc.want
			// A tap that was not ready must have run through the calls.
			if !ran && len(tc.hs) > 0 && !tc.hs[0].Ready.OK {
				want = judge.Void
			}
			js := []judge.Judgment{{Direction: judge.Direction{CallID: "2"}, Kind: judge.Packets, Result: judge.Holds, Evidence: []string{"tap-worker-b"}}}
			voidUnseen(tc.hs, js, top, s, func(string) bool { return ran }, "1", map[string]judge.Interval{"1": {From: at(0), To: at(1)}, "2": {From: at(1), To: at(2)}}, map[string]callLegs{"1": tc.first, "2": tc.call})
			if j := js[0]; j.Result != want || (j.Reasons == nil) != (want == judge.Holds) {
				t.Errorf("%s, ran through %t: %s %q, want %s", tc.name, ran, j.Result, j.Reasons, want)
			}
		}
	}
}

// The health of a tap is about the run's first call. When relay-1 carries
// that call and its tap was not ready, nothing at the tap holds, though a
// second call by relay-2 passes it by.
func TestAnalyzeFirstCall(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	in := openCall(t, p, "ua-a", "")
	in.Oracle, in.Item = p, baseline.Item{CaseID: "crosstalk", Variant: "different-relay"}
	r, _, _, _, err := load(Input{Dir: in.Dir, Topology: in.Topology})
	if err != nil {
		t.Fatal(err)
	}
	h := &r.CaptureHealth[slices.IndexFunc(r.CaptureHealth, func(h runjson.CaptureHealth) bool { return h.Capture == "tap-worker-a" })]
	h.Ready.InviteAndOK, h.Ready.RTPBothWays, h.Ready.OK = false, false, false
	g0a.AddIncomplete(&r, h.Capture)
	// ua-b calls ua-a back.
	in.Topology.Sets["ua-b"], in.HostPoints["relay-2"] = 2, "tap-worker-b"
	in.Points = append(in.Points, Point{ID: "tap-worker-b", Path: "capture/worker-b.pcap"})
	writePcap(t, in.Dir, "capture/worker-b.pcap", nil)
	r.Resolved.CallIDs, r.Events.Calls = append(r.Resolved.CallIDs, "second@ua-b"), 2
	ofSecond := strings.NewReplacer("a19b3c@ua-a", "second@ua-b", "ua-a", "ua-b", "ua-b", "ua-a", "10.77.0.21", "10.77.0.22", "10.77.0.22", "10.77.0.21", "10.77.0.11", "10.77.0.12")
	for _, d := range r.Directions {
		d.CallID, d.From, d.To = "second@ua-b", runjson.Name(ofSecond.Replace(string(d.From))), runjson.Name(ofSecond.Replace(string(d.To)))
		r.Directions = append(r.Directions, d)
	}
	sip, _, err := capture.ReadUDP(filepath.Join(in.Dir, in.Points[0].Path))
	if err := errors.Join(err, g0a.WriteRunJSON(in.Dir, r)); err != nil {
		t.Fatal(err)
	}
	for _, u := range sip {
		u.Src, u.Dst = netip.MustParseAddrPort(ofSecond.Replace(u.Src.String())), netip.MustParseAddrPort(ofSecond.Replace(u.Dst.String()))
		u.Payload = []byte(ofSecond.Replace(string(u.Payload)))
		sip = append(sip, u)
	}
	writePcap(t, in.Dir, in.Points[0].Path, sip)
	answered := sip[3].At // the 200 OK reaches ua-a
	var media []capture.UDP
	for from, to := range map[string]string{"10.77.0.21:4000": "10.77.0.11:20000", "10.77.0.22:4000": "10.77.0.11:20002"} {
		media = append(media, capture.UDP{At: answered.Add(time.Second), Src: netip.MustParseAddrPort(from), Dst: netip.MustParseAddrPort(to), Payload: append([]byte{0x80, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 7}, make([]byte, 160)...)})
	}
	writePcap(t, in.Dir, "capture/worker-a.pcap", media)
	res, err := Analyze(in)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, j := range res.Analysis.Judgments {
		if j.Kind == judge.Packets && slices.Contains(j.Evidence, "tap-worker-a") {
			got = append(got, j.Direction.CallID+" "+string(j.Result))
		}
	}
	if want := []string{"a19b3c@ua-a void", "second@ua-b void"}; !slices.Equal(got, want) {
		t.Errorf("packets at relay-1's tap: %q, want %q", got, want)
	}
}

// TestAnalyzeReturnDropped judges a call whose caller's NAT drops the RTP
// to it: ua-b hears ua-a, and ua-a hears nothing.
func TestAnalyzeReturnDropped(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	n, inner, err := nat.Behind(topology.G0b(), "ua-a", nat.Rewrite)
	if err != nil {
		t.Fatal(err)
	}
	n.DropReturn = netip.AddrPortFrom(inner.IP, inner.RTPPort)
	const there, back = "pass holds, own-frequency holds, crosstalk holds", "negative-arrival holds, negative-audio holds, path holds"
	const all = 1000
	for _, tc := range []struct {
		name        string
		leak, whole bool // ua-b's RTP inside the NAT; that capture is whole
		tone        bool // ua-b's in ua-a's recording
		silent      bool // ua-b's recording
		on          int  // of ua-b's packets, how many the relay sends on
		netem       time.Duration
		there, back string
	}{
		{"one way", false, true, false, false, all, 0, there, back},
		{"one way under netem", false, true, false, false, all, 220 * time.Millisecond, there, back},
		{"RTP inside", true, true, false, false, all, 0, there, "negative-arrival fail, negative-audio holds, path holds"},
		{"RTP inside a cut capture", true, false, false, false, all, 0, there, "negative-arrival fail, negative-audio holds, capture-completeness void, path holds"},
		{"a cut capture", false, false, false, false, all, 0, there, "negative-audio holds, capture-completeness void, path holds"},
		{"ua-a hears ua-b", false, true, true, false, all, 0, there, "negative-arrival holds, negative-audio fail, path holds"},
		{"ua-b hears nothing", false, true, false, true, all, 0, "pass fail, own-frequency holds, crosstalk holds", back},
		{"the relay sends nothing on", false, true, false, false, 0, 0, there, "negative-arrival holds, negative-audio holds, path fail"},
		{"the relay stops midway", false, true, false, false, 150, 0, there, "negative-arrival holds, negative-audio holds, path fail"},
	} {
		in := openCall(t, p, "ua-a", "")
		rec := func(ua string) string { return filepath.Join(in.Dir, ua, "out", "rec.wav") }
		_, s, err := wav.Read(rec("ua-b"))
		if err != nil {
			t.Fatal(err)
		}
		clear(s)
		if tc.silent {
			err = wav.Write(rec("ua-b"), 8000, s)
		}
		if tc.tone {
			s = tone.Sine(p.Tone.Frequencies[1], float64(p.Tone.Amplitude), 0, 8000, len(s))
		}
		if err := errors.Join(err, os.CopyFS(filepath.Dir(rec("ua-a")), os.DirFS(filepath.Dir(rec("ua-b")))), wav.Write(rec("ua-a"), 8000, s)); err != nil {
			t.Fatal(err)
		}
		insideNAT(t, &in, inner.IP, tc.leak, tc.whole)
		answer(t, in, tc.on, tc.netem)
		in.Oracle, in.NAT, in.Topology = p, &n, g0a.WithUA(in.Topology, inner)
		in.Netem = map[string]time.Duration{"ua-a": tc.netem}
		in.Item = baseline.Item{CaseID: "N02", Variant: "return-dropped", Declared: "negative"}
		res, err := Analyze(in)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got := map[string][]string{}
		for _, j := range res.Analysis.Judgments {
			if slices.Contains([]judge.Kind{judge.Pass, judge.OwnFrequency, judge.Crosstalk, judge.NegativeArrival, judge.NegativeAudio, judge.CaptureCompleteness, judge.Path}, j.Kind) {
				got[j.Direction.To] = append(got[j.Direction.To], fmt.Sprintf("%s %s", j.Kind, j.Result))
			}
		}
		if a, b := strings.Join(got["ua-a"], ", "), strings.Join(got["ua-b"], ", "); a != tc.back || b != tc.there {
			t.Errorf("%s: to ua-a %q, to ua-b %q; want %q and %q", tc.name, a, b, tc.back, tc.there)
		}
	}
}

// insideNAT puts the caller of in's call at inner, behind a NAT whose
// inside it adds as a capture point, whole or not, that sees it. With leak
// a packet of the callee's reached it there.
func insideNAT(t *testing.T, in *Input, inner netip.Addr, leak, whole bool) {
	t.Helper()
	outer := netip.MustParseAddr("10.77.0.21")
	var inside []capture.UDP
	for _, p := range in.Points[:2] { // Kamailio's tap and the caller's
		udps, _, err := capture.ReadUDP(filepath.Join(in.Dir, p.Path))
		if err != nil {
			t.Fatal(err)
		}
		for i, u := range udps {
			u.Payload = bytes.ReplaceAll(u.Payload, []byte(outer.String()), []byte(inner.String()))
			udps[i] = u
			switch outer {
			case u.Src.Addr():
				u.Src = netip.AddrPortFrom(inner, u.Src.Port())
			case u.Dst.Addr():
				u.Dst = netip.AddrPortFrom(inner, u.Dst.Port())
			default:
				continue
			}
			inside = append(inside, u)
		}
		writePcap(t, in.Dir, p.Path, udps)
	}
	if leak {
		u := inside[len(inside)-1]
		u.Src, u.Dst = u.Dst, u.Src
		inside = append(inside, u)
	}
	slices.SortStableFunc(inside, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
	writePcap(t, in.Dir, NATPoints[1].Path, inside)
	in.Points, in.HostPoints["ua-a"] = append(slices.Clone(in.Points), NATPoints[1]), NATPoints[1].ID
	in.HostPoints[NATHost] = "tap-ua-1"
	r, _, _, _, err := load(Input{Dir: in.Dir, Topology: in.Topology})
	if err != nil {
		t.Fatal(err)
	}
	c, h := r.Captures[0], r.CaptureHealth[0]
	c.ID, h.Capture = g0a.NATInsideID, g0a.NATInsideID
	if !whole {
		c.Stop.ExitCode, h.Stop.OK = 1, false
	}
	r.Captures, r.CaptureHealth = append(r.Captures, c), append(r.CaptureHealth, h)
	if !whole {
		g0a.AddIncomplete(&r, h.Capture)
	}
	if err := g0a.WriteRunJSON(in.Dir, r); err != nil {
		t.Fatal(err)
	}
}

// answer has ua-b send as ua-a does in in's call, and the relay send the
// first n packets of it on to ua-a's NAT, where netem has them late.
func answer(t *testing.T, in Input, n int, netem time.Duration) {
	t.Helper()
	var taps [2][]capture.UDP
	for i, p := range in.Points[1:3] {
		var err error
		if taps[i], _, err = capture.ReadUDP(filepath.Join(in.Dir, p.Path)); err != nil {
			t.Fatal(err)
		}
	}
	for i, u := range taps[0] {
		u.Src, u.Dst = netip.MustParseAddrPort("10.77.0.22:4000"), netip.MustParseAddrPort("10.77.0.11:20002")
		taps[1] = append(taps[1], u)
		if i < n {
			u.At = u.At.Add(time.Millisecond + netem)
			u.Src, u.Dst = netip.MustParseAddrPort("10.77.0.11:20000"), netip.MustParseAddrPort("10.77.0.21:4000")
			taps[0] = append(taps[0], u)
		}
	}
	for i, p := range in.Points[1:3] {
		slices.SortStableFunc(taps[i], func(a, b capture.UDP) int { return a.At.Compare(b.At) })
		writePcap(t, in.Dir, p.Path, taps[i])
	}
}

// The tap of a worker without a relay may be not ready only if it saw no
// RTP, dropped nothing, and the call's SDPs name a relay elsewhere.
func TestVoidUnseenNoHost(t *testing.T) {
	leg := func(caller, callee string) callLegs {
		at := func(s string) judge.Endpoint { return judge.Endpoint{RTP: netip.MustParseAddrPort(s)} }
		return callLegs{Legs: judge.Legs{RelayForCaller: at(caller), RelayForCallee: at(callee)}}
	}
	by1 := leg("10.77.0.11:20000", "10.77.0.11:20002")
	rtpSeen := []rtp.Leg{{Key: rtp.Key{Src: netip.MustParseAddrPort("10.77.0.21:4000"), Dst: netip.MustParseAddrPort("10.77.0.12:20000")}}}
	for _, tc := range []struct {
		name   string
		noHost []string
		drops  bool // the tap's drops are ok
		call   callLegs
		saw    []rtp.Leg
		want   judge.Result
	}{
		{"no RTP", []string{"tap-worker-b"}, true, by1, nil, judge.Holds},
		{"RTP", []string{"tap-worker-b"}, true, by1, rtpSeen, judge.Void},
		{"dropped packets", []string{"tap-worker-b"}, false, by1, nil, judge.Void},
		{"no SDP", []string{"tap-worker-b"}, true, callLegs{}, nil, judge.Void},
		{"SDPs with an unknown relay for the caller", []string{"tap-worker-b"}, true, leg("10.77.0.13:20000", "10.77.0.11:20002"), nil, judge.Void},
		{"SDPs with an unknown relay for the callee", []string{"tap-worker-b"}, true, leg("10.77.0.11:20000", "10.77.0.13:20002"), nil, judge.Void},
		{"SDPs with another port of relay-1", []string{"tap-worker-b"}, true, leg("10.77.0.11:9", "10.77.0.11:20002"), nil, judge.Void},
		{"SDPs with a relay whose tap is not known", []string{"tap-worker-b"}, true, leg("10.77.0.12:20000", "10.77.0.12:20002"), nil, judge.Void},
		{"another tap", []string{"tap-worker-c"}, true, by1, nil, judge.Void},
	} {
		_, s, err := points(Input{NoHost: tc.noHost})
		if err != nil {
			t.Fatal(err)
		}
		s.legs["tap-worker-b"], s.hosts = tc.saw, map[string]string{"relay-1": "tap-worker-a"}
		hs := []runjson.CaptureHealth{{Capture: "tap-worker-b", Drops: runjson.Drops{OK: tc.drops}}}
		js := []judge.Judgment{{Direction: judge.Direction{CallID: "1"}, Kind: judge.Packets, Result: judge.Holds, Evidence: []string{"tap-worker-b"}}}
		voidUnseen(hs, js, topology.G0b(), s, func(string) bool { return true }, "1", map[string]judge.Interval{}, map[string]callLegs{"1": tc.call})
		if js[0].Result != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, js[0].Result, js[0].Reasons, tc.want)
		}
	}
}

// Over SRTP, the tap of a worker without a relay is idle only if it saw no
// SRTP packet, opened or not.
func TestVoidUnseenNoHostSRTP(t *testing.T) {
	uaA, b := netip.MustParseAddrPort("10.77.0.21:4000"), netip.MustParseAddrPort("10.77.0.12:20000")
	key, other := make([]byte, srtp.KeyLen), bytes.Repeat([]byte{1}, srtp.KeyLen)
	pkt := append([]byte{0x80, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 7}, make([]byte, 160)...)
	padded := protect(t, other, pkt)
	padded[0] |= 0x20
	padded[len(padded)-1] = 0
	at := func(s string) judge.Endpoint { return judge.Endpoint{RTP: netip.MustParseAddrPort(s)} }
	by1 := callLegs{Legs: judge.Legs{RelayForCaller: at("10.77.0.11:20000"), RelayForCallee: at("10.77.0.11:20002")}}
	for _, tc := range []struct {
		name string
		key  []byte // ua-a's
		saw  []byte
		want judge.Result
	}{
		{"SRTP", key, protect(t, key, pkt), judge.Void},
		{"SRTP with a wrong tag", key, protect(t, other, pkt), judge.Void},
		{"SRTP with a wrong tag and the padding bit", key, padded, judge.Void},
		{"SRTP with the padding bit, key not known", nil, padded, judge.Void},
		{"SRTCP with a wrong tag", key, append([]byte{0x80, 200, 0, 1, 0, 0, 0, 7}, make([]byte, 14)...), judge.Holds},
		{"DTLS", key, append([]byte{22, 0xfe, 0xfd}, make([]byte, 20)...), judge.Holds},
	} {
		dir := t.TempDir()
		writePcap(t, dir, "a.pcap", []capture.UDP{{At: t0, Src: uaA, Dst: b, Payload: protect(t, key, pkt)}})
		writePcap(t, dir, "b.pcap", []capture.UDP{{At: t0, Src: uaA, Dst: b, Payload: tc.saw}})
		_, s, err := points(Input{Dir: dir, NoHost: []string{"tap-worker-b"},
			Points: []Point{{ID: "tap-ua-1", Path: "a.pcap"}, {ID: "tap-worker-b", Path: "b.pcap"}},
			Keys:   func([]capture.UDP) (srtp.Keys, error) { return srtp.Keys{uaA: tc.key}, nil }})
		if err != nil {
			t.Fatal(err)
		}
		s.hosts = map[string]string{"relay-1": "tap-worker-a"}
		hs := []runjson.CaptureHealth{{Capture: "tap-worker-b", Drops: runjson.Drops{OK: true}}}
		js := []judge.Judgment{{Direction: judge.Direction{CallID: "1"}, Kind: judge.Packets, Result: judge.Holds, Evidence: []string{"tap-worker-b"}}}
		voidUnseen(hs, js, topology.G0b(), s, func(string) bool { return true }, "1", map[string]judge.Interval{}, map[string]callLegs{"1": by1})
		if js[0].Result != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, js[0].Result, js[0].Reasons, tc.want)
		}
	}
}

// TestAnalyzeNoHost judges a call by relay-1 with the tap of a worker that
// has no relay and saw no packet. The checks there hold only if its capture
// ran from before the INVITE until a second after the BYE and is whole.
func TestAnalyzeNoHost(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func(c *runjson.Capture, h *runjson.CaptureHealth, bye time.Time)
		cut  int // bytes the file lacks at its end
		bye  bool
		want judge.Result
	}{
		{"whole", func(*runjson.Capture, *runjson.CaptureHealth, time.Time) {}, 0, true, judge.Holds},
		{"started after the INVITE", func(_ *runjson.Capture, h *runjson.CaptureHealth, _ time.Time) {
			h.Ready.ListeningAt = new(h.Ready.CallStartAt.Add(time.Millisecond))
		}, 0, true, judge.Void},
		{"no start", func(_ *runjson.Capture, h *runjson.CaptureHealth, _ time.Time) { h.Ready.ListeningAt = nil }, 0, true, judge.Void},
		{"stopped under a second after the BYE", func(c *runjson.Capture, _ *runjson.CaptureHealth, bye time.Time) {
			c.Stop.At = new(bye.Add(999 * time.Millisecond))
		}, 0, true, judge.Void},
		{"not stopped", func(c *runjson.Capture, _ *runjson.CaptureHealth, _ time.Time) {
			c.Stop.Signal, c.Stop.At = "none", nil
		}, 0, true, judge.Void},
		{"failed", func(c *runjson.Capture, _ *runjson.CaptureHealth, _ time.Time) { c.Stop.ExitCode = 1 }, 0, true, judge.Void},
		{"tail not complete", func(c *runjson.Capture, _ *runjson.CaptureHealth, _ time.Time) { c.TailComplete = false }, 0, true, judge.Void},
		{"file cut in its last record", func(*runjson.Capture, *runjson.CaptureHealth, time.Time) {}, 5, true, judge.Void},
		{"no BYE", func(*runjson.Capture, *runjson.CaptureHealth, time.Time) {}, 0, false, judge.Void},
	} {
		in := openCall(t, p, "ua-a", "")
		in.Oracle, in.Item = p, baseline.Item{CaseID: "crosstalk"}
		in.Topology.Relays = in.Topology.Relays[:1]
		in.Points = append(slices.Clone(in.Points), Point{ID: "tap-worker-b", Path: "capture/worker-b.pcap"})
		in.NoHost = []string{"tap-worker-b"}
		r, _, pts, _, err := load(Input{Dir: in.Dir, Topology: in.Topology, Points: in.Points[:1]})
		if err != nil {
			t.Fatal(err)
		}
		c, h := r.Captures[0], r.CaptureHealth[0]
		c.ID, h.Capture = "tap-worker-b", "tap-worker-b"
		h.Ready.CarriesSIP, h.Ready.InviteAndOK, h.Ready.RTPBothWays, h.Ready.OK = false, false, false, false
		c.LastPacketAt, h.Stop.OK = &h.Ready.CallStartAt, false
		sip, last := pts[0].udps, len(pts[0].udps)-1
		tc.edit(&c, &h, sip[last].At)
		if !tc.bye {
			writePcap(t, in.Dir, in.Points[0].Path, sip[:last])
		}
		r.Captures, r.CaptureHealth = append(r.Captures, c), append(r.CaptureHealth, h)
		g0a.AddIncomplete(&r, h.Capture)
		// Kamailio's OPTIONS is all it saw.
		writePcap(t, in.Dir, "capture/worker-b.pcap", []capture.UDP{{At: r.Start, Src: netip.MustParseAddrPort("10.77.0.10:5060"), Dst: netip.MustParseAddrPort("10.77.0.12:5060")}})
		file := filepath.Join(in.Dir, "capture/worker-b.pcap")
		st, err := os.Stat(file)
		if err := errors.Join(err, os.Truncate(file, st.Size()-int64(tc.cut)), g0a.WriteRunJSON(in.Dir, r)); err != nil {
			t.Fatal(err)
		}
		res, err := Analyze(in)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(res.Analysis.Judgments, func(j judge.Judgment) bool {
			return j.Kind == judge.Packets && slices.Equal(j.Evidence, []string{"tap-worker-b"})
		})
		if i < 0 {
			t.Fatalf("%s: no packets judgment at tap-worker-b", tc.name)
		}
		if j := res.Analysis.Judgments[i]; j.Result != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, j.Result, j.Reasons, tc.want)
		}
	}
}

// TestAnalyzeSRTP judges a call over SRTP, with SRTP that a receiver
// refuses beside it, as the same call over RTP.
func TestAnalyzeSRTP(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	judged := func(in Input) []string {
		in.Oracle, in.Item = p, baseline.Item{CaseID: "F05", Declared: "pass"}
		res, err := Analyze(in)
		if err != nil {
			t.Fatal(err)
		}
		var js []string
		for _, j := range res.Analysis.Judgments {
			js = append(js, fmt.Sprint(j.Kind, j.Direction, j.Result, j.Reasons))
		}
		return js
	}
	want := judged(openCall(t, p, "ua-a", ""))
	in := openCall(t, p, "ua-a", "")
	in.Keys = srtp.SDESKeys
	master := func(at netip.AddrPort) []byte {
		return bytes.Repeat([]byte{byte(at.Port()), at.Addr().As4()[3]}, srtp.KeyLen/2)
	}
	port := regexp.MustCompile(`m=audio (\d+) RTP/AVP 0\r\n`)
	for _, pt := range in.Points {
		udps, _, err := capture.ReadUDP(filepath.Join(in.Dir, pt.Path))
		if err != nil {
			t.Fatal(err)
		}
		for i, u := range udps {
			if m := port.FindSubmatch(u.Payload); m != nil {
				sdp, err := sipmsg.ParseSDP(u.Payload)
				if err != nil {
					t.Fatal(err)
				}
				key := base64.StdEncoding.EncodeToString(master(netip.AddrPortFrom(sdp.ConnAddr, sdp.Audio.Port)))
				line := fmt.Sprintf("m=audio %s RTP/SAVP 0\r\na=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:%s\r\n", m[1], key)
				msg := bytes.Replace(u.Payload, m[0], []byte(line), 1)
				old := len(u.Payload) - bytes.Index(u.Payload, []byte("\r\n\r\n")) - 4
				udps[i].Payload = bytes.Replace(msg, fmt.Appendf(nil, "Content-Length: %d", old), fmt.Appendf(nil, "Content-Length: %d", old+len(line)-len(m[0])), 1)
			} else if _, _, err := rtp.Parse(u.Payload); err == nil {
				udps[i].Payload = protect(t, master(u.Src), u.Payload)
			}
		}
		// The relay passes a replay on; one under another key ends there.
		switch last := udps[len(udps)-1]; pt.ID {
		case "tap-ua-2":
			udps = append(udps, udps[len(udps)-9:]...)
		case "tap-ua-1":
			last.Payload = protect(t, make([]byte, srtp.KeyLen), append([]byte{0x80, 0, 0, 9, 0, 0, 0, 0, 0, 0, 0, 7}, make([]byte, 160)...))
			writePcap(t, in.Dir, "capture/worker-a.pcap", []capture.UDP{last})
		case "tap-worker-a":
			continue
		}
		writePcap(t, in.Dir, pt.Path, udps)
	}
	if got := judged(in); !slices.Equal(got, want) {
		t.Errorf("over SRTP:\n%s\nwant, as over RTP:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	r, _, _, _, err := load(in)
	if err != nil {
		t.Fatal(err)
	}
	at := r.CaptureHealth[0].Ready.CallStartAt.Add(3 * time.Second)
	r.Injections = []runjson.Injection{{ID: "replay", Observer: "injector", Host: "lab-host", Clock: "CLOCK_REALTIME@lab-host",
		Observed: true, EMin: &at, EMax: &at, EMinMain: &at, EMaxMain: &at, WidthMs: new(0.0), Readings: "replay-readings"}}
	f := r.Files[0]
	f.ID, f.Kind, f.Path = "replay-readings", "observer-readings", "injections/replay.readings.txt"
	r.Files = append(r.Files, f)
	r.Events.FaultInjections = 1
	// No receiver refuses forged RTP, so such a run has no whole call.
	for kind, whole := range map[runjson.InjectionKind]bool{"replayed-srtp": true, "wrong-key-srtp": true, "forged-rtp": false} {
		r.Injections[0].Kind = kind
		if err := g0a.WriteRunJSON(in.Dir, r); err != nil {
			t.Fatal(err)
		}
		if got := judged(in); slices.Equal(got, want) != whole {
			t.Errorf("over SRTP with %s:\n%s\nas over RTP: want %t of\n%s", kind, strings.Join(got, "\n"), whole, strings.Join(want, "\n"))
		}
	}
}

// A packet straight between the UAs fails the run also when no key opens it.
func TestAnalyzeSealedDirect(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	in := openCall(t, p, "ua-a", "")
	in.Oracle, in.Item = p, baseline.Item{CaseID: "F05", Declared: "pass"}
	var ends []netip.AddrPort
	for _, name := range []string{"tap-ua-1", "tap-ua-2"} {
		i := slices.IndexFunc(in.Points, func(pt Point) bool { return pt.ID == name })
		udps, _, err := capture.ReadUDP(filepath.Join(in.Dir, in.Points[i].Path))
		if err != nil {
			t.Fatal(err)
		}
		if ends = append(ends, udps[0].Src, udps[0].Dst); name == "tap-ua-2" {
			direct := capture.UDP{At: udps[len(udps)-1].At, Src: ends[0], Dst: ends[3], Payload: []byte{0x80, 200, 0, 1, 0, 0, 0, 7}}
			writePcap(t, in.Dir, in.Points[i].Path, append(udps, direct))
		}
	}
	for _, key := range [][]byte{make([]byte, srtp.KeyLen), nil} {
		in.Keys = func([]capture.UDP) (srtp.Keys, error) { return srtp.Keys{ends[0]: key}, nil }
		res, err := Analyze(in)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(res.Analysis.Judgments, func(j judge.Judgment) bool {
			return j.Kind == judge.Packets && j.Result == judge.Fail && strings.Contains(fmt.Sprint(j.Evidence, j.Reasons), "[tap-ua-2] [content/packets: 1 direct between the UAs")
		}) {
			t.Errorf("key %x: judgments %+v; want the packet from %v to %v to fail", key, res.Analysis.Judgments, ends[0], ends[3])
		}
	}
}

// protect is pkt as SRTP under master.
func protect(t *testing.T, master, pkt []byte) []byte {
	t.Helper()
	c, err := srtp.New(master)
	if err == nil {
		pkt, err = c.Protect(pkt, 0)
	}
	if err != nil {
		t.Fatal(err)
	}
	return pkt
}

// openCall writes the run directory of a G0b call without the SIP requests
// that lacks names. ua-a sends its tone all through; ua-b gets and records
// the tone of the UA hears, or gets nothing.
func openCall(t *testing.T, p oracle.Params, hears, lacks string) Input {
	t.Helper()
	run, pcaps, udps := portBlockG0b(t)
	run.CaseID, run.Variant, run.Injections, run.Outcome.Declared = "M01", "", nil, "pass"
	run.Events.FaultInjections = 0
	c, h := run.Captures[0], run.CaptureHealth[0]
	lacksACK, lacksBYE := strings.Contains(lacks, "ACK"), strings.Contains(lacks, "BYE")
	if lacksACK {
		h.Ready.ConnectAt = nil
	}
	if lacksBYE {
		h.Stop.OK, h.Stop.IntervalEnd = false, nil
	}
	run.CaptureHealth[0] = h
	for _, id := range []runjson.ID{"tap-ua-1", "tap-ua-2", "tap-worker-a"} {
		c.ID, h.Capture = id, id
		run.Captures, run.CaptureHealth = append(run.Captures, c), append(run.CaptureHealth, h)
	}
	if lacksBYE {
		for _, h := range run.CaptureHealth {
			g0a.AddIncomplete(&run, h.Capture)
		}
	}
	const ack = 1100 * time.Millisecond
	sip := udps["tap-cp"]
	start := sip[0].At.Add(ack)
	if !lacksACK {
		udps["tap-cp"] = append(udps["tap-cp"], inDialog(sip, "ACK", "1 ACK", ack))
	}
	if !lacksBYE {
		udps["tap-cp"] = append(udps["tap-cp"], inDialog(sip, "BYE", "2 BYE", ack+6*time.Second))
	}
	stream := func(ua string, like capture.UDP) (heard, []capture.UDP) {
		spec, err := g0a.PlaySpec(topology.G0b(), ua, g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}, run.Seed.Value, g0a.OracleTone(p))
		if err != nil {
			t.Fatal(err)
		}
		spec.Seconds = 6
		h := played(p, spec)
		var out []capture.UDP
		for _, k := range h.recv.Pkts {
			rtp := binary.BigEndian.AppendUint16([]byte{0x80, 0}, k.Seq)
			rtp = binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(rtp, k.TS), 7)
			out = append(out, capture.UDP{At: start.Add(k.At.Sub(t0)), Src: like.Src, Dst: like.Dst, Payload: append(rtp, k.Payload...)})
		}
		return h, out
	}
	sent, got := udps["tap-ua-1"][0], udps["tap-ua-2"][0]
	_, udps["tap-ua-1"] = stream("ua-a", sent)
	udps["tap-ua-2"], udps["tap-worker-a"] = nil, nil
	if hears == "" {
		return g0bRunDir(t, run, pcaps, udps)
	}
	rec, pkts := stream(hears, got)
	udps["tap-ua-2"] = pkts
	in := g0bRunDir(t, run, pcaps, udps)
	var polls strings.Builder
	for _, r := range rec.reads[1:] {
		at := start.UnixNano() - t0.UnixNano()
		fmt.Fprintf(&polls, "%d %d %d\n", r.Start+at, r.End+at, r.Size)
	}
	log := fmt.Sprintf("%s %22s  .Port 5 (sip:ua-a@10.77.0.21) stop transmitting to port 2 (%s)\n",
		start.Add(6*time.Second).UTC().Format("15:04:05.000"), "conf_thread.c", g0a.RecFile)
	out := filepath.Join(in.Dir, "ua-b", "out")
	if err := errors.Join(os.MkdirAll(out, 0o755), wav.Write(filepath.Join(out, "rec.wav"), 8000, rec.wav),
		os.WriteFile(filepath.Join(out, "wavpoll.txt"), []byte(polls.String()), 0o644),
		os.WriteFile(filepath.Join(out, "pjsua.log"), []byte(log), 0o644)); err != nil {
		t.Fatal(err)
	}
	return in
}

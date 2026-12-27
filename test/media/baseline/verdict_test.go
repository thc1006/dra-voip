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

package baseline

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// item returns the G0a item caseID variant of the table.
func item(t *testing.T, caseID, variant string) Item {
	t.Helper()
	i := slices.IndexFunc(Items("g0a-podman"), func(it Item) bool { return it.CaseID == caseID && it.Variant == variant })
	if i < 0 {
		t.Fatalf("no item %s %s", caseID, variant)
	}
	return Items("g0a-podman")[i]
}

var notObserved = jd(judge.InjectionPreconditions, judge.InjectionInvalid,
	"observation-requirement/injection-event: pidwatch saw no exit")

// outcomeErrors returns what Validate says of the outcome of fixture, a
// run.json test file, after edit.
func outcomeErrors(t *testing.T, fixture string, edit func(r *runjson.Run)) string {
	t.Helper()
	data, err := os.ReadFile("../runjson/testdata/" + fixture)
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	edit(&r)
	err = r.Validate()
	if err == nil {
		return ""
	}
	var msgs []string
	for line := range strings.SplitSeq(err.Error(), "\n") {
		if strings.HasPrefix(line, "outcome") {
			msgs = append(msgs, line)
		}
	}
	return strings.Join(msgs, "; ")
}

func TestPremiseFirst(t *testing.T) {
	it := item(t, "T3", "no-stop")
	// The declared reason is there, and a void too, but pidwatch did not
	// see the relay run: the run does not count, whatever it found.
	o, why := Outcome(it, Seen{Judgments: []judge.Judgment{notObserved, captureVoid}, Premises: []Premise{PremiseCapture}})
	if o.Holds || len(o.NotCounted) != 1 || judge.KeyOf(string(o.NotCounted[0])) != judge.ExecutionPremise {
		t.Fatalf("premise missed: %+v, want not counted for execution/premise", o)
	}
	if !strings.Contains(why, string(PremisePidwatchRunning)) {
		t.Errorf("why = %q, want it to name %s", why, PremisePidwatchRunning)
	}
	if !slices.Contains(o.Reasons, runjson.Reason(captureVoid.Reasons[0])) || o.Reasons[0] != o.NotCounted[0] {
		t.Errorf("reasons = %q, want the premise first and then the judgments'", o.Reasons)
	}
	o, _ = Outcome(it, Seen{Judgments: []judge.Judgment{notObserved}, Premises: it.Premises})
	if !o.Holds || o.NotCounted != nil {
		t.Errorf("premises reached: %+v, want it to hold", o)
	}
}

func TestPauseMissed(t *testing.T) {
	pause := item(t, "T8", "400ms")
	for _, tc := range []struct {
		name string
		it   Item
		got  []Premise
		want bool
	}{
		{"pause outside the check", pause, []Premise{PremiseCapture, PremiseStopAndCont}, true},
		{"capture not whole first", pause, []Premise{PremiseStopAndCont}, false},
		{"no STOP and CONT first", pause, []Premise{PremiseCapture}, false},
		{"every premise", pause, pause.Premises, false},
		{"T8 1.5s", item(t, "T8", "1.5s"), []Premise{PremiseCapture}, false},
	} {
		if got := (Seen{Premises: tc.got}).PauseMissed(tc.it); got != tc.want {
			t.Errorf("%s: %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestFailBeforePremise(t *testing.T) {
	// A content failure is not hidden among the reasons not to count.
	it := item(t, "T3", "no-stop")
	o, why := Outcome(it, Seen{Judgments: []judge.Judgment{notObserved, rtcpFail}, Premises: []Premise{PremiseCapture}})
	if o.Holds || o.NotCounted != nil || why != "rtcp fails" {
		t.Fatalf("%+v (%s), want it not to hold for the rtcp fail, with nothing not counted", o, why)
	}
	msg := outcomeErrors(t, "g0b-t3-no-stop.json", func(r *runjson.Run) {
		fail := r.Judgments[0]
		fail.ID, fail.Kind, fail.Result, fail.Reasons = "rtcp-ua-a", "rtcp", "fail", []runjson.Reason{runjson.Reason(rtcpFail.Reasons[0])}
		r.Judgments = append(r.Judgments, fail)
		o.Reasons = append(o.Reasons, r.Outcome.Reasons...)
		r.Outcome = &o
	})
	if msg != "" {
		t.Errorf("Validate: %s", msg)
	}
}

func TestOracleErrorHasReason(t *testing.T) {
	sdpHolds := jd(judge.SDP, judge.Holds)
	for _, c := range []struct {
		caseID, variant string
		js              []judge.Judgment
	}{
		{"M01", "", []judge.Judgment{jd(judge.NegativeArrival, judge.Holds)}},
		{"M20", "port-block", []judge.Judgment{passHolds}},
		{"T1", "200ms", nil},
		{"selftest", "2", []judge.Judgment{sdpHolds}},
		{"selftest", "1", []judge.Judgment{sdpFail}},
		{"selftest", "1", []judge.Judgment{jd(judge.SDP, judge.Void, "observation-requirement/capture-drops: 1 kernel drop"), jd(judge.Packets, judge.Holds)}},
		{"T6", "kill", []judge.Judgment{passHolds}},
	} {
		it := item(t, c.caseID, c.variant)
		o, why := Outcome(it, Seen{Judgments: c.js, Premises: it.Premises})
		want := runjson.Reason(judge.DerivationDeclaredResult.Reason(why))
		if o.Holds || !slices.Contains(o.Reasons, want) {
			t.Errorf("%s %s: %+v, want it not to hold with %q", c.caseID, c.variant, o, want)
		}
	}
	// A declared check void for want of input is not an oracle error.
	o, _ := Outcome(item(t, "selftest", "1"), Seen{Judgments: []judge.Judgment{sdpFail, packetsVoid}})
	if slices.ContainsFunc(o.Reasons, func(r runjson.Reason) bool { return judge.KeyOf(string(r)) == judge.DerivationDeclaredResult }) {
		t.Errorf("void packets: reasons %q, want no %s", o.Reasons, judge.DerivationDeclaredResult)
	}
	// M20 without its negative judgments: run.json takes the outcome.
	o, _ = Outcome(item(t, "M20", "port-block"), Seen{})
	if msg := outcomeErrors(t, "g0a-baseline.json", func(r *runjson.Run) { r.Judgments, r.Outcome = nil, &o }); msg != "" {
		t.Errorf("Validate: %s", msg)
	}
}

func TestDeclaredReasonBesideOtherVoids(t *testing.T) {
	it := item(t, "T3", "no-stop")
	js := []judge.Judgment{notObserved, passVoid, captureVoid}
	if o, why := Outcome(it, Seen{Judgments: js, Premises: it.Premises}); !o.Holds || len(o.Reasons) != 3 {
		t.Errorf("%+v (%s), want it to hold with all three reasons", o, why)
	}
}

func TestDeclaredReasonBesideRTCPFail(t *testing.T) {
	it := item(t, "T3", "no-stop")
	o, why := Outcome(it, Seen{Judgments: []judge.Judgment{notObserved, rtcpFail}, Premises: it.Premises})
	if o.Holds || why != "rtcp fails" {
		t.Errorf("%+v (%s), want it not to hold for the rtcp fail", o, why)
	}
}

func TestSelftest1OnlySDP(t *testing.T) {
	o, why := Outcome(item(t, "selftest", "1"), Seen{Judgments: []judge.Judgment{sdpFail, jd(judge.Packets, judge.Holds)}})
	if o.Holds || why != "declared check packets holds" {
		t.Errorf("%+v (%s), want it not to hold for packets", o, why)
	}
}

func TestDeclaredResults(t *testing.T) {
	negHolds := jd(judge.NegativeArrival, judge.Holds)
	wavVoid := jd(judge.RecordingLength, judge.Void, "derivation/wav-structure: lengths 0")
	cleanMatch := jd(judge.Pass, judge.Void, "derivation/clean-match: frame 12 differs")
	for _, c := range []struct {
		name, caseID, variant string
		js                    []judge.Judgment
		want                  bool
	}{
		{"pass", "M01", "", judged(passHolds, negHolds), true},
		{"pass with a void", "M01", "", []judge.Judgment{passHolds, captureVoid}, false},
		{"pass with no pass judgment", "M01", "", []judge.Judgment{negHolds}, false},
		{"pass not matched frame for frame", "crosstalk", "same-relay", []judge.Judgment{cleanMatch}, false},
		{"negative", "M20", "port-block", judged(negHolds, passHolds), true},
		{"negative with no negative judgment", "M20", "port-block", []judge.Judgment{passHolds}, false},
		{"condition", "T1", "200ms", judged(jd(judge.Timing, judge.Holds)), true},
		{"condition with no judgment", "T1", "200ms", nil, false},
		{"condition with a void", "T1", "200ms", []judge.Judgment{passHolds, passVoid}, false},
		{"fail", "selftest", "2", []judge.Judgment{sdpFail, rtcpFail}, true},
		{"fail with no judgment", "selftest", "2", []judge.Judgment{passHolds}, false},
		{"void", "T6", "kill", []judge.Judgment{wavVoid}, true},
		{"void reason on an invalid injection", "T6", "kill",
			[]judge.Judgment{jd(judge.InjectionPreconditions, judge.InjectionInvalid, wavVoid.Reasons...)}, false},
		{"injection-invalid", "T3", "no-stop", []judge.Judgment{notObserved}, true},
		{"injection-invalid reason on a void", "T3", "no-stop",
			[]judge.Judgment{jd(judge.InjectionPreconditions, judge.Void, notObserved.Reasons...)}, false},
	} {
		it := item(t, c.caseID, c.variant)
		if o, why := Outcome(it, Seen{Judgments: c.js, Premises: it.Premises}); o.Holds != c.want {
			t.Errorf("%s: holds %t (%s), want %t", c.name, o.Holds, why, c.want)
		}
	}
}

// judged returns js with a holding judgment of each kind the analyzer
// always gives that js lack.
func judged(js ...judge.Judgment) []judge.Judgment {
	for _, k := range slices.Concat(everyRun, passKinds, []judge.Kind{judge.Timing, judge.SenderEvidence, judge.NoTranscoding}, negatives) {
		if !slices.ContainsFunc(js, func(j judge.Judgment) bool { return j.Kind == k }) {
			js = append(js, jd(k, judge.Holds))
		}
	}
	return js
}

func TestMissingKind(t *testing.T) {
	without := func(k judge.Kind) []judge.Judgment {
		return slices.DeleteFunc(judged(jd(judge.NegativeArrival, judge.Holds)), func(j judge.Judgment) bool { return j.Kind == k })
	}
	for _, c := range []struct {
		caseID, variant string
		js              []judge.Judgment
		why             string
	}{
		{"M01", "", without(judge.SDP), "no sdp judgment"},
		{"M01", "", without(judge.Crosstalk), "no crosstalk judgment"},
		{"M20", "port-block", without(judge.RTCP), "no rtcp judgment"},
		{"M20", "port-block", without(judge.NegativeAudio), "no negative-audio judgment"},
		{"M20", "stop-relay", without(judge.SenderEvidence), "no sender-evidence judgment"},
		{"T1", "200ms", without(judge.WAVAnchors), "no wav-anchors judgment"},
		// T2 declares its negative control beside timing.
		{"T2", "", without(judge.NegativeArrival), "no negative-arrival judgment"},
	} {
		it := item(t, c.caseID, c.variant)
		o, why := Outcome(it, Seen{Judgments: c.js, Premises: it.Premises})
		if o.Holds || why != c.why || !slices.Contains(o.Reasons, runjson.Reason(judge.DerivationDeclaredResult.Reason(c.why))) {
			t.Errorf("%s %s: %+v (%s), want it not to hold for %q", c.caseID, c.variant, o, why, c.why)
		}
	}
	// M01, crosstalk, M20 and G0a's T2 need no transcoding.
	for _, env := range []runjson.Environment{"g0a-podman", "g0a-docker", "g0b"} {
		for _, it := range Items(env) {
			if !it.Query {
				continue
			}
			js := slices.DeleteFunc(judged(jd(judge.NegativeArrival, judge.Holds)), func(j judge.Judgment) bool { return j.Kind == judge.NoTranscoding })
			if o, why := Outcome(it, Seen{Judgments: js, Premises: it.Premises}); o.Holds || why != "no no-transcoding judgment" {
				t.Errorf("%s %s %s without no transcoding: %+v (%s), want it not to hold", env, it.CaseID, it.Variant, o, why)
			}
		}
	}
	var queried []string
	for _, it := range Items("g0a-podman") {
		if it.Query {
			queried = append(queried, it.CaseID+" "+it.Variant)
		}
	}
	want := []string{"M01 ", "crosstalk different-relay", "crosstalk same-relay", "M20 port-block", "M20 stop-relay", "T2 "}
	if !slices.Equal(queried, want) {
		t.Errorf("G0a items that need the query: %q, want %q", queried, want)
	}
	if n := len(slices.DeleteFunc(Items("g0b"), func(it Item) bool { return !it.Query })); n != len(want)-1 {
		t.Errorf("%d G0b items need the query, want all of G0a's but T2", n)
	}
	// X01 also needs the judgment of the branch that only rang.
	x01, _ := Find("g0b", "X01", "second")
	if o, why := Outcome(x01, Seen{Judgments: judged()}); o.Holds || why != "no fork judgment" {
		t.Errorf("X01 without fork: %+v (%s), want it not to hold", o, why)
	}
	if o, why := Outcome(x01, Seen{Judgments: judged(jd(judge.Fork, judge.Holds))}); !o.Holds {
		t.Errorf("X01 with fork: %+v (%s), want it to hold", o, why)
	}
	// N02's return-dropped also needs the PASS of the direction left alone
	// and the relay's RTP at the NAT.
	n02, _ := Find("g0b", "N02", "return-dropped")
	oneWay := []judge.Judgment{jd(judge.NegativeArrival, judge.Holds), jd(judge.NegativeAudio, judge.Holds), jd(judge.SenderEvidence, judge.Holds), jd(judge.Path, judge.Holds)}
	if o, why := Outcome(n02, Seen{Judgments: judged(oneWay...)}); !o.Holds {
		t.Errorf("N02 return-dropped: %+v (%s), want it to hold", o, why)
	}
	for _, k := range []judge.Kind{judge.Pass, judge.Path} {
		js := slices.DeleteFunc(judged(oneWay...), func(j judge.Judgment) bool { return j.Kind == k })
		if o, why := Outcome(n02, Seen{Judgments: js}); o.Holds || why != "no "+string(k)+" judgment" {
			t.Errorf("N02 return-dropped without %s: %+v (%s), want it not to hold", k, o, why)
		}
	}
	// A self-test needs only its declared checks.
	if o, why := Outcome(item(t, "selftest", "2"), Seen{Judgments: []judge.Judgment{sdpFail}}); !o.Holds {
		t.Errorf("self-test 2 with only sdp: %+v (%s), want it to hold", o, why)
	}
}

// TestTimingNotJudged does not count a run of an item that declares
// timing, which no analyzer judges yet, unless a failure undoes it.
func TestTimingNotJudged(t *testing.T) {
	for _, c := range []struct{ caseID, variant string }{{"T1", "0ms"}, {"T1", "200ms"}, {"T1", "2000ms"}, {"T2", ""}} {
		it := item(t, c.caseID, c.variant)
		js := slices.DeleteFunc(judged(jd(judge.NegativeArrival, judge.Holds)), func(j judge.Judgment) bool { return j.Kind == judge.Timing })
		o, _ := Outcome(it, Seen{Judgments: js, Premises: it.Premises})
		if o.Holds || len(o.NotCounted) != 1 || judge.KeyOf(string(o.NotCounted[0])) != judge.ExecutionNotJudged {
			t.Errorf("%s %s without timing: %+v, want not counted as not judged", c.caseID, c.variant, o)
		}
	}
	it := item(t, "T1", "200ms")
	js := append(slices.DeleteFunc(judged(), func(j judge.Judgment) bool { return j.Kind == judge.Timing }), sdpFail)
	if o, _ := Outcome(it, Seen{Judgments: js}); o.NotCounted != nil {
		t.Errorf("T1 with an sdp failure: %+v, want the failure counted", o)
	}
}

func TestM01RTCPSSRC(t *testing.T) {
	o, why := Outcome(item(t, "M01", ""), Seen{Judgments: []judge.Judgment{passHolds, rtcpFail}})
	if o.Holds || why != "rtcp fails" {
		t.Fatalf("%+v (%s), want it not to hold for the rtcp fail", o, why)
	}
	if !slices.ContainsFunc(o.Reasons, func(r runjson.Reason) bool { return judge.KeyOf(string(r)) == judge.ContentRTCPSSRC }) {
		t.Errorf("reasons = %q, want content/rtcp-ssrc among them", o.Reasons)
	}
}

func TestSelftest4aNeedsMix(t *testing.T) {
	it := item(t, "selftest", "4a")
	js := []judge.Judgment{jd(judge.Crosstalk, judge.Fail, "content/crosstalk: 1523 Hz in cell 61")}
	for _, c := range []struct {
		name string
		mix  *judge.Mix
		want bool
	}{
		{"mixed in", &judge.Mix{NoneBefore: true, After: true, PeerBefore: true, PeerAfter: true}, true},
		{"no frame", nil, false},
		{"there before", &judge.Mix{After: true, PeerBefore: true, PeerAfter: true}, false},
		{"missing after", &judge.Mix{NoneBefore: true, PeerBefore: true, PeerAfter: true}, false},
		// The peer's file replaced by the third tone, not mixed with it.
		{"replaced", &judge.Mix{NoneBefore: true, After: true, PeerBefore: true}, false},
	} {
		o, why := Outcome(it, Seen{Judgments: js, Mix: c.mix})
		if o.Holds != c.want {
			t.Errorf("%s: holds %t (%s), want %t", c.name, o.Holds, why, c.want)
		}
		if declared := slices.Contains(o.Reasons, runjson.Reason(judge.DerivationDeclaredResult.Reason(why))); declared == c.want {
			t.Errorf("%s: reasons %q, want %s only when it does not hold", c.name, o.Reasons, judge.DerivationDeclaredResult)
		}
	}
}

func TestRTCPMissingCountsForM01Alone(t *testing.T) {
	missing := jd(judge.RTCP, judge.Fail, "content/rtcp-missing: bridge: no RTCP from 10.77.10.11 to 10.77.10.21")
	preCells := jd(judge.InjectionPreconditions, judge.InjectionInvalid, "observation-requirement/pre-injection-cells: 3 cells, want 5")
	for _, c := range []struct {
		caseID, variant string
		js              []judge.Judgment
		want            bool
	}{
		// No RTCP reaches a wrong advertised IP, nor B after the relay stops.
		{"M20", "wrong-advertised-ip", judged(jd(judge.NegativeAudio, judge.Holds), missing), true},
		{"T5", "stop-relay", []judge.Judgment{preCells, missing}, true},
		{"M01", "", []judge.Judgment{passHolds, missing}, false},
	} {
		it := item(t, c.caseID, c.variant)
		o, why := Outcome(it, Seen{Judgments: c.js, Premises: it.Premises})
		if o.Holds != c.want || !slices.Contains(o.Reasons, runjson.Reason(missing.Reasons[0])) {
			t.Errorf("%s %s: %+v (%s), want holds %t with the rtcp reason", c.caseID, c.variant, o, why, c.want)
		}
	}
}

// TestNextAgreesWithOutcome runs Next and Outcome on the same runs: a
// declared result Outcome finds missing is Next's OracleError, and a run
// Outcome counts, held or failed, is one Next keeps.
func TestNextAgreesWithOutcome(t *testing.T) {
	mixMissing := jd(judge.Crosstalk, judge.Fail, "content/crosstalk: 1523 Hz in cell 61")
	missing := jd(judge.RTCP, judge.Fail, "content/rtcp-missing: bridge: no RTCP from 10.77.10.11 to 10.77.10.22")
	for _, c := range []struct {
		name, caseID, variant string
		js                    []judge.Judgment
		reached               bool
		want                  Decision
	}{
		{"pass with no pass judgment", "M01", "", []judge.Judgment{jd(judge.NegativeArrival, judge.Holds)}, true, OracleError},
		{"negative with no negative judgment", "M20", "port-block", []judge.Judgment{passHolds}, true, OracleError},
		{"condition with no judgment", "T1", "200ms", nil, true, OracleError},
		{"injection-invalid reason on a void", "T3", "no-stop",
			[]judge.Judgment{jd(judge.InjectionPreconditions, judge.Void, notObserved.Reasons...)}, true, OracleError},
		{"declared reason missing beside RTCP missing", "T3", "no-stop", []judge.Judgment{missing}, true, OracleError},
		{"a declared check void, the other holding", "selftest", "1",
			[]judge.Judgment{jd(judge.SDP, judge.Void, "observation-requirement/capture-drops: 1 kernel drop"), jd(judge.Packets, judge.Holds)}, true, OracleError},
		{"crosstalk without the mix", "selftest", "4a", []judge.Judgment{mixMissing}, true, OracleError},
		{"a failure with a premise not reached", "T3", "no-stop", []judge.Judgment{notObserved, rtcpFail}, false, Keep},
		{"declared reason found", "T3", "no-stop", []judge.Judgment{notObserved}, true, Keep},
	} {
		it := item(t, c.caseID, c.variant)
		s, r := Seen{Judgments: c.js, Premises: it.Premises}, RunResult{Judgments: c.js}
		if !c.reached {
			s.Premises = nil
			r.NotCounted = []string{judge.ExecutionPremise.Reason("pidwatch-running not reached")}
		}
		o, why := Outcome(it, s)
		oracle := slices.Contains(o.Reasons, runjson.Reason(judge.DerivationDeclaredResult.Reason(why)))
		a := Next(it, r, nil)
		if a.Decision != c.want || oracle != (c.want == OracleError) || c.want == Keep && o.NotCounted != nil {
			t.Errorf("%s: Next %v (%s), Outcome %+v (%s); want decision %v", c.name, a.Decision, a.Why, o, why, c.want)
		}
	}
}

// TestPremiseMissedWhy gives the reason a premise was missed, where known.
func TestPremiseMissedWhy(t *testing.T) {
	it := item(t, "T8", "400ms")
	why := "ua-b: the pause from 05:49:19.4 to 05:49:19.8 is not inside the anchors' check"
	o, _ := Outcome(it, Seen{Premises: []Premise{PremiseCapture, PremiseStopAndCont}, Missed: map[Premise]string{PremisePauseInCheck: why}})
	want := runjson.Reason("execution/premise: pause-in-check not reached: " + why)
	if !slices.Equal(o.NotCounted, []runjson.Reason{want}) {
		t.Errorf("not counted %q, want %q", o.NotCounted, want)
	}
}

// TestTimingDecides decides T1 and T2 runs on their timing judgment.
func TestTimingDecides(t *testing.T) {
	for _, tc := range []struct {
		caseID, variant string
		timing          judge.Result
		want            bool
	}{
		{"T1", "200ms", judge.Holds, true},
		{"T1", "200ms", judge.Void, false},
		{"T2", "", judge.Holds, true},
		{"T2", "", judge.Fail, false},
	} {
		it := item(t, tc.caseID, tc.variant)
		js := judged(jd(judge.Timing, tc.timing, "content/timing: below 400 ms"))
		if tc.timing == judge.Holds {
			js = judged(jd(judge.Timing, judge.Holds))
		}
		if o, why := Outcome(it, Seen{Judgments: js, Premises: it.Premises}); o.Holds != tc.want {
			t.Errorf("%s %s with timing %s: holds %v (%s), want %v", tc.caseID, tc.variant, tc.timing, o.Holds, why, tc.want)
		}
	}
}

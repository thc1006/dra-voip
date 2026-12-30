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
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// jd is a judgment of kind k with result r and the given reasons.
func jd(k judge.Kind, r judge.Result, reasons ...string) judge.Judgment {
	return judge.Judgment{Kind: k, Result: r, Reasons: reasons}
}

var (
	itemSelftest1 = Item{Declared: "fail", Checks: []judge.Kind{judge.SDP, judge.Packets}}
	itemM01       = Item{Declared: "pass"}
	itemT3NoStop  = Item{Declared: "injection-invalid", DeclaredReasons: []judge.Key{judge.ObservationInjectionEvent},
		Rerun: Policy{EnvOnly: true}}
	sdpFail     = jd(judge.SDP, judge.Fail, "content/sdp: c= is 10.77.10.21")
	packetsFail = jd(judge.Packets, judge.Fail, "content/packets: direct between the UAs")
	packetsVoid = jd(judge.Packets, judge.Void, "observation-requirement/capture-drops: 1 kernel drop")
	rtcpFail    = jd(judge.RTCP, judge.Fail, "content/rtcp-ssrc: 0x1 is no RTP SSRC of the leg")
	passHolds   = jd(judge.Pass, judge.Holds)
	passVoid    = jd(judge.Pass, judge.Void, "observation-requirement/coverage: 12 cells")
	captureVoid = jd(judge.CaptureCompleteness, judge.Void, "observation-requirement/capture-stop: no SIGINT")
)

func TestSelftestPassIsOracleError(t *testing.T) {
	// A declared check that holds is a definite result other than FAIL:
	// the oracle is wrong, and running again would hide it.
	for _, js := range [][]judge.Judgment{
		{jd(judge.SDP, judge.Holds), jd(judge.Packets, judge.Holds)},
		{sdpFail, jd(judge.Packets, judge.Holds)},
		{jd(judge.SDP, judge.Holds), packetsVoid},
	} {
		if a := Next(itemSelftest1, RunResult{Judgments: js}, nil); a.Decision != OracleError {
			t.Errorf("%v: %+v, want OracleError", js, a)
		}
	}
	if a := Next(itemSelftest1, RunResult{Judgments: []judge.Judgment{sdpFail, packetsFail, rtcpFail}}, nil); a.Decision != Keep {
		t.Errorf("declared checks failed: %+v, want Keep", a)
	}
}

func TestSelftestOtherFailDeclaredVoid(t *testing.T) {
	// The declared check is void and another kind fails: run again once,
	// as for a void without FAIL, and keep the reasons.
	r := RunResult{Judgments: []judge.Judgment{sdpFail, packetsVoid, rtcpFail}}
	a := Next(itemSelftest1, r, nil)
	if a.Decision != Rerun || a.Category != "void-or-invalid" {
		t.Fatalf("%+v, want a void-or-invalid rerun", a)
	}
	for _, want := range []string{packetsVoid.Reasons[0], rtcpFail.Reasons[0]} {
		if !slices.Contains(a.Reasons, want) {
			t.Errorf("reasons %q lack %q", a.Reasons, want)
		}
	}
	if a := Next(itemSelftest1, r, []runjson.RerunCategory{"void-or-invalid"}); a.Decision != Uncounted {
		t.Errorf("again after a rerun: %+v, want Uncounted", a)
	}
	// Nor is a declared check that holds in one judgment and is void in
	// another, one with an ineffective injection, or one without a
	// judgment beside a void of another kind.
	t7 := Item{Declared: "fail", Checks: []judge.Kind{judge.NegativeArrival}}
	for _, c := range []struct {
		it Item
		js []judge.Judgment
	}{
		{itemSelftest1, []judge.Judgment{sdpFail, jd(judge.Packets, judge.Holds), packetsVoid}},
		{t7, []judge.Judgment{jd(judge.NegativeArrival, judge.InjectionInvalid, "observation-requirement/injection-event: no exit")}},
		{itemSelftest1, []judge.Judgment{sdpFail, captureVoid}},
	} {
		if a := Next(c.it, RunResult{Judgments: c.js}, nil); a.Decision != Rerun {
			t.Errorf("%v: %+v, want Rerun", c.js, a)
		}
	}
}

func TestRerunHasReason(t *testing.T) {
	// A declared check with no judgment and nothing void: the analyzer
	// left it out, and running again would not tell why.
	js := []judge.Judgment{sdpFail, passHolds}
	if a := Next(itemSelftest1, RunResult{Judgments: js}, nil); a.Decision != OracleError {
		t.Errorf("no packets judgment: %+v, want OracleError", a)
	}
	// A void without a reason cannot be recorded as a rerun.
	if a := Next(itemM01, RunResult{Judgments: judged(jd(judge.Pass, judge.Void))}, nil); a.Decision != Uncounted {
		t.Errorf("void without reasons: %+v, want Uncounted", a)
	}
}

func TestVoidRerunOnce(t *testing.T) {
	r := RunResult{Judgments: judged(passVoid, passHolds)}
	if a := Next(itemM01, r, nil); a.Decision != Rerun || a.Category != "void-or-invalid" || !slices.Equal(a.Reasons, passVoid.Reasons) {
		t.Errorf("first void: %+v, want a void-or-invalid rerun with its reasons", a)
	}
	for _, done := range [][]runjson.RerunCategory{{"void-or-invalid"}, {"environment"}} {
		if a := Next(itemM01, r, done); a.Decision != Uncounted {
			t.Errorf("void after %q: %+v, want Uncounted", done, a)
		}
	}
	if a := Next(itemM01, RunResult{Judgments: judged(passHolds)}, nil); a.Decision != Keep {
		t.Errorf("all hold: %+v, want Keep", a)
	}
}

func TestNoRerunOnFail(t *testing.T) {
	// A definite violation stands, voids beside it or not, declared void
	// or not.
	js := []judge.Judgment{passVoid, rtcpFail}
	for _, it := range []Item{itemM01, itemT3NoStop} {
		if a := Next(it, RunResult{Judgments: js}, nil); a.Decision != Keep {
			t.Errorf("%s: %+v, want Keep", it.Declared, a)
		}
	}
}

func TestDeclaredReasons(t *testing.T) {
	ok := jd(judge.InjectionPreconditions, judge.InjectionInvalid,
		"observation-requirement/injection-event: pidwatch saw no exit",
		"observation-requirement/unaffected-pass: no PASS from B")
	if a := Next(itemT3NoStop, RunResult{Judgments: []judge.Judgment{ok, passHolds}}, nil); a.Decision != Keep {
		t.Errorf("declared reason found: %+v, want Keep", a)
	}
	// The key must match to the letter; the text may differ.
	other := jd(judge.InjectionPreconditions, judge.InjectionInvalid,
		"observation-requirement/injection-events: pidwatch saw no exit")
	if a := Next(itemT3NoStop, RunResult{Judgments: []judge.Judgment{other}}, nil); a.Decision != OracleError {
		t.Errorf("declared reason missing: %+v, want OracleError", a)
	}
}

var (
	itemT6Kill = Item{Declared: "void", DeclaredReasons: []judge.Key{judge.DerivationWAVStructure},
		Rerun: Policy{EnvOnly: true}}
	itemT8Pause = Item{Declared: "void", DeclaredReasons: []judge.Key{judge.ToleranceAnchorGap},
		Rerun: Policy{EnvOnly: true, Pauses: 3}}
	premise   = "execution/premise: the capture dropped 2 packets"
	hostState = "execution/host-state-change: ctRules false before, true after"
)

func TestEnvironmentOnly(t *testing.T) {
	// A premise not met is a cause in the environment: run again once,
	// with that reason first.
	r := RunResult{NotCounted: []string{premise}, Judgments: []judge.Judgment{packetsVoid}}
	a := Next(itemT6Kill, r, nil)
	if a.Decision != Rerun || a.Category != "environment" || !slices.Equal(a.Reasons, []string{premise, packetsVoid.Reasons[0]}) {
		t.Errorf("%+v, want an environment rerun", a)
	}
	if a := Next(itemT6Kill, r, []runjson.RerunCategory{"environment"}); a.Decision != Uncounted {
		t.Errorf("after a rerun: %+v, want Uncounted", a)
	}
	// A definite violation stands beside a premise not met, as in
	// Outcome, but not beside a change of host state.
	r.Judgments = append(r.Judgments, rtcpFail)
	if a := Next(itemT6Kill, r, nil); a.Decision != Keep {
		t.Errorf("with a definite violation: %+v, want Keep", a)
	}
	r.NotCounted = append(r.NotCounted, hostState)
	if a := Next(itemT6Kill, r, nil); a.Decision != Uncounted {
		t.Errorf("with a definite violation and a host state change: %+v, want Uncounted", a)
	}
	// A container that did not come up leaves the capture incomplete.
	down := "execution/premise: capture-completeness void, dravoip-g0a-ua-b did not start"
	if a := Next(itemT3NoStop, RunResult{NotCounted: []string{down}}, nil); a.Decision != Rerun || a.Category != "environment" {
		t.Errorf("container down: %+v, want an environment rerun", a)
	}
}

func TestHostStateChange(t *testing.T) {
	r := RunResult{NotCounted: []string{hostState}, Judgments: []judge.Judgment{passHolds}}
	// Items run again at most once do not count; their group is run three
	// times once the cause is known.
	for _, it := range []Item{itemM01, itemSelftest1} {
		if a := Next(it, r, nil); a.Decision != Uncounted {
			t.Errorf("%s: %+v, want Uncounted", it.Declared, a)
		}
	}
	// Items declared void are run again once.
	if a := Next(itemT3NoStop, r, nil); a.Decision != Rerun || a.Category != "environment" {
		t.Errorf("T3: %+v, want an environment rerun", a)
	}
}

func TestT8Pauses(t *testing.T) {
	r := RunResult{NotCounted: []string{"execution/premise: STOP at 7.2 s is outside the anchor check"}, PauseMissed: true}
	for _, done := range [][]runjson.RerunCategory{nil, {"t8-pause", "t8-pause"}, {"environment", "t8-pause", "t8-pause"}} {
		if a := Next(itemT8Pause, r, done); a.Decision != Rerun || a.Category != "t8-pause" {
			t.Errorf("after %q: %+v, want a t8-pause rerun", done, a)
		}
	}
	if a := Next(itemT8Pause, r, []runjson.RerunCategory{"t8-pause", "t8-pause", "t8-pause"}); a.Decision != Uncounted {
		t.Errorf("after three: %+v, want Uncounted", a)
	}
	// The environment rerun is apart from the three.
	two := []runjson.RerunCategory{"t8-pause", "t8-pause"}
	if a := Next(itemT8Pause, RunResult{NotCounted: []string{premise}}, two); a.Decision != Rerun || a.Category != "environment" {
		t.Errorf("premise after two pauses: %+v, want an environment rerun", a)
	}
	// A change of host state takes the environment rerun, not a pause one.
	both := RunResult{NotCounted: []string{hostState}, PauseMissed: true}
	if a := Next(itemT8Pause, both, nil); a.Decision != Rerun || a.Category != "environment" {
		t.Errorf("host state and pause: %+v, want an environment rerun", a)
	}
	if a := Next(itemT8Pause, both, []runjson.RerunCategory{"environment"}); a.Decision != Uncounted {
		t.Errorf("host state and pause again: %+v, want Uncounted", a)
	}
	// Without its reason, the missed pause brings one.
	a := Next(itemT8Pause, RunResult{PauseMissed: true}, nil)
	if a.Decision != Rerun || len(a.Reasons) != 1 || judge.KeyOf(a.Reasons[0]) != judge.ExecutionPremise {
		t.Errorf("pause alone: %+v, want a t8-pause rerun with an execution/premise reason", a)
	}
}

func TestMaintenance(t *testing.T) {
	// A run blocked by maintenance is run again outside the limit, but a
	// second block of the same run stops.
	r := RunResult{NotCounted: []string{"maintenance/steal-time: 0.31 at 10:00:02"}, Judgments: []judge.Judgment{passVoid}}
	if a := Next(itemM01, r, []runjson.RerunCategory{"void-or-invalid"}); a.Decision != Rerun || a.Category != "maintenance" {
		t.Errorf("%+v, want a maintenance rerun", a)
	}
	if a := Next(itemM01, r, []runjson.RerunCategory{"maintenance"}); a.Decision != Uncounted {
		t.Errorf("blocked twice: %+v, want Uncounted", a)
	}
}

func TestNotRunAgain(t *testing.T) {
	// A tainted kernel, a change of bridge netfilter or a host-state
	// precondition that failed is never run again.
	for _, s := range []string{
		"execution/kernel-taint-added: 0 before, 512 after",
		"execution/bridge-netfilter-change: lab-media nfCallIptables 0 to 1",
		"precondition/host-state: natChain true",
	} {
		for _, it := range []Item{itemM01, itemT6Kill} {
			r := RunResult{NotCounted: []string{"maintenance/steal-time: 0.31 at 10:00:02", s}}
			if a := Next(it, r, nil); a.Decision != Uncounted {
				t.Errorf("%s, %s: %+v, want Uncounted", it.Declared, s, a)
			}
		}
	}
}

// TestNextMissingKind decides a run that lacks a kind it must be judged
// on as Outcome does, though every judgment it has holds.
func TestNextMissingKind(t *testing.T) {
	t1 := Item{CaseID: "T1", Variant: "200ms", Declared: "condition"}
	without := func(k judge.Kind) []judge.Judgment {
		var js []judge.Judgment
		for _, kk := range slices.Concat(everyRun, passKinds, []judge.Kind{judge.Timing}) {
			if kk != k {
				js = append(js, jd(kk, judge.Holds))
			}
		}
		return js
	}
	for _, tc := range []struct {
		name string
		it   Item
		js   []judge.Judgment
		want Decision
	}{
		{"condition without timing", t1, without(judge.Timing), Uncounted},
		{"pass without recording-length", itemM01, without(judge.RecordingLength), OracleError},
		{"pass with every kind", itemM01, without(""), Keep},
	} {
		if a := Next(tc.it, RunResult{Judgments: tc.js}, nil); a.Decision != tc.want {
			t.Errorf("%s: %+v, want %v", tc.name, a, tc.want)
		}
	}
}

// TestHostLoad runs a run left out over the load gate again once, even
// for an item with a limit of one rerun.
func TestHostLoad(t *testing.T) {
	load := "precondition/host-load: load1 40 before the capture, over the batch's start gate of 32, with CPU pressure some avg10 1.5"
	r := RunResult{NotCounted: []string{load}, Judgments: []judge.Judgment{jd(judge.Pass, judge.Holds)}}
	for _, it := range []Item{itemM01, itemT6Kill} {
		if a := Next(it, r, nil); a.Decision != Rerun || a.Category != "environment" || a.Reasons[0] != load {
			t.Errorf("%s %s: %+v, want an environment rerun for the load", it.CaseID, it.Variant, a)
		}
		if a := Next(it, r, []runjson.RerunCategory{"void-or-invalid"}); a.Decision != Uncounted {
			t.Errorf("%s %s after a rerun: %+v, want Uncounted", it.CaseID, it.Variant, a)
		}
	}
}

// TestStoppedBeforeCall runs again once a G0b run that stopped at a step
// before its call, whose monitors did not start, or that its netem gate
// held back.
func TestStoppedBeforeCall(t *testing.T) {
	items := Items("g0b")
	it := items[slices.IndexFunc(items, func(it Item) bool { return it.CaseID == "M20" && it.Variant == "port-block" })]
	for _, why := range []string{
		"execution/not-started: needs-revert: disk full",
		"observation-requirement/monitor-ready: ua-1: ssh: timeout",
		"precondition/netem: lm-ua-2 10.77.0.22:4000: 249 of 250 datagrams seen on both taps",
	} {
		t.Run(why, func(t *testing.T) {
			r := RunResult{NotCounted: []string{why}}
			if a := Next(it, r, nil); a.Decision != Rerun || a.Category != "environment" || a.Reasons[0] != why {
				t.Errorf("first: %+v, want an environment rerun", a)
			}
			if a := Next(it, r, []runjson.RerunCategory{"environment"}); a.Decision != Uncounted {
				t.Errorf("after a rerun: %+v, want Uncounted", a)
			}
		})
	}
}

// A run with a capture that could not be read is run again once.
func TestNextUnreadCapture(t *testing.T) {
	r := RunResult{NotCounted: []string{judge.ObservationInput.Reason("capture tap-ua-2: EOF")}}
	if a := Next(itemT3NoStop, r, nil); a.Decision != Rerun || a.Category != "environment" {
		t.Errorf("%+v, want an environment rerun", a)
	}
	if a := Next(itemT3NoStop, r, []runjson.RerunCategory{"environment"}); a.Decision != Uncounted {
		t.Errorf("after a rerun: %+v, want it uncounted", a)
	}
}

func TestOverturned(t *testing.T) {
	fail := judge.Judgment{Kind: judge.Packets, Result: judge.Fail, Reasons: []string{"content/packets: 1 direct"}}
	noRTCP := judge.Judgment{Kind: judge.RTCP, Result: judge.Fail, Reasons: []string{judge.ContentRTCPMissing.Reason("no RTCP")}}
	mismatch := judge.Judgment{Kind: judge.Pass, Result: judge.Void, Reasons: []string{judge.DerivationCleanMatch.Reason("1 packet")}}
	for _, tc := range []struct {
		name string
		it   Item
		j    judge.Judgment
		want bool
	}{
		{"a failure", Item{CaseID: "M20", Declared: "negative"}, fail, true},
		{"a failure of an item declared fail", Item{CaseID: "selftest", Declared: "fail"}, fail, false},
		{"no RTCP in M01", Item{CaseID: "M01", Declared: "pass"}, noRTCP, true},
		{"no RTCP in M20", Item{CaseID: "M20", Declared: "negative"}, noRTCP, false},
		{"a clean call that does not match", Item{CaseID: "M01", Declared: "pass"}, mismatch, true},
		{"the same in M20", Item{CaseID: "M20", Declared: "negative"}, mismatch, false},
	} {
		if got := Overturned(tc.it, []judge.Judgment{tc.j}); got != tc.want {
			t.Errorf("%s: Overturned() = %t, want %t", tc.name, got, tc.want)
		}
	}
}

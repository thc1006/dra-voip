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
	if a := Next(itemM01, RunResult{Judgments: []judge.Judgment{jd(judge.Pass, judge.Void)}}, nil); a.Decision != Uncounted {
		t.Errorf("void without reasons: %+v, want Uncounted", a)
	}
}

func TestVoidRerunOnce(t *testing.T) {
	r := RunResult{Judgments: []judge.Judgment{passVoid, passHolds}}
	if a := Next(itemM01, r, nil); a.Decision != Rerun || a.Category != "void-or-invalid" || !slices.Equal(a.Reasons, passVoid.Reasons) {
		t.Errorf("first void: %+v, want a void-or-invalid rerun with its reasons", a)
	}
	for _, done := range [][]runjson.RerunCategory{{"void-or-invalid"}, {"environment"}} {
		if a := Next(itemM01, r, done); a.Decision != Uncounted {
			t.Errorf("void after %q: %+v, want Uncounted", done, a)
		}
	}
	if a := Next(itemM01, RunResult{Judgments: []judge.Judgment{passHolds}}, nil); a.Decision != Keep {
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

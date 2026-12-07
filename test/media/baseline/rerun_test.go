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
	itemM01      = Item{Declared: "pass"}
	itemT3NoStop = Item{Declared: "injection-invalid", DeclaredReasons: []judge.Key{judge.ObservationInjectionEvent},
		Rerun: Policy{EnvOnly: true}}
	rtcpFail  = jd(judge.RTCP, judge.Fail, "content/rtcp-ssrc: 0x1 is no RTP SSRC of the leg")
	passHolds = jd(judge.Pass, judge.Holds)
	passVoid  = jd(judge.Pass, judge.Void, "observation-requirement/coverage: 12 cells")
)

func TestRerunHasReason(t *testing.T) {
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

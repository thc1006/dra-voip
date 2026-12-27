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

package judge_test

import (
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/judge"
)

var (
	callSpan   = judge.CallInterval(sec(1), sec(20))
	injRules   = judge.InjectionRules{PreCutTol: 30 * time.Millisecond, WidthMax: 2 * time.Millisecond, FinishedAt: true}
	blockFacts = judge.InjectionFacts{ID: "block-1", Observed: true, At: inj, LastBefore: msAt(7990),
		Counter: &judge.Counter{Before: 0, After: 12}}
	stopFacts = judge.InjectionFacts{ID: "stop-1", Stop: true, Observed: true, At: inj, LastBefore: msAt(7990),
		Finished: &judge.Finished{At: msAt(8005), StartedAt: sec(0.5), ExitCode: 137}}
)

func keys(j judge.Judgment) []string {
	var out []string
	for _, r := range j.Reasons {
		out = append(out, string(judge.KeyOf(r)))
	}
	return out
}

func TestInjectionEvent(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*judge.InjectionFacts)
		want []string
	}{
		{"port block", func(*judge.InjectionFacts) {}, nil},
		{"not observed", func(f *judge.InjectionFacts) { f.Observed = false; f.At = judge.Interval{} },
			[]string{"observation-requirement/injection-event"}},
		{"last packet 30 ms before E_max", func(f *judge.InjectionFacts) { f.LastBefore = msAt(7972) }, nil},
		{"last packet 31 ms before E_max", func(f *judge.InjectionFacts) { f.LastBefore = msAt(7971) },
			[]string{"sample-tolerance/pre-cut"}},
		{"no packet before E_max", func(f *judge.InjectionFacts) { f.LastBefore = time.Time{} },
			[]string{"sample-tolerance/pre-cut"}},
		{"counter did not rise", func(f *judge.InjectionFacts) { f.Counter = &judge.Counter{Before: 12, After: 12} },
			[]string{"observation-requirement/nft-counter"}},
		{"no counter", func(f *judge.InjectionFacts) { f.Counter = nil },
			[]string{"observation-requirement/nft-counter"}},
		{"2 ms wide", func(f *judge.InjectionFacts) { f.At.To = f.At.From.Add(2 * time.Millisecond) }, nil},
		{"2.001 ms wide", func(f *judge.InjectionFacts) { f.At.To = f.At.From.Add(2001 * time.Microsecond) },
			[]string{"declared-limit/injection-width"}},
	} {
		f := blockFacts
		tc.edit(&f)
		j := judge.InjectionEvent(dir, f, injRules, callSpan)
		want := judge.Holds
		if tc.want != nil {
			want = judge.InjectionInvalid
		}
		if j.Kind != judge.InjectionPreconditions || j.Result != want || !slices.Equal(keys(j), tc.want) {
			t.Errorf("%s: %s %s %q, want injection-preconditions %s %q", tc.name, j.Kind, j.Result, j.Reasons, want, tc.want)
		}
	}
}

// TestInjectionFinishedAt checks the four conditions on a stopped relay's
// FinishedAt, which G0b does not need; a relay stop has no counter and no
// width limit.
func TestInjectionFinishedAt(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*judge.Finished)
		ok   bool
	}{
		{"accepted", func(*judge.Finished) {}, true},
		{"exit code -1", func(f *judge.Finished) { f.ExitCode = -1 }, false},
		{"an error", func(f *judge.Finished) { f.Error = "conmon exited" }, false},
		{"started at the same time", func(f *judge.Finished) { f.StartedAt = f.At }, false},
		{"before the call", func(f *judge.Finished) { f.At, f.StartedAt = sec(0.9), sec(0.5) }, false},
		{"after the first BYE", func(f *judge.Finished) { f.At = sec(20.001) }, false},
	} {
		f := stopFacts
		fin := *f.Finished
		tc.edit(&fin)
		f.Finished = &fin
		f.At.To = f.At.From.Add(5 * time.Millisecond)
		j := judge.InjectionEvent(dir, f, injRules, callSpan)
		if got := j.Result == judge.Holds; got != tc.ok || !tc.ok && !slices.Equal(keys(j), []string{"observation-requirement/finished-at"}) {
			t.Errorf("%s: %s %q, want ok %v", tc.name, j.Result, j.Reasons, tc.ok)
		}
	}
	f := stopFacts
	f.Finished = nil
	if j := judge.InjectionEvent(dir, f, injRules, callSpan); !slices.Equal(keys(j), []string{"observation-requirement/finished-at"}) {
		t.Errorf("no FinishedAt: %q, want finished-at", j.Reasons)
	}
	noStart := judge.Interval{To: callSpan.To}
	if j := judge.InjectionEvent(dir, stopFacts, injRules, noStart); j.Result != judge.Void || !slices.Equal(keys(j), []string{"observation-requirement/input"}) {
		t.Errorf("no known start of the call: %s %q, want void for input", j.Result, j.Reasons)
	}
	g0b := injRules
	g0b.FinishedAt = false
	if j := judge.InjectionEvent(dir, f, g0b, callSpan); j.Result != judge.Holds {
		t.Errorf("no FinishedAt in G0b: %s %q, want holds", j.Result, j.Reasons)
	}
	if j := judge.InjectionEvent(dir, stopFacts, g0b, noStart); j.Result != judge.Holds {
		t.Errorf("no known start of the call in G0b: %s %q, want holds", j.Result, j.Reasons)
	}
	f.Finished = &judge.Finished{At: msAt(8005), StartedAt: sec(0.5), ExitCode: -1}
	if j := judge.InjectionEvent(dir, f, injRules, noStart); j.Result != judge.InjectionInvalid {
		t.Errorf("exit code -1, no known start of the call: %s %q, want injection-invalid", j.Result, j.Reasons)
	}
}

// TestInjectionUnobservedStop finds T3 no-stop's result only when no
// sign shows the relay exit.
func TestInjectionUnobservedStop(t *testing.T) {
	ran := judge.InjectionFacts{ID: "stop-1", Stop: true, LastBefore: msAt(19990),
		Finished: &judge.Finished{StartedAt: sec(0.5)}}
	for _, tc := range []struct {
		name string
		edit func(*judge.InjectionFacts)
		want []string
	}{
		{"ran until the BYE", func(*judge.InjectionFacts) {}, []string{"observation-requirement/injection-event"}},
		{"no FinishedAt, as in G0b", func(f *judge.InjectionFacts) { f.Finished = nil },
			[]string{"observation-requirement/injection-event"}},
		{"last packet 30 ms before the BYE", func(f *judge.InjectionFacts) { f.LastBefore = msAt(19970) },
			[]string{"observation-requirement/injection-event"}},
		{"died event", func(f *judge.InjectionFacts) { f.DiedEvent = true }, []string{"observation-requirement/finished-at"}},
		{"FinishedAt in the call", func(f *judge.InjectionFacts) { f.Finished = stopFacts.Finished },
			[]string{"observation-requirement/finished-at"}},
		{"last packet 31 ms before the BYE", func(f *judge.InjectionFacts) { f.LastBefore = msAt(19969) },
			[]string{"sample-tolerance/pre-cut"}},
		{"no packet", func(f *judge.InjectionFacts) { f.LastBefore = time.Time{} }, []string{"sample-tolerance/pre-cut"}},
	} {
		f := ran
		tc.edit(&f)
		j := judge.InjectionEvent(dir, f, injRules, callSpan)
		if j.Result != judge.InjectionInvalid || !slices.Equal(keys(j), tc.want) {
			t.Errorf("%s: %s %q, want injection-invalid %q", tc.name, j.Result, j.Reasons, tc.want)
		}
	}
}

// TestInjectionOutcome fails a seen violation even when the injection
// was invalid, but not when the event never appeared.
func TestInjectionOutcome(t *testing.T) {
	invalid := judge.Judgment{Kind: judge.InjectionPreconditions, Result: judge.InjectionInvalid,
		Reasons: []string{judge.TolerancePreCut.Reason("x")}}
	unseen := judge.Judgment{Kind: judge.InjectionPreconditions, Result: judge.InjectionInvalid,
		Reasons: []string{judge.ObservationInjectionEvent.Reason("x")}}
	holds := judge.Judgment{Kind: judge.InjectionPreconditions, Result: judge.Holds}
	fail := judge.Judgment{Kind: judge.NegativeArrival, Result: judge.Fail}
	void := judge.Judgment{Kind: judge.NegativeArrival, Result: judge.Void}
	ok := judge.Judgment{Kind: judge.NegativeArrival, Result: judge.Holds}
	for _, tc := range []struct {
		name     string
		pre, neg []judge.Judgment
		want     judge.Result
	}{
		{"valid and clean", []judge.Judgment{holds}, []judge.Judgment{ok}, judge.Holds},
		{"valid with a violation", []judge.Judgment{holds}, []judge.Judgment{ok, fail}, judge.Fail},
		{"invalid with a violation", []judge.Judgment{holds, invalid}, []judge.Judgment{void, fail}, judge.Fail},
		{"invalid and clean", []judge.Judgment{invalid}, []judge.Judgment{ok}, judge.InjectionInvalid},
		{"invalid and void", []judge.Judgment{invalid}, []judge.Judgment{void}, judge.InjectionInvalid},
		{"valid and void", []judge.Judgment{holds}, []judge.Judgment{void, ok}, judge.Void},
		{"no event, a violation", []judge.Judgment{unseen}, []judge.Judgment{fail}, judge.InjectionInvalid},
	} {
		if got := judge.InjectionOutcome(tc.pre, tc.neg); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

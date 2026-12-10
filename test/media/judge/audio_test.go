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

	"github.com/thc1006/dra-voip/test/media/grid"
	"github.com/thc1006/dra-voip/test/media/judge"
)

// audioSummary returns kind, result and reason keys of each judgment.
func audioSummary(js []judge.Judgment) []string {
	var out []string
	for _, j := range js {
		s := string(j.Kind) + " " + string(j.Result)
		for _, r := range j.Reasons {
			s += " " + string(judge.KeyOf(r))
		}
		if j.InEventUncertainty {
			s += " in-event"
		}
		out = append(out, s)
	}
	return out
}

// TestAudio splits a direction's PASS into its three kinds; ua-b hears
// ua-a, so tone 1 is its own and tones 2 and 3 are the others.
func TestAudio(t *testing.T) {
	clean := grid.PassResult{Result: "pass", Participating: 150, Nominal: 185, WithPeer: 150}
	own := clean
	own.Result, own.Reasons, own.Hits = "fail", []string{"content/pass"}, []grid.Hit{{Cell: 40, Sub: -1, Tone: 1, LevelDb: -3}}
	other := clean
	other.Result, other.Reasons, other.Hits = "fail", []string{"content/pass"}, []grid.Hit{{Cell: 41, Sub: 2, Tone: 3, LevelDb: -9}}
	short := clean
	short.Result, short.Reasons, short.WithPeer = "fail", []string{"acceptance-limit/p-percent"}, 100
	thin := clean
	thin.Result, thin.Reasons = "void", []string{"observation-requirement/coverage"}
	gap := clean
	gap.Result, gap.Reasons = "void", []string{"declared-limit/gap"}
	for _, tc := range []struct {
		name    string
		res     grid.PassResult
		inEvent []int
		want    []string
	}{
		{"clean", clean, nil, []string{"pass holds", "own-frequency holds", "crosstalk holds"}},
		{"own tone in a cell", own, nil, []string{"pass holds", "own-frequency fail content/own-frequency", "crosstalk holds"}},
		{"fourth tone in a subwindow", other, nil, []string{"pass holds", "own-frequency holds", "crosstalk fail content/crosstalk"}},
		{"peer short of P", short, nil, []string{"pass fail acceptance-limit/p-percent", "own-frequency holds", "crosstalk holds"}},
		{"thin coverage", thin, nil, []string{"pass void observation-requirement/coverage",
			"own-frequency void observation-requirement/coverage", "crosstalk void observation-requirement/coverage"}},
		{"an unchecked run over G_max", gap, nil, []string{"pass void declared-limit/gap",
			"own-frequency void declared-limit/gap", "crosstalk void declared-limit/gap"}},
		{"own tone between an event's bounds", clean, []int{1}, []string{"pass holds", "own-frequency holds in-event", "crosstalk holds"}},
	} {
		got := audioSummary(judge.Audio(dir, "ua-b/out/rec.wav", judge.Interval{}, tc.res, 1, tc.inEvent))
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestAudioEvidenceWindow gives each check the call as its evidence
// span, which run.json needs for a failure.
func TestAudioEvidenceWindow(t *testing.T) {
	res := grid.PassResult{Result: "fail", Reasons: []string{"content/pass"}, Participating: 150, Nominal: 185, WithPeer: 150,
		Hits: []grid.Hit{{Cell: 41, Sub: 2, Tone: 3, LevelDb: -9}}}
	over := judge.Interval{From: msAt(1000), To: msAt(21000)}
	for _, j := range judge.Audio(dir, "ua-b/out/rec.wav", over, res, 1, nil) {
		if !j.EvidenceFrom.Equal(over.From) || !j.EvidenceTo.Equal(over.To) {
			t.Errorf("%s %s from %v to %v, want %v to %v", j.Kind, j.Result, j.EvidenceFrom, j.EvidenceTo, over.From, over.To)
		}
	}
}

// TestEchoOwnFrequencyFails is self-test 3: the relay echoes ua-a's own
// play file back, the markers align it, and ua-a's own tone is in the
// cells.
func TestEchoOwnFrequencyFails(t *testing.T) {
	echo := grid.PassResult{Result: "fail", Reasons: []string{"acceptance-limit/p-percent", "content/pass"},
		Participating: 150, Nominal: 185, Hits: []grid.Hit{{Cell: 10, Sub: -1, Tone: 0}, {Cell: 11, Sub: -1, Tone: 0}}}
	got := audioSummary(judge.Audio(judge.Direction{CallID: "c1", From: "ua-b", To: "ua-a"}, "ua-a/out/rec.wav", judge.Interval{}, echo, 0, nil))
	want := []string{"pass fail acceptance-limit/p-percent", "own-frequency fail content/own-frequency", "crosstalk holds"}
	if !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

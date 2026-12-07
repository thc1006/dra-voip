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
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// results a judgment slot takes; "" leaves the slot out.
var results = []judge.Result{"", judge.Holds, judge.Fail, judge.Void, judge.InjectionInvalid}

// slot is the judgment of kind k with result r, and a reason unless it
// holds.
func slot(k judge.Kind, r judge.Result) judge.Judgment {
	j := judge.Judgment{Kind: k, Result: r}
	switch r {
	case judge.Fail:
		j.Reasons = []string{judge.Content(k).Reason("seen")}
	case judge.Void:
		j.Reasons = []string{judge.ObservationCaptureDrops.Reason("1 kernel drop")}
	case judge.InjectionInvalid:
		j.Reasons = []string{judge.ObservationInjectionEvent.Reason("no exit")}
	}
	return j
}

// runs lists the results of one item to try: each combination of the
// results of its declared checks and of pass, with each set of reasons
// it may not count for, with and without a missed pause.
func runs(it Item) []RunResult {
	kinds := append(slices.Clone(it.Checks), judge.Pass)
	combos := [][]judge.Judgment{nil}
	for _, k := range kinds {
		var next [][]judge.Judgment
		for _, c := range combos {
			for _, r := range results {
				if r == "" {
					next = append(next, c)
				} else {
					next = append(next, append(slices.Clone(c), slot(k, r)))
				}
			}
		}
		combos = next
	}
	notCounted := [][]string{nil, {premise}, {hostState}, {premise, hostState},
		{"maintenance/steal-time: 0.31 at 10:00:02"}, {"precondition/host-state: natChain true"}}
	var out []RunResult
	for _, js := range combos {
		for _, nc := range notCounted {
			for _, pause := range []bool{false, true} {
				out = append(out, RunResult{Judgments: js, NotCounted: nc, PauseMissed: pause})
			}
		}
	}
	return out
}

func TestRerunsValidate(t *testing.T) {
	data, err := os.ReadFile("../runjson/testdata/g0a-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := runjson.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	dones := [][]runjson.RerunCategory{nil, {"void-or-invalid"}, {"environment"}, {"maintenance"},
		{"maintenance", "void-or-invalid"}, {"maintenance", "environment"},
		{"t8-pause"}, {"t8-pause", "t8-pause"}, {"t8-pause", "t8-pause", "t8-pause"},
		{"environment", "t8-pause", "t8-pause"}, {"maintenance", "t8-pause"}}
	seen := map[string]bool{}
	for _, it := range Items("g0a-podman") {
		for _, r := range runs(it) {
			for _, done := range dones {
				if slices.Contains(done, "t8-pause") && it.Rerun.Pauses == 0 {
					continue // only T8 400ms has pause reruns
				}
				a := Next(it, r, done)
				if a.Decision != Rerun {
					continue
				}
				if len(a.Reasons) == 0 {
					t.Fatalf("%s %s: %s after %q: a rerun without a reason", it.CaseID, it.Variant, show(r), done)
				}
				key := fmt.Sprint(it.CaseID, it.Variant, done, a.Category, a.Reasons)
				if seen[key] {
					continue
				}
				seen[key] = true
				if msg := rerunErrors(fixture, it, done, a); msg != "" {
					t.Errorf("%s %s: %s after %q: %s", it.CaseID, it.Variant, show(r), done, msg)
				}
			}
		}
	}
	if len(seen) == 0 {
		t.Fatal("no rerun was tried")
	}
}

func show(r RunResult) string {
	var js []string
	for _, j := range r.Judgments {
		js = append(js, string(j.Kind)+" "+string(j.Result))
	}
	return fmt.Sprintf("%q, not counted %q, pause missed %t", js, r.NotCounted, r.PauseMissed)
}

// rerunErrors returns what Validate says about the reruns of a run of it
// that replaces one run per category in done and then one for a.
func rerunErrors(fixture runjson.Run, it Item, done []runjson.RerunCategory, a Action) string {
	r := fixture
	r.CaseID, r.Variant = it.CaseID, runjson.Variant(it.Variant)
	var reasons []runjson.Reason
	for _, s := range a.Reasons {
		reasons = append(reasons, runjson.Reason(s))
	}
	r.Outcome = &runjson.Outcome{Declared: it.Declared, Reasons: reasons}
	for _, k := range it.DeclaredReasons {
		r.Outcome.DeclaredReasons = append(r.Outcome.DeclaredReasons, runjson.Reason(k.Reason("declared")))
	}
	r.Reruns = nil
	for i, c := range append(slices.Clone(done), a.Category) {
		r.Reruns = append(r.Reruns, runjson.Rerun{
			RunID: runjson.RunID(fmt.Sprintf("20000101T0000%02dZ-0000", i)), Category: c, Reasons: reasons})
	}
	err := r.Validate()
	if err == nil {
		return ""
	}
	var msgs []string
	for line := range strings.SplitSeq(err.Error(), "\n") {
		if strings.HasPrefix(line, "reruns") {
			msgs = append(msgs, line)
		}
	}
	return strings.Join(msgs, "; ")
}

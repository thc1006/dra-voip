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

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

const sec = int64(time.Second)

// testSamples are samples.jsonl of a run in which the relay of claim old
// gives block b to that of claim next: old is a candidate at 2 s, none is
// at 60 s, and next is at 70 s. Each read takes 1 s.
func testSamples(t *testing.T) string {
	t.Helper()
	epoch := func(claim, phase string) v1alpha1.RelayEpoch {
		return v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re-" + claim},
			Spec:   v1alpha1.RelayEpochSpec{Node: "n", Block: "b", ClaimUID: claim, Epoch: "e-" + claim, SetID: 7},
			Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: phase}}}
	}
	set := func(claim string, candidate bool) v1alpha1.SetAuthority {
		return v1alpha1.SetAuthority{Spec: v1alpha1.SetAuthoritySpec{SetID: 7, ClaimUID: claim, Epoch: "e-" + claim, Revision: 4, Term: 2, Available: candidate, Candidate: candidate},
			Status: v1alpha1.SetAuthorityStatus{Revision: 4, Term: 2, ReadBack: "Matched"}}
	}
	elsewhere := epoch("far", "Registrable")
	elsewhere.Spec.Node = "m"
	var out strings.Builder
	enc := json.NewEncoder(&out)
	for _, s := range []struct {
		at     int64
		epochs []v1alpha1.RelayEpoch
		set    v1alpha1.SetAuthority
	}{
		{2, []v1alpha1.RelayEpoch{elsewhere, epoch("old", "Registrable")}, set("old", true)},
		{60, []v1alpha1.RelayEpoch{epoch("old", "Ended"), epoch("next", "Serving")}, set("next", false)},
		{70, []v1alpha1.RelayEpoch{epoch("old", "Ended"), epoch("next", "Registrable")}, set("next", true)},
	} {
		if err := enc.Encode(sample{Start: stamp{"boot", s.at * sec}, End: stamp{"boot", (s.at + 1) * sec}, Drivers: []driver{{"p1", "c1", "img", 0}},
			Epochs: v1alpha1.RelayEpochList{Items: s.epochs}, Sets: v1alpha1.SetAuthorityList{Items: []v1alpha1.SetAuthority{s.set}}}); err != nil {
			t.Fatal(err)
		}
	}
	return out.String()
}

// replaceLast replaces the last old in s, which must have one.
func replaceLast(t *testing.T, s, old, new string) string {
	t.Helper()
	i := strings.LastIndex(s, old)
	if i < 0 {
		t.Fatalf("no %s in the test's file", old)
	}
	return s[:i] + new + s[i+len(old):]
}

func TestSwap(t *testing.T) {
	whole := testSamples(t)
	lines := strings.SplitAfter(whole, "\n")
	for _, c := range []struct {
		name, samples string
		err           string
	}{
		{"whole", whole, ""},
		{"one sample", lines[0], "fewer than two samples"},
		{"a sample cut short", whole[:len(whole)-9], "sample 3"},
		{"old relay no candidate", lines[1] + lines[2], "no relay on block b of n is a candidate"},
		{"old relay draining", replaceLast(t, lines[0], `"Registrable"`, `"Draining"`) + lines[1] + lines[2], "no relay on block b of n is a candidate"},
		{"next relay no candidate", lines[0] + lines[1], "no next relay became a candidate"},
		{"another set's candidate", replaceLast(t, whole, `"setID":7`, `"setID":8`), "no next relay became a candidate"},
		{"another epoch's candidate", replaceLast(t, whole, `"epoch":"e-next"`, `"epoch":"e-x"`), "no next relay became a candidate"},
		{"another claim's candidate", replaceLast(t, whole, `"claimUID":"next"`, `"claimUID":"x"`), "no next relay became a candidate"},
		{"candidate without an enabled member", replaceLast(t, whole, `"available":true,`, ``), "no next relay became a candidate"},
		{"disabled set", replaceLast(t, whole, `"available":true`, `"available":true,"disabled":true`), "no next relay became a candidate"},
		{"stale revision", replaceLast(t, whole, `"revision":4`, `"revision":3`), "no next relay became a candidate"},
		{"stale term", replaceLast(t, whole, `"term":2`, `"term":1`), "no next relay became a candidate"},
		{"not read back", replaceLast(t, whole, `"Matched"`, `"Unknown"`), "no next relay became a candidate"},
		{"same claim", strings.ReplaceAll(whole, `"claimUID":"next"`, `"claimUID":"old"`), "claim old holds the block again"},
		{"two next relays", replaceLast(t, whole, `"e-old"`, `"e-x"`), "2 relays came to the block"},
		{"another relay in between", lines[0] + strings.ReplaceAll(lines[1], `"e-next"`, `"e-x"`) + lines[2], "sample 2 has another relay"},
		{"samples after the candidate", whole + strings.ReplaceAll(lines[2], `"boottime":7`, `"boottime":8`), "sample 3 of 4 already has"},
		{"another boot", replaceLast(t, whole, `"bootID":"boot"`, `"bootID":"x"`), "booted again"},
		{"clock went back", replaceLast(t, whole, `"boottime":70`, `"boottime":50`), "sample 3 is out of order"},
		{"call at the node", replaceLast(t, whole, `"phase":"Registrable"`, `"phase":"Registrable","openCallIDs":["c"]`), "sample 3 has calls of claim next"},
		{"call in Kamailio", strings.Replace(whole, `"node":{"phase":"Ended"}`, `"node":{"phase":"Ended"},"kamailio":{"dialogs":1}`, 1), "sample 2 has calls of claim old"},
	} {
		file := filepath.Join(t.TempDir(), "samples.jsonl")
		if err := os.WriteFile(file, []byte(c.samples), 0o600); err != nil {
			t.Fatal(err)
		}
		samples, err := readSamples(file)
		var got swap
		if err == nil {
			got, err = target{"n", "b"}.swap(samples)
		}
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: %v, want %q", c.name, err, c.err)
			}
			continue
		}
		if err != nil || got.Old.Spec.ClaimUID != "old" || got.Next.Spec.ClaimUID != "next" || got.From.Boottime != 60*sec || got.To.Boottime != 71*sec {
			t.Errorf("%s: %+v, %v, want old to next between 60 s and 71 s", c.name, got, err)
		}
	}
}

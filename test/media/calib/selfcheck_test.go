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

package calib_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/oracle"
)

// selfTestFailures returns the self-tests of b whose outcome does not
// hold, as the suite decides it for a run that reached its premises.
func selfTestFailures(t *testing.T, b oracle.Batch) map[string]string {
	t.Helper()
	items := baseline.Items("g0a-podman")
	out := map[string]string{}
	for _, s := range calib.SelfTests(b) {
		i := slices.IndexFunc(items, func(it baseline.Item) bool { return it.CaseID == s.CaseID && it.Variant == s.Variant })
		if i < 0 {
			t.Fatalf("no item %s %s", s.CaseID, s.Variant)
		}
		o, why := baseline.Outcome(items[i], baseline.Seen{Judgments: s.Judgments, Premises: items[i].Premises})
		if !o.Holds {
			out[s.CaseID+" "+s.Variant] = why
		}
	}
	return out
}

func TestSelfTestsUnderCandidate(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	if got := selfTestFailures(t, b); len(got) != 0 {
		t.Fatalf("under the fixture's tolerances: %q, want every self-test to hold", got)
	}
	// Tolerances so wide that the pauses pass unseen.
	wide := b
	wide.RecordingLengthMs.Lo = -2000
	wide.AnchorGapMs.Clean.ThresholdMs = 700
	got := selfTestFailures(t, wide)
	want := map[string]string{
		"T8 1.5s":  "declared reason sample-tolerance/recording-length is missing",
		"T8 400ms": "declared reason sample-tolerance/anchor-gap is missing",
	}
	if !maps.Equal(got, want) {
		t.Errorf("under wide tolerances: %q, want %q", got, want)
	}
}

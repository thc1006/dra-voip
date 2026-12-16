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

package netem

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// TestJudgeNetem holds a probe to the range of the netem it is given.
func TestJudgeNetem(t *testing.T) {
	// 250 delays spread evenly over 40 to 80 ms.
	ds := make([]float64, 250)
	for i := range ds {
		ds[i] = 40 + 40*(float64(i)+0.5)/250
	}
	same := func(ms float64) []float64 { return slices.Repeat([]float64{ms}, 250) }
	for _, tc := range []struct {
		name string
		nm   lab.Netem
		ds   []float64
		why  string
	}{
		{"its own range", lab.Netem{DelayMs: 60, JitterMs: 20}, ds, ""},
		{"a wider range", lab.Netem{DelayMs: 60, JitterMs: 40}, ds, "from uniform in 20 to 100 ms"},
		{"a later range", lab.Netem{DelayMs: 70, JitterMs: 20}, ds, "a delay of 40.08 ms, under 50 ms"},
		{"no jitter", lab.Netem{DelayMs: 60}, same(60.4), ""},
		{"no jitter, late", lab.Netem{DelayMs: 60}, same(61.2), "250 delays over 61 ms, the largest 61.2 ms"},
		{"no jitter, early", lab.Netem{DelayMs: 60}, same(59.9), "a delay of 59.9 ms, under 60 ms"},
		// Run 20261215T095957Z-e914's tap: one probe of 250 at 153.911 ms.
		{"no jitter, one late", lab.Netem{DelayMs: 150}, append(same(150.1)[1:], 153.911), ""},
		{"no jitter, two late", lab.Netem{DelayMs: 150}, append(same(150.1)[2:], 151.5, 153.911), ""},
		{"no jitter, three late", lab.Netem{DelayMs: 150}, append(same(150.1)[3:], 151.2, 152, 153.911), "3 delays over 151 ms, the largest 153.911 ms"},
	} {
		s, why := Judge(tc.nm, probeDst, len(tc.ds), tc.ds, false)
		if got := strings.Join(why, "; "); (got == "") != (tc.why == "") || !strings.Contains(got, tc.why) {
			t.Errorf("%s: why %q, want %q", tc.name, got, tc.why)
		}
		if _, err := json.Marshal(s); err != nil {
			t.Errorf("%s: the stream does not encode: %v", tc.name, err)
		}
	}
}

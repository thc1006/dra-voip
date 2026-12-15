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
	for _, tc := range []struct {
		name string
		nm   lab.Netem
		why  string
	}{
		{"its own range", lab.Netem{DelayMs: 60, JitterMs: 20}, ""},
		{"a wider range", lab.Netem{DelayMs: 60, JitterMs: 40}, "from uniform in 20 to 100 ms"},
		{"a later range", lab.Netem{DelayMs: 70, JitterMs: 20}, "a delay of 40.08 ms, under 50 ms"},
	} {
		_, why := Judge(tc.nm, probeDst, len(ds), ds, false)
		if got := strings.Join(why, "; "); (got == "") != (tc.why == "") || !strings.Contains(got, tc.why) {
			t.Errorf("%s: why %q, want %q", tc.name, got, tc.why)
		}
	}
}

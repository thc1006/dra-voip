//go:build markerfull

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

package playfile_test

import (
	"math"
	"testing"

	"github.com/thc1006/dra-voip/test/media/playfile"
)

// TestMarkerDistinctAll compares every pair of the markers that
// TestMarkerDistinct samples. Two equal markers correlate at 1.
func TestMarkerDistinctAll(t *testing.T) {
	var ms [][]int16
	for _, ua := range uas {
		for s := range seconds {
			ms = append(ms, playfile.Marker(ua, s, 8192))
		}
	}
	worst, bad := 0.0, 0
	for i := range ms {
		for j := i + 1; j < len(ms); j++ {
			c := math.Abs(corr(ms[i], ms[j]))
			if !(c < 0.5) {
				t.Errorf("%s at %d and %s at %d: correlation %.3f", uas[i/seconds], i%seconds, uas[j/seconds], j%seconds, c)
				if bad++; bad == 10 {
					t.Fatal("stopped after 10 pairs")
				}
			}
			worst = max(worst, c)
		}
	}
	t.Logf("%d markers, largest absolute correlation %.3f", len(ms), worst)
}

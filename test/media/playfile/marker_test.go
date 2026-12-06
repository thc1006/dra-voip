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
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/playfile"
)

func TestMarkerVector(t *testing.T) {
	// From a separate implementation of the mapping. The hash of
	// "dra-voip marker v1\x00ua-a\x000" starts with a zero byte.
	if got := playfile.MarkerSeed("ua-a", 0); got != 0x00b6941748722690 {
		t.Errorf("MarkerSeed(ua-a, 0) = %#x, want 0xb6941748722690", got)
	}
	for _, c := range []struct {
		ua          string
		second, amp int
		want        []int16
	}{
		{"ua-a", 0, 8192, []int16{4457, 3247, -465, 5878}},
		{"ua-b", 7, 100, []int16{23, 29, -44, 85}},
	} {
		m := playfile.Marker(c.ua, c.second, c.amp)
		if len(m) != playfile.MarkerSamples || !slices.Equal(m[:4], c.want) {
			t.Errorf("Marker(%s, %d, %d) = %d samples from %v, want %d from %v",
				c.ua, c.second, c.amp, len(m), m[:min(4, len(m))], playfile.MarkerSamples, c.want)
		}
	}
}

func TestMarkerNotConstant(t *testing.T) {
	for _, amp := range []int{1, 8192, math.MaxInt16} {
		m := playfile.Marker("ua-c", 3, amp)
		lo, hi := slices.Min(m), slices.Max(m)
		// 160 uniform draws from 2*amp+1 values.
		if lo == hi || int(lo) < -amp || int(hi) > amp {
			t.Errorf("amplitude %d: samples from %d to %d", amp, lo, hi)
		}
	}
}

func TestMarkerAmplitudeRange(t *testing.T) {
	for _, amp := range []int{0, -1, math.MaxInt16 + 1} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Marker with amplitude %d did not panic", amp)
				}
			}()
			playfile.Marker("ua-c", 3, amp)
		}()
	}
}

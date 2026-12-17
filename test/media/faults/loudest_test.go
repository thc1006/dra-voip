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

package faults

import (
	"testing"

	"github.com/thc1006/dra-voip/test/media/tone"
)

func TestLoudest(t *testing.T) {
	// Three seconds: silence, 1031 Hz at half the amplitude, 643 Hz.
	rec := make([]int16, 3*8000)
	copy(rec[8000:], tone.Sine(1031, 4096, 0, 8000, 8000))
	copy(rec[16000:], tone.Sine(643, 8192, 0, 8000, 8000))
	for _, tc := range []struct {
		freq   float64
		second int
		min    float64
		max    float64
	}{
		{1031, 1, 0.45, 0.55},
		{643, 2, 0.95, 1.05},
		{1523, -1, 0, 0.01}, // no tone: any second
	} {
		s, l := Loudest(rec, tc.freq, 8192)
		if s != tc.second && tc.second >= 0 || l < tc.min || l > tc.max {
			t.Errorf("Loudest at %v Hz = second %d, level %.3f; want %d and %.2f to %.2f", tc.freq, s, l, tc.second, tc.min, tc.max)
		}
	}
	for _, rec := range [][]int16{rec[:7999], make([]int16, 16000)} {
		if s, l := Loudest(rec, 643, 8192); s != 0 || l != 0 {
			t.Errorf("Loudest of %d silent or short samples = %d, %v; want 0, 0", len(rec), s, l)
		}
	}
}

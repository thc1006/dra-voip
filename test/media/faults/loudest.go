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

import "github.com/thc1006/dra-voip/test/media/tone"

// Loudest returns the second of rec, a recording at 8 kHz, in which freq
// is loudest, and its level there: its Hann-windowed magnitude over that
// of a tone of amplitude amp. A recording under a second has level 0.
func Loudest(rec []int16, freq float64, amp int) (second int, level float64) {
	x := make([]float64, 8000)
	for s := 0; (s+1)*8000 <= len(rec); s++ {
		for i := range x {
			x[i] = float64(rec[s*8000+i])
		}
		if l := tone.Magnitude(x, freq, 8000, tone.Hann) / (float64(amp) * 8000 / 4); l > level {
			second, level = s, l
		}
	}
	return second, level
}

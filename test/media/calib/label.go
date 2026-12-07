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

// Package calib derives the oracle's thresholds from calibration data.
package calib

import "github.com/thc1006/dra-voip/test/media/playfile"

// frame is a 10 ms frame, the unit an exact match places.
const frame = 80

// MarkerLabel returns where a synthetic recording has the marker that
// starts at source sample m, from src, the source sample of each output
// sample or -1 where there is none, as the generator labels them. The
// marker's samples must come out once, as one unbroken run; rewritten
// samples keep their source and so the label.
//
// One case has no label: the nearest whole frames before and after the
// marker come out at their source distance while the marker between them
// moves, as an insertion and a deletion between them do. Placing the
// marker by content distance from those frames would then be wrong, and
// equal spacing must not stand in for a label.
func MarkerLabel(src []int64, m int64) (int64, bool) {
	at := int64(-1)
	for o := int64(0); o+playfile.MarkerSamples <= int64(len(src)); o++ {
		if !run(src, o, m, playfile.MarkerSamples) {
			continue
		}
		if at >= 0 {
			return 0, false
		}
		at = o
	}
	if at < 0 {
		return 0, false
	}
	b := int64(-1)
	for o := at - frame; o >= 0 && b < 0; o-- {
		if src[o] >= 0 && run(src, o, src[o], frame) {
			b = o
		}
	}
	a := int64(-1)
	for o := at + playfile.MarkerSamples; o+frame <= int64(len(src)) && a < 0; o++ {
		if src[o] >= 0 && run(src, o, src[o], frame) {
			a = o
		}
	}
	if b >= 0 && a >= 0 && a-b == src[a]-src[b] && at-b != m-src[b] {
		return 0, false
	}
	return at, true
}

// run reports whether the n output samples from o come from the source
// samples from s on, in order.
func run(src []int64, o, s, n int64) bool {
	for k := range n {
		if src[o+k] != s+k {
			return false
		}
	}
	return true
}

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

package playfile

import (
	"math"
	"slices"
)

// The search ranges of frame location: farSamples is the distance
// between two markers, 7840; nearSamples the range in which a frame must
// be unique at either length.
const (
	farSamples  = PeriodSamples - MarkerSamples
	nearSamples = 400
)

// Uniqueness checks that the frames of s's reference samples can be told
// apart, at each of phases equally spaced phases. Frames start at
// multiples of their length, as the sender cuts them. dup160 counts the
// 160-sample frames whose samples recur elsewhere within farSamples;
// dup80Max is, over 80-sample frames, the most places within farSamples
// at which one frame recurs; dup400 counts the frames of either length
// that recur within nearSamples.
func Uniqueness(s Spec, phases int) (dup160, dup80Max, dup400 int) {
	for k := range phases {
		s.Phase = 2 * math.Pi * float64(k) / float64(phases)
		x := Reference(Build(s))
		n, _, near := recurrences(x, MarkerSamples)
		dup160 += n
		dup400 += near
		_, most, near := recurrences(x, MarkerSamples/2)
		dup80Max = max(dup80Max, most)
		dup400 += near
	}
	return dup160, dup80Max, dup400
}

// recurrences finds, for each frame of n samples at a multiple of n, the
// other starts within farSamples whose n samples are the same. It returns
// the frames with any, the most for one frame and the frames with one
// within nearSamples.
func recurrences(x []int16, n int) (frames, most, near int) {
	if len(x) < n {
		return 0, 0, 0
	}
	// A rolling hash of every window of n samples finds candidates.
	const base = 1000003
	pow := uint64(1)
	for range n {
		pow *= base
	}
	at := map[uint64][]int{}
	var h uint64
	hashes := make([]uint64, len(x)-n+1)
	for i, v := range x {
		h = h*base + uint64(uint16(v))
		if i >= n {
			h -= pow * uint64(uint16(x[i-n]))
		}
		if i >= n-1 {
			hashes[i-n+1] = h
			at[h] = append(at[h], i-n+1)
		}
	}
	for i := 0; i+n <= len(x); i += n {
		count, close := 0, false
		for _, j := range at[hashes[i]] {
			d := max(i-j, j-i)
			if j == i || d > farSamples || !slices.Equal(x[i:i+n], x[j:j+n]) {
				continue
			}
			count++
			close = close || d <= nearSamples
		}
		if count > 0 {
			frames++
		}
		if close {
			near++
		}
		most = max(most, count)
	}
	return frames, most, near
}

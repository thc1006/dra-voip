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

package judge

import (
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
)

// RTPGap returns the longest time, from and to, between two packets of
// recv arriving one after the other at the receiving capture point, the
// earliest if several are as long. The time before the first and after the
// last is not counted. It is false with fewer than two packets.
func RTPGap(recv align.Stream) (from, to time.Time, ok bool) {
	var at []time.Time
	for _, p := range recv.Pkts {
		at = append(at, p.At)
	}
	slices.SortFunc(at, time.Time.Compare)
	for i := 1; i < len(at); i++ {
		if i == 1 || at[i].Sub(at[i-1]) > to.Sub(from) {
			from, to = at[i-1], at[i]
		}
	}
	return from, to, len(at) > 1
}

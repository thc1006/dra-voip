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

package judge_test

import (
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/judge"
)

// arriving returns a stream whose packets arrive at each time, in ms.
func arriving(msecs ...int) align.Stream {
	var st align.Stream
	for _, m := range msecs {
		st.Pkts = append(st.Pkts, align.Pkt{At: msAt(m)})
	}
	return st
}

func TestRTPGap(t *testing.T) {
	for _, tc := range []struct {
		name     string
		st       align.Stream
		from, to time.Time
		ok       bool
	}{
		// 300 ms of packets missing between 1040 and 1360 ms.
		{"a gap", arriving(1000, 1020, 1040, 1360, 1380), msAt(1040), msAt(1360), true},
		// The time before the first packet and after the last is not a gap.
		{"steady", arriving(5000, 5020, 5040), msAt(5000), msAt(5020), true},
		{"out of capture order", arriving(1000, 1400, 1020), msAt(1020), msAt(1400), true},
		{"two at once", arriving(1000, 1000), msAt(1000), msAt(1000), true},
		{"one packet", arriving(1000), time.Time{}, time.Time{}, false},
		{"none", align.Stream{}, time.Time{}, time.Time{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from, to, ok := judge.RTPGap(tc.st)
			if !from.Equal(tc.from) || !to.Equal(tc.to) || ok != tc.ok {
				t.Errorf("gap %v to %v %v, want %v to %v %v", from, to, ok, tc.from, tc.to, tc.ok)
			}
		})
	}
}

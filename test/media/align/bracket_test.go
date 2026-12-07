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

package align_test

import (
	"testing"

	"github.com/thc1006/dra-voip/test/media/align"
)

// Frames that no match places are clamped between the nearest placed
// frames; without one on each side they stay unplaced.
func TestBracketMissingNeighbor(t *testing.T) {
	spec, st, cm, wav := call()
	markers := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
	// Silence the start of the call and 40 ms in the middle.
	clear(wav[:lead+480])
	clear(wav[lead+12000 : lead+12320])
	ps := align.Place(wav, st, cm, markers, spec, m2)
	for _, c := range []int64{0, 160, 320} {
		for f := range 2 {
			if p := frameAt(t, ps, c, f); p.Method != align.Unplaced || p.Pos != -1 {
				t.Errorf("frame %d of %d = %+v, want unplaced", f, c, p)
			}
		}
	}
	for f, c := range []int64{12000, 12080, 12160, 12240} {
		p := frameAt(t, ps, c-int64(f%2)*80, f%2)
		if p.Method != align.Bracketed || p.Lo != lead+11920 || p.Hi != lead+12320 || p.Pos != lead+c {
			t.Errorf("frame at %d = %+v, want bracketed at %d in [%d, %d]", c, p, lead+c, lead+11920, lead+12320)
		}
	}
}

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

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/judge"
)

// hit is the marker of second s, received at s seconds and located at
// pos, or not located if pos is -1.
func hit(s int, pos int64) align.MarkerHit {
	m := align.MarkerHit{Second: s, Arrival: sec(float64(s)), Pos: pos, Method: align.Exact}
	if pos < 0 {
		m.Method = align.Unplaced
	}
	return m
}

func TestEndMarker(t *testing.T) {
	bye := sec(19)
	for _, tc := range []struct {
		name string
		hits []align.MarkerHit
		want judge.EndMarker
	}{
		{"located", []align.MarkerHit{hit(17, 136400), hit(18, 144400)},
			judge.EndMarker{Status: judge.EndLocated, Second: 18, Pos: 144400}},
		{"the last not located", []align.MarkerHit{hit(17, 136400), hit(18, -1)},
			judge.EndMarker{Status: judge.EndNotLocated, Second: 18, Pos: -1}},
		{"one at the BYE does not count", []align.MarkerHit{hit(18, 144400), hit(19, -1)},
			judge.EndMarker{Status: judge.EndLocated, Second: 18, Pos: 144400}},
		{"none before the BYE", []align.MarkerHit{hit(19, 152400), hit(20, 160400)},
			judge.EndMarker{Status: judge.EndNoMarker, Pos: -1}},
		{"no markers", nil, judge.EndMarker{Status: judge.EndNoMarker, Pos: -1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := judge.LastMarker(tc.hits, bye); got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

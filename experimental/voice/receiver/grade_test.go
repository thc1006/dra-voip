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

package receiver

import (
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/inject"
)

// recording makes frames from letters: o, e and f are the next frame of the
// odd, even and fallback tone, O starts the odd one again, . is silence and ?
// is unknown.
func recording(s string) (x []int16) {
	n := map[rune]int{}
	for _, c := range s {
		f := make([]int16, frame)
		switch c {
		case 'O':
			n['o'], c = 0, 'o'
			fallthrough
		case 'o', 'e', 'f':
			freq := map[rune]float64{'o': 660, 'e': 880, 'f': 440}[c]
			f = g711.Decode(nil, inject.PCMU(freq, 8000, n[c]+1)[n[c]])
			n[c]++
		case '?':
			f[0] = 1
		}
		x = append(x, f...)
	}
	return x
}

func TestGradeTurn(t *testing.T) {
	for _, tc := range []struct {
		name, in, verdict string
		violations        []string
	}{
		{"whole tone", "oooo....", Pass, nil},
		{"late tone", "...oooo.", Pass, nil},
		{"nothing", "........", Fail, []string{"too short"}},
		{"another tone", "ffff....", Fail, []string{"another tone", "too short"}},
		{"too long", "ooooo...", Fail, []string{"too long"}},
		{"too short", "ooo.....", Fail, []string{"too short"}},
		{"unknown sound", "????....", Inconclusive, nil},
		{"unknown end", "oooo...?", Inconclusive, nil},
		{"unknown middle", "o?oo....", Inconclusive, nil},
		{"too short with the unknown", "oo?.....", Fail, []string{"too short"}},
		{"two runs", "oo.oo...", Fail, []string{"more than one run"}},
		{"two runs and unknown", "oo.?o...", Fail, []string{"more than one run"}},
		{"starts again", "ooOo....", Fail, []string{"more than one run"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frames, _ := listen(recording(tc.in))
			r := gradeTurn(turn{End: len(frames) * frame, Expect: "odd", Frames: 4}, frames, nil)
			if r.Verdict != tc.verdict || !slices.Equal(r.Violations, tc.violations) {
				t.Errorf("%s = %s %q, want %s %q", tc.in, r.Verdict, r.Violations, tc.verdict, tc.violations)
			}
		})
	}
}

func TestAfterCut(t *testing.T) {
	for _, tc := range []struct {
		name, in string // the turn and what follows it
		cut      int
		frames   int
		verdict  string
		want     afterCut
	}{
		{"clean", "oo..|..", 2 * frame, 2, Pass, afterCut{Frames: 4}},
		{"cut in silence", "oo..|..", 2*frame + 1, 2, Pass, afterCut{Frames: 3}},
		{"late frame", "oo.o|..", 2 * frame, 2, Fail, afterCut{Tone: frame, Tail: 2 * frame, Frames: 4}},
		{"late frame in the next turn", "oo..|.o", 3 * frame, 2, Fail, afterCut{Tone: frame, Tail: 3 * frame, Frames: 3}},
		{"cut divides a frame", "ooo.|..", 2*frame + 100, 3, Inconclusive, afterCut{Unclear: 60, Frames: 3}},
		{"unknown after the cut", "oo..|?.", 3*frame + 1, 2, Inconclusive, afterCut{Unclear: frame, Frames: 2}},
		{"nothing recorded after the cut", "oo..|", 4 * frame, 2, Inconclusive, afterCut{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, after, _ := strings.Cut(tc.in, "|")
			frames, _ := listen(recording(in + after))
			r := gradeTurn(turn{End: len(in) * frame, Expect: "odd", Frames: tc.frames, Cut: &tc.cut}, frames, nil)
			if r.Verdict != tc.verdict || *r.AfterCut != tc.want {
				t.Errorf("%s = %s %+v, want %s %+v", tc.in, r.Verdict, *r.AfterCut, tc.verdict, tc.want)
			}
		})
	}
}

func TestGrade(t *testing.T) {
	p := plan{Turns: []turn{{End: 3 * frame, Expect: "odd", Frames: 2}, {Start: 3 * frame, End: 6 * frame, Expect: "even", Frames: 2}}}
	for _, tc := range []struct {
		in, verdict  string
		stale, other int // in the second turn
	}{
		{"oo.ee.", Pass, 0, 0},
		{"oo.ee?", Inconclusive, 0, 0},
		{"oo?ee.", Inconclusive, 0, 0},
		{"oo?oe.", Fail, 1, 1},
		{"o..ee?", Fail, 0, 0},
		{"oo.fee", Fail, 0, 1},
	} {
		frames, spans := listen(recording(tc.in))
		verdict, turns := grade(p, frames)
		if verdict != tc.verdict || turns[1].Stale != tc.stale || turns[1].Other != tc.other {
			t.Errorf("%s = %s with %+v, want %s with %d stale and %d other frames", tc.in, verdict, turns[1], tc.verdict, tc.stale, tc.other)
		}
		if end := spans[len(spans)-1].End; end != 6*frame {
			t.Errorf("the spans of %s end at %d, want %d", tc.in, end, 6*frame)
		}
	}
}

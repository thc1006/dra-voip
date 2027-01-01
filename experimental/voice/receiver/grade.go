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

// The verdicts on a turn, and on a recording.
const (
	Pass         = "PASS"
	Fail         = "FAIL"
	Inconclusive = "INCONCLUSIVE"
)

// A span is a run of frames that sound the same.
type span struct {
	Heard string `json:"heard"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

// A result is how a turn came out. The frames are those in its window.
type result struct {
	Turn       turn      `json:"turn"`
	Verdict    string    `json:"verdict"`
	Violations []string  `json:"violations,omitempty"`
	Begin      *int      `json:"begin,omitempty"` // first sample of the tone
	Expected   int       `json:"expected_frames"`
	Other      int       `json:"other_tone_frames"`
	Stale      int       `json:"earlier_turn_frames"` // of the other ones
	Unknown    int       `json:"unknown_frames"`
	AfterCut   *afterCut `json:"after_cut,omitempty"`
}

// afterCut is what was left of a tone from the cut to the end of the
// recording, in samples.
type afterCut struct {
	Tone    int `json:"tone"`          // in whole frames
	Tail    int `json:"last_end"`      // of them, from the cut
	Unclear int `json:"unclear"`       // unknown, or in the frame that the cut divides
	Frames  int `json:"frames_looked"` // whole ones
}

// listen classifies the whole frames of x.
func listen(x []int16) (frames []heard, spans []span) {
	for i := 0; i+frame <= len(x); i += frame {
		h := classify(x[i : i+frame])
		frames = append(frames, h)
		if n := len(spans); n > 0 && spans[n-1].Heard == h.name {
			spans[n-1].End = i + frame
			continue
		}
		spans = append(spans, span{h.name, i, i + frame})
	}
	return frames, spans
}

// grade judges the turns of a plan that covers the frames.
func grade(p plan, frames []heard) (verdict string, turns []result) {
	verdict = Pass
	earlier := map[string]bool{}
	for _, t := range p.Turns {
		r := gradeTurn(t, frames, earlier)
		turns = append(turns, r)
		if r.Verdict == Fail || verdict == Pass {
			verdict = r.Verdict
		}
		earlier[t.Expect] = true
	}
	return verdict, turns
}

// gradeTurn wants one unbroken run of the tone in the window of t. A frame
// that is unknown may be part of it, so it only keeps the turn from a PASS.
func gradeTurn(t turn, frames []heard, earlier map[string]bool) result {
	r := result{Turn: t, Verdict: Pass}
	var prev heard
	gap, split, jump := false, false, false
	for i := t.Start / frame; i < t.End/frame; i++ {
		h := frames[i]
		switch h.name {
		case unknown:
			r.Unknown++
		case silence:
			gap = r.Expected > 0
		case t.Expect:
			if r.Begin == nil {
				r.Begin = new(i * frame)
			}
			split = split || gap
			jump = jump || prev.name == h.name && !h.follows(prev)
			r.Expected++
		default:
			r.Other++
			if earlier[h.name] {
				r.Stale++
			}
		}
		prev = h
	}
	if t.Cut != nil {
		r.AfterCut = lookAfter(*t.Cut, t.Expect, frames)
	}
	for _, v := range []struct {
		name  string
		found bool
	}{
		{"another tone", r.Other > 0},
		{"too long", r.Expected > t.Frames},
		{"too short", r.Expected+r.Unknown < t.Frames},
		{"more than one run", split || jump},
		{"tone after the cut", r.AfterCut != nil && r.AfterCut.Tone > 0},
	} {
		if v.found {
			r.Violations = append(r.Violations, v.name)
		}
	}
	switch {
	case len(r.Violations) > 0:
		r.Verdict = Fail
	case r.Unknown > 0 || r.AfterCut != nil && (r.AfterCut.Unclear > 0 || r.AfterCut.Frames == 0):
		r.Verdict = Inconclusive
	}
	return r
}

func lookAfter(cut int, tone string, frames []heard) *afterCut {
	a := &afterCut{Frames: len(frames) - (cut+frame-1)/frame}
	for i := cut / frame; i < len(frames); i++ {
		end := (i + 1) * frame
		divided := i*frame < cut
		switch name := frames[i].name; {
		case name == unknown || name == tone && divided:
			a.Unclear += min(frame, end-cut)
		case name == tone:
			a.Tone += frame
			a.Tail = end - cut
		}
	}
	return a
}

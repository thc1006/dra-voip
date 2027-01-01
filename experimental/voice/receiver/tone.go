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

// Package receiver grades a recording of a call with voice-gateway by what
// should be heard when. It knows the gateway's own test tones only.
package receiver

import "math"

const (
	rate    = 8000
	frame   = 160 // samples in 20 ms
	silence = "silence"
	unknown = "unknown"
)

// A tone is one that voice-gateway -two-tones plays, as a sine and a cosine
// over a frame. The products of the two are for the fit in classify.
type tone struct {
	name       string
	freq       float64
	sin, cos   [frame]float64
	ss, cc, sc float64
}

func newTone(name string, freq float64) *tone {
	t := &tone{name: name, freq: freq}
	for i := range frame {
		s, c := math.Sincos(2 * math.Pi * freq * float64(i) / rate)
		t.sin[i], t.cos[i] = s, c
		t.ss += s * s
		t.cc += c * c
		t.sc += s * c
	}
	return t
}

var tones = []*tone{newTone("odd", 660), newTone("even", 880), newTone("fallback", 440)}

// heard is what a frame holds: a tone, silence or something unknown.
type heard struct {
	name  string
	tone  *tone // nil if none
	phase float64
}

// classify fits each tone to a frame by least squares. A tone has to have the
// gateway's peak of 8000 within 600 and to leave at most 0.08% of the energy.
func classify(x []int16) heard {
	var energy float64
	for _, v := range x {
		energy += float64(v) * float64(v)
	}
	if energy == 0 {
		return heard{name: silence}
	}
	for _, t := range tones {
		var xs, xc float64
		for i, v := range x {
			xs += float64(v) * t.sin[i]
			xc += float64(v) * t.cos[i]
		}
		det := t.ss*t.cc - t.sc*t.sc
		a, b := (xs*t.cc-xc*t.sc)/det, (xc*t.ss-xs*t.sc)/det
		if energy-a*xs-b*xc <= 0.0008*energy && math.Abs(math.Hypot(a, b)-8000) <= 600 {
			return heard{t.name, t, math.Atan2(b, a)}
		}
	}
	return heard{name: unknown}
}

// follows reports whether h goes on with the tone of prev without a jump.
func (h heard) follows(prev heard) bool {
	want := prev.phase + 2*math.Pi*prev.tone.freq*frame/rate
	return math.Abs(math.Remainder(h.phase-want, 2*math.Pi)) <= 0.04
}

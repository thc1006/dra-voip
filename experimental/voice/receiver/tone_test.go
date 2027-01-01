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
	"math"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/inject"
	mediatone "github.com/thc1006/dra-voip/test/media/tone"
)

func TestClassify(t *testing.T) {
	for _, tone := range tones {
		for deg := range 360 {
			for _, peak := range []float64{7600, 8000, 8400} {
				pcm := mediatone.Sine(tone.freq, peak, float64(deg)*math.Pi/180, rate, 2*frame)
				for _, x := range [][]int16{pcm, g711.Decode(nil, g711.Encode(nil, pcm))} {
					a, b := classify(x[:frame]), classify(x[frame:])
					if a.tone != tone || b.tone != tone || !b.follows(a) {
						t.Fatalf("%s at %d degrees and peak %.0f = %+v, %+v", tone.name, deg, peak, a, b)
					}
				}
			}
		}
	}
}

func TestClassifyGatewayAudio(t *testing.T) {
	for _, tone := range tones {
		var prev heard
		for i, b := range inject.PCMU(tone.freq, 8000, 500) {
			h := classify(g711.Decode(nil, b))
			if h.tone != tone || i > 0 && !h.follows(prev) {
				t.Fatalf("frame %d of %s = %+v after %+v", i, tone.name, h, prev)
			}
			prev = h
		}
	}
}

func TestClassifyUnknown(t *testing.T) {
	sine := func(freq, peak float64) []int16 { return mediatone.Sine(freq, peak, 0, rate, frame) }
	if h := classify(make([]int16, frame)); h.name != silence {
		t.Errorf("zeros = %+v, want %s", h, silence)
	}
	noise, mixed, clipped, tail := make([]int16, frame), sine(660, 8000), sine(660, 8000), sine(660, 8000)
	noise[10] = 1
	for i, v := range sine(880, 8000) {
		mixed[i] += v / 3
	}
	clipped[0] = math.MinInt16
	clear(tail[:frame/10])
	for name, x := range map[string][]int16{
		"one sample": noise, "two tones": mixed, "clipped": clipped, "cut off": tail,
		"quiet tone": sine(660, 7300), "loud tone": sine(660, 8700), "660.9 Hz": sine(660.9, 8000),
	} {
		if h := classify(x); h.name != unknown {
			t.Errorf("%s = %+v, want %s", name, h, unknown)
		}
	}
	for freq := 1.0; freq < rate/2; freq++ {
		if freq == 440 || freq == 660 || freq == 880 {
			continue
		}
		if h := classify(sine(freq, 8000)); h.name != unknown {
			t.Errorf("%.0f Hz = %+v, want %s", freq, h, unknown)
		}
	}
}

func TestFollows(t *testing.T) {
	x := mediatone.Sine(660, 8000, 0, rate, 3*frame)
	first, third := classify(x[:frame]), classify(x[2*frame:])
	if third.follows(first) || first.follows(first) {
		t.Error("a frame follows one that is not right before it")
	}
}

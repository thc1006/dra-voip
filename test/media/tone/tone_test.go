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

package tone_test

import (
	"math"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/tone"
)

const (
	fs  = 8000
	amp = 8192
)

// worst is the largest 20*log10(strongest other tone / own tone) over every
// frequency and 32 phases.
func worst(n int, w tone.Window, pcmu bool) float64 {
	out := math.Inf(-1)
	for _, f := range tone.Frequencies {
		for k := range 32 {
			x := tone.Sine(f, amp, 2*math.Pi*float64(k)/32, fs, n)
			if pcmu {
				x = g711.Decode(nil, g711.Encode(nil, x))
			}
			xf := make([]float64, n)
			for i, v := range x {
				xf[i] = float64(v)
			}
			own := tone.Magnitude(xf, f, fs, w)
			other := 0.0
			for _, g := range tone.Frequencies {
				if g != f {
					other = max(other, tone.Magnitude(xf, g, fs, w))
				}
			}
			out = max(out, 20*math.Log10(other/own))
		}
	}
	return out
}

func TestLeakageLinear(t *testing.T) {
	for _, c := range []struct {
		name string
		w    tone.Window
		want float64
	}{{"rect", tone.Rect, -43.38}, {"hann", tone.Hann, -102.30}} {
		if got := worst(800, c.w, false); math.Abs(got-c.want) > 0.05 {
			t.Errorf("%s: %.2f dB, want %.2f +/- 0.05", c.name, got, c.want)
		}
	}
}

func TestLeakagePCMU(t *testing.T) {
	for _, c := range []struct {
		name string
		n    int
		w    tone.Window
		max  float64
	}{
		{"100 ms rect", 800, tone.Rect, -42.0},
		{"100 ms hann", 800, tone.Hann, -53.5},
		{"1 s rect", 8000, tone.Rect, -64.5},
	} {
		if got := worst(c.n, c.w, true); got > c.max {
			t.Errorf("%s: %.2f dB, want at most %.1f", c.name, got, c.max)
		}
	}
}

func TestIntermodSpacing(t *testing.T) {
	fold := func(f float64) float64 {
		f = math.Mod(math.Abs(f), fs)
		return min(f, fs-f)
	}
	// Third-order products are a+b+c and a+b-c over the tones, repeats
	// allowed; a+b-c with c equal to a or b is a tone, not a product.
	minDist := math.Inf(1)
	for _, a := range tone.Frequencies {
		for _, b := range tone.Frequencies {
			for _, c := range tone.Frequencies {
				products := []float64{a + b + c}
				if c != a && c != b {
					products = append(products, a+b-c)
				}
				for _, p := range products {
					for _, g := range tone.Frequencies {
						minDist = min(minDist, math.Abs(fold(p)-g))
					}
				}
			}
		}
	}
	if minDist != 28 {
		t.Errorf("minimum intermod distance %v Hz, want 28", minDist)
	}
}

func TestMagnitudeZeroInput(t *testing.T) {
	x := make([]float64, 800)
	for _, w := range []tone.Window{tone.Rect, tone.Hann} {
		for _, f := range tone.Frequencies {
			if got := tone.Magnitude(x, f, fs, w); got != 0 {
				t.Errorf("window %d, %v Hz: %v, want exactly 0", w, f, got)
			}
		}
	}
}

func TestSineRoundsHalfToEven(t *testing.T) {
	// amplitude 2.5 at phase pi/2 gives 2.5 at t=0, which rounds to 2, not 3.
	if got := tone.Sine(100, 2.5, math.Pi/2, fs, 1); got[0] != 2 {
		t.Errorf("got %d, want 2", got[0])
	}
	if got := tone.Sine(100, 3.5, math.Pi/2, fs, 1); got[0] != 4 {
		t.Errorf("got %d, want 4", got[0])
	}
}

func TestSineClampsToInt16(t *testing.T) {
	// A peak at +40000 and -40000 would wrap without the clamp.
	got := tone.Sine(100, 40000, math.Pi/2, fs, 1)
	if got[0] != math.MaxInt16 {
		t.Errorf("positive peak %d, want %d", got[0], math.MaxInt16)
	}
	got = tone.Sine(100, -40000, math.Pi/2, fs, 1)
	if got[0] != math.MinInt16 {
		t.Errorf("negative peak %d, want %d", got[0], math.MinInt16)
	}
	if got := tone.Sine(100, 32767, math.Pi/2, fs, 1); got[0] != 32767 {
		t.Errorf("amplitude 32767 gave %d", got[0])
	}
}

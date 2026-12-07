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

package g0a

import (
	"math"
	"math/cmplx"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func sine(f, amp float64, n int) []int16 { return tone.Sine(f, amp, 0, 8000, n) }

func TestToneOK(t *testing.T) {
	if err := CheckTone(sine(643, ToneAmplitude, 3*8000), 643, 1031, ToneAmplitude); err != nil {
		t.Error(err)
	}
}

func toneFails(t *testing.T, s []int16) {
	t.Helper()
	if err := CheckTone(s, 643, 1031, ToneAmplitude); err == nil {
		t.Error("CheckTone passed")
	}
}

func TestToneAllZero(t *testing.T) { toneFails(t, make([]int16, 3*8000)) }

func TestToneWrong(t *testing.T) { toneFails(t, sine(1031, ToneAmplitude, 3*8000)) }

func TestToneBoth(t *testing.T) {
	s := sine(643, ToneAmplitude/2, 3*8000)
	for i, v := range sine(1031, ToneAmplitude/2, 3*8000) {
		s[i] += v
	}
	toneFails(t, s)
}

// TestToneQuiet: about 7% of the ideal magnitude, under the 10% floor.
func TestToneQuiet(t *testing.T) { toneFails(t, sine(643, 600, 3*8000)) }

func TestToneShort(t *testing.T) { toneFails(t, sine(643, ToneAmplitude, 4000)) }

func TestToneCheckWithMarkers(t *testing.T) {
	// What ua-b receives from ua-a: tone A with its markers, after mu-law.
	s := playfile.Reference(playfile.Build(playfile.Spec{UA: "ua-a", Freq: 643, Amplitude: ToneAmplitude, Seconds: 3}))
	if err := CheckTone(s, 643, 1031, ToneAmplitude); err != nil {
		t.Error(err)
	}
}

// TestToneMarkerMargin bounds what the time markers add to the ratio
// CheckTone limits to a hundredth, in every one-second window of the play
// files of the longest call g0run accepts. The tones have whole cycles in a
// second, so a window's magnitudes depend only on the markers at the second
// boundary inside it and on where the boundary falls; the tone alone gives
// at most 0.0006. Every second has a marker of its own, so the worst ratio
// grows with the length of the file: 0.0057 within 20 s, 0.0092 within the
// 1820 s of a 30 minute call.
func TestToneMarkerMargin(t *testing.T) {
	const limit, n = 0.0093, playfile.MarkerSamples
	topo := topology.G0a()
	for _, c := range []Call{{Caller: "ua-a", Callee: "ua-b"}, {Caller: "ua-c", Callee: "ua-d"}} {
		c.Duration = 30 * time.Minute
		for _, ua := range []string{c.Caller, c.Callee} {
			t.Run(ua, func(t *testing.T) {
				t.Parallel()
				spec, err := PlaySpec(topo, ua, c, 0, DefaultTone)
				if err != nil {
					t.Fatal(err)
				}
				own := slices.Index(tone.Frequencies[:], spec.Freq)
				ms := markerSums(ua, spec.Seconds, spec.Amplitude)
				// The model against the windows of a real play file.
				short := spec
				short.Seconds = 3
				x := playfile.Reference(playfile.Build(short))
				h := toneHole(short)
				for _, p := range []int{0, 1, n / 2, n - 1, n, sampleRate / 2} {
					v := windowSums(h, ms, 1, min(p, n))
					w := make([]float64, sampleRate)
					for k := range w {
						w[k] = float64(x[sampleRate+p+k])
					}
					for i, f := range tone.Frequencies {
						if d := math.Abs(tone.Magnitude(w, f, sampleRate, tone.Rect) - cmplx.Abs(v[i])); d > 1e-6*cmplx.Abs(v[own]) {
							t.Fatalf("window at %d, %g Hz: the model is off by %g", sampleRate+p, f, d)
						}
					}
				}
				worst := 0.0 // of leak^2/own^2
				for seed := range uint64(DefaultTone.Phases) {
					if spec, err = PlaySpec(topo, ua, c, seed, DefaultTone); err != nil {
						t.Fatal(err)
					}
					h := toneHole(spec)
					for s := 0; s+1 < spec.Seconds; s++ {
						for p := 0; p <= n; p++ {
							v := windowSums(h, ms, s, p)
							o := real(v[own])*real(v[own]) + imag(v[own])*imag(v[own])
							for i, l := range v {
								if i != own {
									worst = max(worst, (real(l)*real(l)+imag(l)*imag(l))/o)
								}
							}
						}
					}
				}
				if !(math.Sqrt(worst) <= limit) {
					t.Errorf("worst leak/own %.5f in %d s, over %g", math.Sqrt(worst), spec.Seconds, limit)
				}
				t.Logf("worst leak/own %.5f in %d s", math.Sqrt(worst), spec.Seconds)
			})
		}
	}
}

// dft returns x[k]*exp(-j*2*pi*f*k/sampleRate).
func dft(x int16, f float64, k int) complex128 {
	return complex(float64(x), 0) * cmplx.Exp(complex(0, -2*math.Pi*f*float64(k)/sampleRate))
}

// markerSums returns, for each second of ua's play file, the prefix sums of
// dft over its marker after mu-law at the four tone frequencies.
func markerSums(ua string, seconds, amp int) [][len(tone.Frequencies)][playfile.MarkerSamples + 1]complex128 {
	out := make([][len(tone.Frequencies)][playfile.MarkerSamples + 1]complex128, seconds)
	for s := range out {
		for k, v := range playfile.Reference(playfile.Marker(ua, s, amp)) {
			for i, f := range tone.Frequencies {
				out[s][i][k+1] = out[s][i][k] + dft(v, f, k)
			}
		}
	}
	return out
}

// toneHole returns the sums of dft over one second of spec's tone after
// mu-law, without the samples a marker replaces.
func toneHole(spec playfile.Spec) (h [len(tone.Frequencies)]complex128) {
	x := playfile.Reference(tone.Sine(spec.Freq, float64(spec.Amplitude), spec.Phase, sampleRate, sampleRate))
	for k := playfile.MarkerSamples; k < sampleRate; k++ {
		for i, f := range tone.Frequencies {
			h[i] += dft(x[k], f, k)
		}
	}
	return h
}

// windowSums returns, up to a common phase, the sums of dft over the window
// that starts p samples after second s, for p up to MarkerSamples; a later
// start in the second holds the same samples modulo one second. The first p
// marker samples come from second s+1, the others from second s.
func windowSums(h [len(tone.Frequencies)]complex128, ms [][len(tone.Frequencies)][playfile.MarkerSamples + 1]complex128,
	s, p int) (v [len(tone.Frequencies)]complex128) {
	const n = playfile.MarkerSamples
	for i := range v {
		v[i] = h[i] + ms[s+1][i][p] + ms[s][i][n] - ms[s][i][p]
	}
	return v
}

func TestCheckToneFloorFollowsAmplitude(t *testing.T) {
	// A tone at 600 is under a tenth of 8192 but over a tenth of 4096.
	s := sine(643, 600, 3*8000)
	if err := CheckTone(s, 643, 1031, 8192); err == nil {
		t.Error("600 passed the floor of amplitude 8192")
	}
	if err := CheckTone(s, 643, 1031, 4096); err != nil {
		t.Errorf("600 failed the floor of amplitude 4096: %v", err)
	}
}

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
	"errors"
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

// CheckToneFloor passes the peer's tone beside too much of the own one.
func TestToneFloor(t *testing.T) {
	s := sine(643, ToneAmplitude, 3*8000)
	for i, v := range sine(1031, ToneAmplitude/50, 3*8000) {
		s[i] += v
	}
	toneFails(t, s)
	if err := CheckToneFloor(s, 643, ToneAmplitude); err != nil {
		t.Error(err)
	}
	if err := CheckToneFloor(s, 1031, ToneAmplitude); err == nil {
		t.Error("CheckToneFloor passed a tone at a fiftieth of its amplitude")
	}
}

// TestToneFaintOwn has CheckTone tell frames that the jitter buffer dropped
// from an echo.
func TestToneFaintOwn(t *testing.T) {
	s := sine(643, ToneAmplitude, 3*8000)
	for i := 9; i >= 0; i-- {
		s = slices.Delete(s, 8000+480*i, 8080+480*i) // 10 ms each 60 ms
	}
	if err := CheckTone(s, 643, 1031, ToneAmplitude); !errors.Is(err, ErrFaintOwnTone) {
		t.Errorf("ten dropped frames: %v, want ErrFaintOwnTone", err)
	}
	s = sine(643, ToneAmplitude, 3*8000)
	for i, v := range sine(1031, ToneAmplitude/8, 3*8000) {
		s[i] += v
	}
	for name, s := range map[string][]int16{"an echo": s, "an echo alone": sine(1031, ToneAmplitude, 3*8000)} {
		if err := CheckTone(s, 643, 1031, ToneAmplitude); !errors.Is(err, ErrOwnTone) {
			t.Errorf("%s: %v, want ErrOwnTone", name, err)
		}
	}
}

// CheckToneStart allows 5 quiet stretches of 20 ms in the first 3 s, not 6.
func TestToneStart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		quiet int
		ok    bool
	}{{"tone from the start", 0, true}, {"5 quiet", 5, true}, {"6 quiet", 6, false}, {"1 s quiet", 50, false}} {
		s := slices.Concat(make([]int16, tc.quiet*160), sine(643, ToneAmplitude, 3*8000-tc.quiet*160))
		if err := CheckToneStart(s, 643, ToneAmplitude); (err == nil) != tc.ok {
			t.Errorf("%s: %v, want ok %v", tc.name, err, tc.ok)
		}
	}
	if err := CheckToneStart(sine(643, ToneAmplitude, 3*8000-1), 643, ToneAmplitude); err == nil {
		t.Error("CheckToneStart passed a recording under 3 s")
	}
	s := playfile.Reference(playfile.Build(playfile.Spec{UA: "ua-a", Freq: 643, Amplitude: ToneAmplitude, Seconds: 3}))
	if err := CheckToneStart(s, 643, ToneAmplitude); err != nil {
		t.Errorf("tone with its markers: %v", err)
	}
}

func TestToneCheckWithMarkers(t *testing.T) {
	// What ua-b receives from ua-a: tone A with its markers, after mu-law.
	s := playfile.Reference(playfile.Build(playfile.Spec{UA: "ua-a", Freq: 643, Amplitude: ToneAmplitude, Seconds: 3}))
	if err := CheckTone(s, 643, 1031, ToneAmplitude); err != nil {
		t.Error(err)
	}
}

// TestToneMarkerMargin bounds the ratio CheckTone limits to a hundredth in
// windows of the play files of the longest call g0run accepts, for every
// tone phase. Each window holds the tail of one second's marker and the
// head of the next, as Build puts them; with the marker left out, what
// remains is tone alone, so the ratio no longer grows with the call.
func TestToneMarkerMargin(t *testing.T) {
	const limit, n = 0.0012, playfile.MarkerSamples
	topo := topology.G0a()
	for _, c := range []Call{{Caller: "ua-a", Callee: "ua-b"}, {Caller: "ua-c", Callee: "ua-d"}} {
		c.Duration = 30 * time.Minute
		for _, ua := range []string{c.Caller, c.Callee} {
			t.Run(ua, func(t *testing.T) {
				t.Parallel()
				worst := 0.0
				for seed := range DefaultTone.Phases {
					spec, err := PlaySpec(topo, ua, c, uint64(seed), DefaultTone)
					if err != nil {
						t.Fatal(err)
					}
					sine := tone.Sine(spec.Freq, float64(spec.Amplitude), spec.Phase, sampleRate, 2*sampleRate)
					// Seconds spread over the file, other ones for each phase.
					for s := seed; s+1 < spec.Seconds; s += 607 {
						b := slices.Clone(sine)
						copy(b, playfile.Marker(ua, s, spec.Amplitude))
						copy(b[sampleRate:], playfile.Marker(ua, s+1, spec.Amplitude))
						b = playfile.Reference(b)
						for _, p := range []int{0, 1, n / 2, n - 1, n, sampleRate / 2} {
							x := withoutMarker(b[p:p+sampleRate], spec.Freq)
							own := tone.Magnitude(x, spec.Freq, sampleRate, tone.Rect)
							for _, f := range tone.Frequencies {
								if f != spec.Freq {
									worst = max(worst, tone.Magnitude(x, f, sampleRate, tone.Rect)/own)
								}
							}
						}
					}
				}
				if !(worst <= limit) {
					t.Errorf("worst leak/own %.5f, over %g", worst, limit)
				}
				t.Logf("worst leak/own %.5f", worst)
			})
		}
	}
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

// A second with little or none of want has no leak from it, and still
// shows the other tone.
func TestLeak(t *testing.T) {
	const want, other = 643, 1031
	short := sine(want, ToneAmplitude, 8000)
	clear(short[320:])
	for _, tc := range []struct {
		name string
		s    []int16
		leak bool
	}{
		{"want", sine(want, ToneAmplitude, 8000), false},
		{"silence", make([]int16, 8000), false},
		// withoutMarker takes out 20 ms of it.
		{"40 ms of want", short, false},
		{"other", sine(other, ToneAmplitude, 8000), true},
	} {
		// Written so that NaN counts too.
		if got := Leak(tc.s, want, other); !(got <= 0.01) != tc.leak {
			t.Errorf("%s: Leak() = %.3g, want over 0.01 %t", tc.name, got, tc.leak)
		}
	}
}

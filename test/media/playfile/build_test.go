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

package playfile_test

import (
	"math"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
)

// sine is round(amp*sin(2*pi*freq*i/8000 + phase)), worked out here
// rather than with tone.Sine.
func sine(freq, amp, phase float64, i int) int {
	return int(math.RoundToEven(amp * math.Sin(2*math.Pi*freq*float64(i)/8000+phase)))
}

func TestBuildMarkersInPlace(t *testing.T) {
	// 643.4 Hz has no whole number of periods in a second, so the three seconds differ.
	spec := playfile.Spec{UA: "ua-a", Freq: 643.4, Amplitude: 8192, Phase: 0.3, Seconds: 3}
	b := playfile.Build(spec)
	if len(b) != 3*8000 {
		t.Fatalf("%d samples, want %d", len(b), 3*8000)
	}
	for s, start := range []int64{0, 8000, 16000} {
		if got := playfile.MarkerStart(spec, s); got != start {
			t.Errorf("MarkerStart(%d) = %d, want %d", s, got, start)
		}
		if m := playfile.Marker("ua-a", s, 8192); !slices.Equal(b[start:start+160], m) {
			t.Errorf("second %d: marker not in place", s)
		}
	}
	for _, s := range []int{-1, 3} {
		if got := playfile.MarkerStart(spec, s); got != -1 {
			t.Errorf("MarkerStart(%d) = %d, want -1", s, got)
		}
	}
	for i, v := range b {
		if i%8000 >= 160 && int(v) != sine(643.4, 8192, 0.3, i) {
			t.Fatalf("sample %d is %d, want the tone's %d", i, v, sine(643.4, 8192, 0.3, i))
		}
	}
}

// level is the Hann-windowed Goertzel magnitude of second s of b at freq,
// after the marker, relative to that of a full tone.
func level(b []int16, s int, freq float64) float64 {
	x := make([]float64, 8000-160)
	for i := range x {
		x[i] = float64(b[s*8000+160+i])
	}
	return tone.Magnitude(x, freq, 8000, tone.Hann) / (8192 * float64(len(x)) / 4)
}

func TestBuildMix(t *testing.T) {
	// ua-b's 1031 Hz with 1523 Hz from second 5 on: a second tone that
	// starts mid-file.
	spec := playfile.Spec{UA: "ua-b", Freq: 1031, Amplitude: 8192, Seconds: 7, Mix: &playfile.Mix{Freq: 1523, FromSecond: 5}}
	b := playfile.Build(spec)
	if len(b) != 7*8000 {
		t.Fatalf("%d samples, want %d", len(b), 7*8000)
	}
	// Up to the mix, the tone alone, sample for sample.
	for i := 4*8000 + 160; i < 5*8000; i++ {
		if int(b[i]) != sine(1031, 8192, 0, i) {
			t.Fatalf("sample %d is %d, want the tone's %d before the mix", i, b[i], sine(1031, 8192, 0, i))
		}
	}
	if l := level(b, 6, 1523); l < 0.9 {
		t.Errorf("1523 Hz at %.3g in second 6, after the mix", l)
	}
	for _, s := range []int{4, 6} {
		if l := level(b, s, 1031); l < 0.9 {
			t.Errorf("1031 Hz at %.3g in second %d", l, s)
		}
	}
	for _, s := range []int{5, 6} {
		if !slices.Equal(b[s*8000:s*8000+160], playfile.Marker("ua-b", s, 8192)) {
			t.Errorf("second %d: the mix changed the marker", s)
		}
	}

	// Near full scale the sum is clamped, not wrapped.
	spec = playfile.Spec{UA: "ua-b", Freq: 1031, Amplitude: 30000, Phase: 0.5, Seconds: 2, Mix: &playfile.Mix{Freq: 1523, FromSecond: 1}}
	if b = playfile.Build(spec); len(b) != 2*8000 {
		t.Fatalf("%d samples, want %d", len(b), 2*8000)
	}
	// The markers take the file's amplitude.
	for s := range 2 {
		if !slices.Equal(b[s*8000:s*8000+160], playfile.Marker("ua-b", s, 30000)) {
			t.Errorf("second %d: no marker at amplitude 30000", s)
		}
	}
	clamped := 0
	for i := 8000 + 160; i < len(b); i++ {
		v := sine(1031, 30000, 0.5, i) + sine(1523, 30000, 0.5, i)
		if w := min(max(v, math.MinInt16), math.MaxInt16); int(b[i]) != w {
			t.Fatalf("sample %d is %d, want %d", i, b[i], w)
		}
		if v != int(b[i]) {
			clamped++
		}
	}
	if clamped == 0 {
		t.Error("no sample needed clamping")
	}
}

func TestReferenceIdempotent(t *testing.T) {
	// From the mu-law algorithm by hand: -1 encodes to 0x7E, which decodes to -8.
	if got := playfile.Reference([]int16{0, 1000, -1}); !slices.Equal(got, []int16{0, 988, -8}) {
		t.Errorf("Reference(0, 1000, -1) = %v, want [0 988 -8]", got)
	}
	all := make([]int16, 0, 1<<16)
	for v := math.MinInt16; v <= math.MaxInt16; v++ {
		all = append(all, int16(v))
	}
	r := playfile.Reference(all)
	if !slices.Equal(playfile.Reference(r), r) {
		t.Error("Reference changes its own output")
	}
	if i := slices.Index(g711.Encode(nil, r), 0x7F); i >= 0 {
		t.Errorf("reference sample %d encodes to 0x7F", r[i])
	}
}

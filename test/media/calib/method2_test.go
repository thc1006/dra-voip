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

package calib_test

import (
	"math"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func samples(n int, correct, wrong func(i int) float64) []calib.Sample {
	var out []calib.Sample
	for i := range n {
		out = append(out, calib.Sample{Correct: correct(i), Wrong: wrong(i)})
	}
	return out
}

func TestDeriveMethod2(t *testing.T) {
	s := samples(20, func(i int) float64 { return 0.95 + 0.002*float64(i) }, func(i int) float64 { return 0.3 + 0.001*float64(i) })
	m := calib.DeriveMethod2(s, 0)
	minWrong := 0.3 + 0.001*19
	want := align.Method2{Enabled: true, MinCorr: (0.95 + minWrong) / 2, MinGap: 0.65 / 2, MaxResidual: (1 - 0.95) * 1.5}
	if th := m.Thresholds; !th.Enabled || !near(th.MinCorr, want.MinCorr) || !near(th.MinGap, want.MinGap) || !near(th.MaxResidual, want.MaxResidual) {
		t.Errorf("thresholds %+v, want %+v", th, want)
	}
	if m.Markers != 20 || m.MinCorrect != 0.95 || m.MaxWrong != minWrong || !near(m.MinMargin, 0.65) || !near(m.MaxResidual, 0.05) {
		t.Errorf("statistics %+v", m)
	}
}

// Fewer than 20 labeled markers, or correct and wrong correlations that
// do not separate, disable method 2.
func TestDeriveMethod2Disabled(t *testing.T) {
	good := func(int) float64 { return 0.97 }
	bad := func(int) float64 { return 0.4 }
	for name, s := range map[string][]calib.Sample{
		"19 markers": samples(19, good, bad),
		"overlap":    append(samples(19, good, bad), calib.Sample{Correct: 0.35, Wrong: 0.1}),
		"touch":      append(samples(19, good, bad), calib.Sample{Correct: 0.4, Wrong: 0.1}),
		"none":       nil,
	} {
		if m := calib.DeriveMethod2(s, 0); m.Thresholds.Enabled {
			t.Errorf("%s: enabled with %+v", name, m)
		}
	}
}

// Changing only the marker's amplitude keeps its label, and the
// correlation there stays 1.
func TestMeasureAmplitudeOnly(t *testing.T) {
	spec := playfile.Spec{UA: "ua-a", Freq: 643, Amplitude: 8192, Seconds: 4}
	wav := playfile.Reference(playfile.Build(spec))
	x := slices.Clone(wav[2*8000 : 2*8000+160])
	for k := 2 * 8000; k < 2*8000+160; k++ {
		wav[k] /= 2
	}
	label, ok := calib.MarkerLabel(frames(len(wav)/80), 2*8000)
	if !ok || label != 2*8000 {
		t.Fatalf("label %d, %v, want %d", label, ok, 2*8000)
	}
	s, ok := calib.Measure(wav, x, label, label-7840, label+7840)
	if !ok || !near(s.Correct, 1) || s.Wrong > 0.5 {
		t.Errorf("sample %+v, %v, want 1 at the label", s, ok)
	}
	if pos, _, _, _ := align.Peak(wav, x, label-7840, label+7840); pos != label {
		t.Errorf("peak at %d, want the label %d", pos, label)
	}
}

// A synthetic recording with a frame deleted before the marker and the
// marker's amplitude changed: the label is where the marker is, and the
// correlation peak of method 2 is at the label.
func TestMeasureSynthetic(t *testing.T) {
	spec := playfile.Spec{UA: "ua-a", Freq: 643, Amplitude: 8192, Seconds: 4}
	ref := playfile.Reference(playfile.Build(spec))
	src := frames(len(ref)/80, op{"del", 40})
	var wav []int16
	for _, i := range src {
		wav = append(wav, ref[i])
	}
	label, ok := calib.MarkerLabel(src, 2*8000)
	if !ok || label != 2*8000-80 {
		t.Fatalf("label %d, %v, want %d", label, ok, 2*8000-80)
	}
	for k := label; k < label+160; k++ {
		wav[k] = int16(0.7*float64(wav[k])) + int16(k%7)
	}
	x := ref[2*8000 : 2*8000+160]
	s, ok := calib.Measure(wav, x, label, label-7840, label+7840)
	if !ok || s.Correct < 0.99 || s.Wrong > 0.5 {
		t.Errorf("sample %+v, %v, want a correct peak", s, ok)
	}
	if pos, _, _, _ := align.Peak(wav, x, label-7840, label+7840); pos != label {
		t.Errorf("peak at %d, want the label %d", pos, label)
	}
	clear(wav[label : label+160])
	if s, ok := calib.Measure(wav, x, label, label-7840, label+7840); ok {
		t.Errorf("constant at the label: %+v, want no sample", s)
	}
}

// markerWAV returns a reference recording and its marker at 2 s.
func markerWAV() ([]int16, []int16) {
	wav := playfile.Reference(playfile.Build(playfile.Spec{UA: "ua-a", Freq: 643, Amplitude: 8192, Seconds: 4}))
	return wav, slices.Clone(wav[2*8000 : 2*8000+160])
}

// perfect is labeled markers that all correlate at exactly 1, as the
// generator's copied markers do.
func perfect() []calib.Sample {
	return samples(20, func(int) float64 { return 1 }, func(int) float64 { return 0.37 })
}

func TestResidualFloorOnly(t *testing.T) {
	_, x := markerWAV()
	floor := calib.ResidualFloor(x)
	if m := calib.DeriveMethod2(perfect(), floor); m.Thresholds.MaxResidual != floor || floor <= 0 || floor > 1e-6 {
		t.Errorf("residual tolerance %v with floor %v, want the floor, above 0 and under 1e-6", m.Thresholds.MaxResidual, floor)
	}
}

// TestResidualFloorValue takes 3 and -1 twice: a mean of 1 and squared
// deviations of 16 give 2*4/16, plus 4 rounding steps.
func TestResidualFloorValue(t *testing.T) {
	if got, want := calib.ResidualFloor([]int16{3, -1, 3, -1}), 0.5+0x1p-50; got != want {
		t.Errorf("floor = %v, want %v", got, want)
	}
}

// TestMethod2KeepsAmplitudeOnly accepts a marker whose amplitude alone
// changed, at its label, and rejects one shifted by 80 samples: inserted
// before and dropped after, or the reverse, so that equal distances put
// the label 10 ms off.
func TestMethod2KeepsAmplitudeOnly(t *testing.T) {
	wav, x := markerWAV()
	m := calib.DeriveMethod2(perfect(), calib.ResidualFloor(x)).Thresholds
	quieter := slices.Clone(wav)
	for k := 2 * 8000; k < 2*8000+160; k++ {
		quieter[k] = int16(0.7 * float64(quieter[k]))
	}
	s, ok := calib.Measure(quieter, x, 2*8000, 2*8000-7840, 2*8000+7840)
	if !ok || s.Correct == 1 || !m.Accept(s.Correct, s.Wrong) {
		t.Errorf("amplitude only: %+v, %v, want below 1 and accepted by %+v", s, ok, m)
	}
	for _, shift := range []int{80, -80} {
		s, ok := calib.Measure(wav, x, int64(2*8000-shift), 2*8000-7840, 2*8000+7840)
		if !ok || m.Accept(s.Correct, s.Wrong) {
			t.Errorf("label %+d samples off: %+v, %v, want rejected by %+v", -shift, s, ok, m)
		}
	}
}

// TestSeedMethod2 derives method 2 from the markers plcgen labeled, as
// test/media/oracle-v1.json records it: the residual floor is the largest
// of the reference markers of the generator's inputs, 20 s of each UA.
func TestSeedMethod2(t *testing.T) {
	seed, _, err := oracle.Load("../oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	labels, err := os.ReadFile("testdata/method2-labels.tsv")
	if err != nil {
		t.Fatal(err)
	}
	var s []calib.Sample
	for line := range strings.Lines(string(labels)) {
		c := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if strings.HasPrefix(c[0], "#") || c[0] == "job" {
			continue
		}
		if len(c) != 4 {
			t.Fatalf("label line %q, want 4 fields", line)
		}
		correct, err1 := strconv.ParseFloat(c[2], 64)
		wrong, err2 := strconv.ParseFloat(c[3], 64)
		if err1 != nil || err2 != nil {
			t.Fatalf("label line %q: %v, %v", line, err1, err2)
		}
		s = append(s, calib.Sample{Correct: correct, Wrong: wrong})
	}
	var floor float64
	for _, ua := range []string{"ua-a", "ua-b", "ua-c", "ua-d"} {
		for sec := range 20 {
			floor = max(floor, calib.ResidualFloor(playfile.Reference(playfile.Marker(ua, sec, seed.Tone.Amplitude))))
		}
	}
	want := calib.WithMethod2(seed, calib.DeriveMethod2(s, floor), seed.Method2.Generator)
	if !reflect.DeepEqual(seed.Method2, want.Method2) || !slices.Equal(seed.Provenance, want.Provenance) {
		t.Errorf("seed method2 %+v\nprovenance %+v\nwant %+v\n%+v", seed.Method2, seed.Provenance, want.Method2, want.Provenance)
	}
}

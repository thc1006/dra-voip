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

package grid

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"testing"

	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
)

// ref is tone f at amplitude amp and phase 2*pi*k/phases through PCMU.
func ref(f float64, amp, k, phases, n int) []int16 {
	return playfile.Reference(tone.Sine(f, float64(amp), 2*math.Pi*float64(k)/float64(phases), sampleRate, n))
}

// worstLeak returns the highest level of another tone in n samples of
// each tone at each phase, through PCMU, and the range of the own level.
func worstLeak(amp, phases, n int) (leak, ownLo, ownHi float64) {
	leak, ownLo, ownHi = math.Inf(-1), math.Inf(1), math.Inf(-1)
	for _, f := range tone.Frequencies {
		for k := range phases {
			x := ref(f, amp, k, phases, n)
			own := Level(x, f, amp)
			ownLo, ownHi = min(ownLo, own), max(ownHi, own)
			for _, g := range tone.Frequencies {
				if g != f {
					leak = max(leak, Level(x, g, amp))
				}
			}
		}
	}
	return leak, ownLo, ownHi
}

func TestCells(t *testing.T) {
	if cell, sub := Cells(oracle.Grid{CellMs: 100, SubMs: 40}); cell != 800 || sub != 320 {
		t.Errorf("Cells = %d, %d; want 800, 320", cell, sub)
	}
}

func TestLevelPureTone(t *testing.T) {
	for _, n := range []int{800, 320} {
		if _, lo, hi := worstLeak(8192, 32, n); lo < -1.5 || hi > 0.5 {
			t.Errorf("%d samples: own level %.3f to %.3f dB, want -1.5 to 0.5", n, lo, hi)
		}
	}
}

func TestLevelLeakMatchesDesign(t *testing.T) {
	for _, c := range []struct {
		n      int
		lo, hi float64
	}{{800, -54.1, -53.9}, {320, -50.6, -50.4}} {
		if leak, _, _ := worstLeak(8192, 32, c.n); leak < c.lo || leak > c.hi {
			t.Errorf("%d samples: worst leak %.3f dB, want %g to %g", c.n, leak, c.lo, c.hi)
		}
	}
}

func TestLevelZero(t *testing.T) {
	if l := Level(make([]int16, 800), 643, 8192); !math.IsInf(l, -1) {
		t.Errorf("silence: %g, want -Inf", l)
	}
}

func TestLevelNoise(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	x := make([]int16, 800)
	for i := range x {
		x[i] = int16(r.IntN(201) - 100)
	}
	for _, f := range tone.Frequencies {
		if l := Level(x, f, 8192); !(l < -30) {
			t.Errorf("%g Hz in noise of amplitude 100: %.1f dB, want under -30", f, l)
		}
	}
}

// leakProblems reports each batch whose cell or subwindow threshold does
// not clear p's worst PCMU leak by 10 dB.
func leakProblems(p oracle.Params) []string {
	var out []string
	cell, sub := Cells(p.Grid)
	cellLeak, _, _ := worstLeak(p.Tone.Amplitude, p.Tone.Phases, cell)
	subLeak, _, _ := worstLeak(p.Tone.Amplitude, p.Tone.Phases, sub)
	for _, b := range p.Batches {
		for _, c := range []struct {
			name string
			leak float64
			t    oracle.Threshold
		}{{"cell", cellLeak, b.Detection.Cell}, {"subwindow", subLeak, b.Detection.Subwindow}} {
			if !(c.leak <= c.t.MidpointDb-10) {
				out = append(out, fmt.Sprintf("%s %s: worst leak %.2f dB is over the midpoint %.2f dB less 10", b.Name, c.name, c.leak, c.t.MidpointDb))
			}
		}
	}
	return out
}

// TestLevelLeakOracle checks the oracle settings in $ORACLE, or the
// fixture, against the worst leak of their tone and grid.
func TestLevelLeakOracle(t *testing.T) {
	p, _, err := oracle.Load(cmp.Or(os.Getenv("ORACLE"), "../oracle/testdata/oracle-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if out := leakProblems(p); len(out) > 0 {
		t.Error(out)
	}
	p.Batches[0].Detection.Subwindow.MidpointDb = -45
	if out := leakProblems(p); len(out) != 1 {
		t.Errorf("subwindow midpoint -45 dB: %q, want one problem", out)
	}
}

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

package clock_test

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/thc1006/dra-voip/test/media/clock"
)

const r = 0.25

// run sends a probe every 2 ms of host time for n probes, each with its own
// transit times around s's.
func (s sim) run(rng *rand.Rand, n int) []clock.Probe {
	var probes []clock.Probe
	for i := range n {
		p := s
		p.out *= 0.5 + rng.Float64()
		p.back *= 0.5 + rng.Float64()
		probe, _, _ := p.probe(int64(i), float64(i)*2e6)
		probes = append(probes, probe)
	}
	return probes
}

// thetaAt is the true theta when the VM's clock reads v.
func (s sim) thetaAt(v float64) float64 { return s.offset((v - s.theta) / s.rate) }

// contains checks Epsilon at count random readings between the first and
// last probes.
func contains(t *testing.T, s sim, probes []clock.Probe, rng *rand.Rand, count int) {
	t.Helper()
	first, last := probes[0].T3, probes[len(probes)-1].T2
	for range count {
		v := first + rng.Int64N(last-first)
		lo, hi, eps, err := clock.Epsilon(probes, v, r)
		theta := s.thetaAt(float64(v))
		if err != nil || theta < lo || theta > hi || math.Abs(theta) > eps {
			t.Fatalf("%+v at %d: theta %.0f, got [%.0f, %.0f] eps %.0f, %v", s, v, theta, lo, hi, eps, err)
		}
	}
}

func TestEpsilonContainsTheta(t *testing.T) {
	rng := rand.New(rand.NewPCG(41, 42))
	for _, tc := range []struct {
		name      string
		host, vm  float64 // offsets from true time, ns
		rate      float64
		out, back float64
	}{
		{"vm 40 ms fast", 0, 40e6, 1, 0.2e6, 3e6},
		{"vm 40 ms slow", 0, -40e6, 1, 0.2e6, 3e6},
		{"both 20 ms ahead", 20e6, 20e6, 1, 3e6, 0.2e6},
		{"host ahead, vm behind", 20e6, -20e6, 1, 0.2e6, 3e6},
		{"vm 40 ms fast and 10% faster", 0, 40e6, 1.1, 0.2e6, 3e6},
		{"vm 40 ms slow and 10% slower", 0, -40e6, 0.9, 3e6, 0.2e6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sim{theta: tc.vm - tc.host, rate: tc.rate, out: tc.out, back: tc.back, proc: 50e3}
			contains(t, s, s.run(rng, 500), rng, 200)
		})
	}
}

// TestEpsilonRateChange probes every 100 ms while theta changes at the rate
// bound, per ns of the VM's clock, in either direction.
func TestEpsilonRateChange(t *testing.T) {
	rng := rand.New(rand.NewPCG(43, 44))
	for _, rate := range []float64{1 / (1 - r), 1 / (1 + r)} {
		s := sim{theta: 3e6, rate: rate, out: 0.2e6, back: 0.3e6, proc: 50e3}
		var probes []clock.Probe
		for i := range 20 {
			p, _, _ := s.probe(int64(i), float64(i)*100e6)
			probes = append(probes, p)
		}
		contains(t, s, probes, rng, 500)
	}
}

// TestEpsilonStraddle reads the VM's clock while a probe is being answered:
// the probe still counts, its upper bound carried from T2 and its lower
// bound from T3. The other probes are a second away.
func TestEpsilonStraddle(t *testing.T) {
	probes := []clock.Probe{
		{Seq: 0, T1: 0, T2: 0.1e6, T3: 0.2e6, T4: 0.3e6},
		{Seq: 1, T1: 1000e6, T2: 1000.1e6, T3: 1010.1e6, T4: 1010.2e6},
		{Seq: 2, T1: 2000e6, T2: 2000.1e6, T3: 2000.2e6, T4: 2000.3e6},
	}
	lo, hi, eps, err := clock.Epsilon(probes, 1005e6, r)
	if err != nil || lo != -0.1e6-r*5.1e6 || hi != 0.1e6+r*4.9e6 || eps != -lo {
		t.Errorf("got [%.0f, %.0f] eps %.0f, %v; want [%.0f, %.0f]", lo, hi, eps, err, -0.1e6-r*5.1e6, 0.1e6+r*4.9e6)
	}
}

// TestEpsilonLostWidens loses every probe within 60 ms of a reading. Epsilon
// takes the nearest probes that came back, and the bounds widen.
func TestEpsilonLostWidens(t *testing.T) {
	rng := rand.New(rand.NewPCG(45, 46))
	s := sim{theta: 0.3e6, rate: 1, out: 0.2e6, back: 0.3e6, proc: 50e3}
	probes := s.run(rng, 500)
	const v = 500e6
	_, _, full, err := clock.Epsilon(probes, v, r)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range probes {
		if p.T2 > v-60e6 && p.T3 < v+60e6 {
			probes[i] = clock.Probe{Seq: p.Seq, T1: p.T1, Lost: true}
		}
	}
	lo, hi, eps, err := clock.Epsilon(probes, v, r)
	if theta := s.thetaAt(v); err != nil || theta < lo || theta > hi || eps < full+r*50e6 || eps > full+r*70e6 {
		t.Errorf("got [%.0f, %.0f] eps %.0f, %v; theta %.0f, eps without losses %.0f", lo, hi, eps, err, theta, full)
	}
}

// TestEpsilonEmptyIntersection takes two probes, in ms A = (2, 2, 2, 10) and
// B = (0, 3, 3, 2.5). At 2.5 ms, A caps theta at 0.125 ms and B floors it
// at 0.375 ms: theta would rise 0.5 ms in 1 ms of the VM's clock.
func TestEpsilonEmptyIntersection(t *testing.T) {
	probes := []clock.Probe{
		{Seq: 0, T1: 0, T2: 3e6, T3: 3e6, T4: 2.5e6},
		{Seq: 1, T1: 2e6, T2: 2e6, T3: 2e6, T4: 10e6},
	}
	lo, hi, _, err := clock.Epsilon(probes, 2.5e6, r)
	if !errors.Is(err, clock.ErrEmptyIntersection) || lo != 0.375e6 || hi != 0.125e6 {
		t.Errorf("got [%.0f, %.0f], %v; want [375000, 125000] and an empty intersection", lo, hi, err)
	}
}

// TestNearby compares Epsilon on Nearby's probes with Epsilon on all, with
// probes 2 ms and 90 ms apart, some lost, and a VM's clock that went back.
func TestNearby(t *testing.T) {
	rng := rand.New(rand.NewPCG(51, 52))
	record := func(apart float64) []clock.Probe {
		s := sim{theta: 0.3e6, rate: 1, out: 0.2e6, back: 0.3e6, proc: 50e3}
		var probes []clock.Probe
		for i := range 1000 {
			p, _, _ := s.probe(int64(i), float64(i)*apart)
			p.Lost = rng.IntN(20) == 0
			probes = append(probes, p)
		}
		return probes
	}
	back := record(2e6)
	for i := range back[500:] {
		back[500+i].T2 -= 300e6
		back[500+i].T3 -= 300e6
	}
	for name, probes := range map[string][]clock.Probe{"2 ms": record(2e6), "90 ms": record(90e6), "back": back, "one": record(2e6)[:1], "none": nil} {
		near, end := clock.Nearby(probes), int64(100e6)
		if len(probes) > 0 {
			end += probes[len(probes)-1].T4
		}
		readings := []int64{}
		for range 2000 {
			readings = append(readings, rng.Int64N(end+100e6)-100e6)
		}
		// The edges of Epsilon's reach.
		for _, p := range probes[:min(len(probes), 100)] {
			readings = append(readings, p.T2, p.T3, p.T2-50e6, p.T2-50e6-1, p.T3+50e6, p.T3+50e6+1)
		}
		for _, v := range readings {
			lo, hi, eps, err := clock.Epsilon(probes, v, r)
			nlo, nhi, neps, nerr := clock.Epsilon(near(v), v, r)
			if lo != nlo || hi != nhi || eps != neps || fmt.Sprint(err) != fmt.Sprint(nerr) {
				t.Fatalf("%s, at %d: got [%.0f, %.0f] eps %.0f, %v; want [%.0f, %.0f] eps %.0f, %v", name, v, nlo, nhi, neps, nerr, lo, hi, eps, err)
			}
		}
	}
	probes := record(2e6)
	if n := len(clock.Nearby(probes)(probes[500].T2)); n > 60 {
		t.Errorf("%d probes near a reading, want at most 60 of 1000", n)
	}
}

func TestEpsilonOneSide(t *testing.T) {
	probes := []clock.Probe{{Seq: 0, T1: 10e6, T2: 10e6, T3: 11e6, T4: 11e6}, {Seq: 1, T1: 12e6, Lost: true}}
	for _, v := range []int64{9e6, 12e6} {
		if _, _, _, err := clock.Epsilon(probes, v, r); err == nil || errors.Is(err, clock.ErrEmptyIntersection) {
			t.Errorf("at %d: got %v, want an error for a missing side", v, err)
		}
	}
}

// TestEpsilonWindowEdge puts a tight probe exactly 50 ms from the reading,
// on either side, next to wide probes 10 ms away. It is within reach, so
// it narrows the bounds to its own carried 12.5 ms.
func TestEpsilonWindowEdge(t *testing.T) {
	tight := func(seq int64, at int64) clock.Probe { return clock.Probe{Seq: seq, T1: at, T2: at, T3: at, T4: at} }
	wide := func(seq int64, at int64) clock.Probe {
		return clock.Probe{Seq: seq, T1: at - 20e6, T2: at, T3: at, T4: at + 40e6}
	}
	for name, probes := range map[string][]clock.Probe{
		"before": {tight(0, 50e6), wide(1, 90e6), wide(2, 110e6)},
		"after":  {wide(0, 90e6), wide(1, 110e6), tight(2, 150e6)},
	} {
		lo, hi, _, err := clock.Epsilon(probes, 100e6, r)
		if err != nil || lo != -12.5e6 || hi != 12.5e6 {
			t.Errorf("%s: got [%.0f, %.0f], %v; want [-12500000, 12500000]", name, lo, hi, err)
		}
	}
}

// TestPreRunMax makes one probe in the window wide: its reply takes 30 ms
// and the probes within 50 ms of it are lost. A wider probe before the
// window does not count.
func TestPreRunMax(t *testing.T) {
	rng := rand.New(rand.NewPCG(47, 48))
	s := sim{theta: 0.3e6, rate: 1, out: 0.2e6, back: 0.3e6, proc: 50e3}
	probes := s.run(rng, 5200)
	widen := func(k int, back float64) {
		p := s
		p.back = back
		probes[k], _, _ = p.probe(int64(k), float64(k)*2e6)
		for j := k - 25; j <= k+25; j++ {
			if j != k {
				probes[j] = clock.Probe{Seq: int64(j), T1: probes[j].T1, Lost: true}
			}
		}
	}
	widen(2600, 30e6)
	widen(60, 60e6)
	from, to := probes[100].T1, probes[5100].T1
	got, err := clock.PreRun(probes, from, to, r)
	_, _, want, _ := clock.Epsilon(probes, probes[2600].T2, r)
	if err != nil || got != want || want < 10e6 {
		t.Fatalf("got %.0f, %v; want %.0f from the wide probe", got, err, want)
	}
	for _, p := range probes[100:5101] {
		if _, _, eps, _ := clock.Epsilon(probes, p.T2, r); !p.Lost && eps > got {
			t.Errorf("probe %d: eps %.0f over the maximum %.0f", p.Seq, eps, got)
		}
	}

	// The two probes whose bounds do not intersect, in ms.
	bad := []clock.Probe{{Seq: 0, T1: 0, T2: 3e6, T3: 3e6, T4: 2.5e6}, {Seq: 1, T1: 2e6, T2: 2e6, T3: 2e6, T4: 10e6},
		{Seq: 2, T1: 4e6, T2: 4e6, T3: 4e6, T4: 4e6}}
	if _, err := clock.PreRun(bad, 0, 2e6, r); !errors.Is(err, clock.ErrEmptyIntersection) {
		t.Errorf("got %v, want an empty intersection", err)
	}
	if _, err := clock.PreRun(probes, 1, 2, r); err == nil {
		t.Error("no error for a window without probes")
	}
}

// TestCausal takes the latest T1 of the probes the VM got before v and the
// earliest T4 of those it answered after v, including one answered across v.
func TestCausal(t *testing.T) {
	probes := []clock.Probe{
		{Seq: 0, T1: 100, T2: 500, T3: 600, T4: 900},
		{Seq: 1, T1: 300, T2: 900, T3: 1100, T4: 1500},
		{Seq: 2, T1: 400, Lost: true},
		{Seq: 3, T1: 1600, T2: 2000, T3: 2100, T4: 2400},
	}
	for _, tc := range []struct {
		v      int64
		lo, hi int64
		ok     bool
	}{
		{1000, 300, 1500, true},
		{700, 100, 1500, true},
		{2050, 1600, 2400, true},
		{400, 0, 0, false},
		{2200, 0, 0, false},
	} {
		lo, hi, ok := clock.Causal(probes, tc.v)
		if ok != tc.ok || ok && (lo != tc.lo || hi != tc.hi) {
			t.Errorf("at %d: got [%d, %d] %v, want [%d, %d] %v", tc.v, lo, hi, ok, tc.lo, tc.hi, tc.ok)
		}
	}
}

// TestPreRunHostWindow ends the window, on the host's clock, at the T1 of a
// wide probe. The probe counts, although the VM's clock read past the end
// when it got the probe.
func TestPreRunHostWindow(t *testing.T) {
	rng := rand.New(rand.NewPCG(49, 50))
	s := sim{theta: 0.3e6, rate: 1, out: 0.2e6, back: 0.3e6, proc: 50e3}
	probes := s.run(rng, 500)
	w := s
	w.back = 30e6
	probes[290], _, _ = w.probe(290, 290*2e6)
	for j := 265; j <= 315; j++ {
		if j != 290 {
			probes[j] = clock.Probe{Seq: int64(j), T1: probes[j].T1, Lost: true}
		}
	}
	got, err := clock.PreRun(probes, probes[100].T1, probes[290].T1, r)
	_, _, want, _ := clock.Epsilon(probes, probes[290].T2, r)
	if err != nil || got != want || want < 10e6 {
		t.Errorf("got %.0f, %v; want %.0f from the probe sent at the window's end", got, err, want)
	}
}

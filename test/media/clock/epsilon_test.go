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

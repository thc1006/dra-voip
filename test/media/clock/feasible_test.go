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
	"math"
	"math/rand/v2"
	"runtime"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/clock"
)

// fits reports whether probe i's lower bound and probe j's upper bound fit
// the rate bound, distances on the VM's clock.
func fits(probes []clock.Probe, i, j int) bool {
	a, b := probes[i], probes[j]
	return float64(a.T3-a.T4) <= float64(b.T2-b.T1)+r*math.Abs(float64(a.T3-b.T2))
}

// TestFeasibleHostSpanIsNotEnough takes the probes A = (2, 2, 2, 10) and
// B = (0, 3, 3, 2.5), in ms. A pairwise check that measures distance by the
// host's span of both probes passes them; on the VM's clock, B's lower bound
// does not fit A's upper bound.
func TestFeasibleHostSpanIsNotEnough(t *testing.T) {
	probes := []clock.Probe{
		{Seq: 0, T1: 0, T2: 3e6, T3: 3e6, T4: 2.5e6},
		{Seq: 1, T1: 2e6, T2: 2e6, T3: 2e6, T4: 10e6},
	}
	for _, a := range probes {
		for _, b := range probes {
			span := max(a.T4, b.T4) - min(a.T1, b.T1)
			if float64(a.T3-a.T4) > float64(b.T2-b.T1)+r*float64(span) {
				t.Fatalf("the host-span check fails %+v and %+v", a, b)
			}
		}
	}
	if ok, i, j := clock.Feasible(probes, r); ok || i != 0 || j != 1 {
		t.Errorf("got %v, %d, %d; want false for B's lower and A's upper bound", ok, i, j)
	}
}

// TestFeasibleRandom draws 300 sets of probes with the host's and the VM's
// clocks each running at 0.9 to 1.1 times true time. They all fit, and the
// bounds at 12 readings in each hold theta.
func TestFeasibleRandom(t *testing.T) {
	rng := rand.New(rand.NewPCG(51, 52))
	for range 300 {
		s := sim{theta: (rng.Float64() - 0.5) * 100e6, rate: (0.9 + 0.2*rng.Float64()) / (0.9 + 0.2*rng.Float64())}
		var probes []clock.Probe
		h := 0.0
		for i := range 50 {
			p := s
			p.out, p.back, p.proc = rng.Float64()*5e6, rng.Float64()*5e6, rng.Float64()*1e6
			probe, _, _ := p.probe(int64(i), h)
			probes = append(probes, probe)
			h += 1e6 + rng.Float64()*9e6
		}
		if ok, i, j := clock.Feasible(probes, r); !ok {
			t.Fatalf("%+v: probes %d and %d do not fit", s, i, j)
		}
		contains(t, s, probes, rng, 12)
	}
}

// TestFeasibleMatchesBrute compares Feasible with checking every pair, on
// small random sets with theta 0, half of them with one reply that reached
// the host too early.
func TestFeasibleMatchesBrute(t *testing.T) {
	rng := rand.New(rand.NewPCG(53, 54))
	var fit int
	for range 1000 {
		var probes []clock.Probe
		for i := range 30 {
			t1 := int64(i)*4e6 + rng.Int64N(3e6)
			t2 := t1 + rng.Int64N(1e6)
			t3 := t2 + rng.Int64N(1e6)
			probes = append(probes, clock.Probe{Seq: int64(i), T1: t1, T2: t2, T3: t3, T4: t3 + rng.Int64N(1e6), Lost: rng.IntN(10) == 0})
		}
		if rng.IntN(2) == 0 {
			// A reply that reached the host before the VM sent it.
			p := &probes[rng.IntN(len(probes))]
			p.T4 = p.T3 - rng.Int64N(2e6)
		}
		// Feasible must not rely on the record's order.
		rng.Shuffle(len(probes), func(i, j int) { probes[i], probes[j] = probes[j], probes[i] })
		want := true
		for i := range probes {
			for j := range probes {
				if !probes[i].Lost && !probes[j].Lost && !fits(probes, i, j) {
					want = false
				}
			}
		}
		ok, i, j := clock.Feasible(probes, r)
		if ok != want || !ok && (probes[i].Lost || probes[j].Lost || fits(probes, i, j)) {
			t.Fatalf("got %v, %d, %d; brute force %v for %+v", ok, i, j, want, probes)
		}
		if ok {
			fit++
		}
	}
	if fit < 100 || fit > 900 {
		t.Errorf("%d of 1000 sets fit; the test needs both kinds", fit)
	}
}

// TestFeasibleLarge checks 900,000 probes, 30 min at 2 ms, within 2 s of
// the thread's CPU time, or 20 s under the race detector, which slows it
// about eight times; make test always uses it, so CI checks the 20 s.
// Checking every pair would take hours.
func TestFeasibleLarge(t *testing.T) {
	if testing.Short() {
		t.Skip("900,000 probes")
	}
	threadCPU(t) // skips here off Linux, before the probes are built
	rng := rand.New(rand.NewPCG(55, 56))
	s := sim{theta: 0.3e6, rate: 1 + 1e-6, out: 0.2e6, back: 0.3e6, proc: 50e3}
	probes := s.run(rng, 900_000)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	start := threadCPU(t)
	ok, i, j := clock.Feasible(probes, r)
	limit := 2 * time.Second
	if raceEnabled {
		limit *= 10
	}
	if took := threadCPU(t) - start; !ok || took > limit {
		t.Errorf("got %v, %d, %d in %v of CPU time; want true within %v", ok, i, j, took, limit)
	}
}

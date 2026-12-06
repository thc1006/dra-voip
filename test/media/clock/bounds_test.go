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
	"testing"

	"github.com/thc1006/dra-voip/test/media/clock"
)

func TestProbeBoundsAtTwoMoments(t *testing.T) {
	for _, s := range []sim{
		{theta: 40e6, rate: 1, out: 0.2e6, back: 3e6, proc: 50e3},
		{theta: -40e6, rate: 1, out: 0.2e6, back: 3e6, proc: 50e3},
		{theta: 40e6, rate: 1.1, out: 0.2e6, back: 3e6, proc: 10e6},
		{theta: -40e6, rate: 0.9, out: 0.2e6, back: 3e6, proc: 10e6},
		{theta: -40e6, rate: 1.1, out: 0.2e6, back: 3e6, proc: 0},
	} {
		for i := range 1000 {
			p, at2, at3 := s.probe(int64(i), float64(i)*2e6)
			b := clock.ProbeBounds(p)
			if float64(b.Upper) < at2 || b.UpperAt != p.T2 {
				t.Fatalf("%+v: probe %+v: upper %d at %d, theta at T2 is %.0f", s, p, b.Upper, b.UpperAt, at2)
			}
			if float64(b.Lower) > at3 || b.LowerAt != p.T3 {
				t.Fatalf("%+v: probe %+v: lower %d at %d, theta at T3 is %.0f", s, p, b.Lower, b.LowerAt, at3)
			}
		}
	}

	// A VM clock 1.1 times as fast that takes 10 ms of host time to reply
	// gives 0, 0, 11 and 10 ms: the lower bound is above the upper one, so
	// the two are not one interval.
	p, _, _ := sim{rate: 1.1, proc: 10e6}.probe(0, 0)
	if want := (clock.Probe{T3: 11e6, T4: 10e6}); p != want {
		t.Fatalf("simulated probe %+v, want %+v", p, want)
	}
	want := clock.Bounds{Upper: 0, UpperAt: 0, Lower: 1e6, LowerAt: 11e6}
	if got := clock.ProbeBounds(p); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestProbeBoundsLost(t *testing.T) {
	if got := clock.ProbeBounds(clock.Probe{Seq: 4, T1: 9e6, Lost: true}); got != (clock.Bounds{}) {
		t.Errorf("got %+v for a lost probe", got)
	}
}

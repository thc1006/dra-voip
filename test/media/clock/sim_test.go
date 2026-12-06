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

	"github.com/thc1006/dra-voip/test/media/clock"
)

// sim is a host and a VM clock as functions of the host's time h in ns: the
// host's clock reads h and the VM's theta + rate*h.
type sim struct {
	theta, rate float64
	// out and back are the probe's and the reply's transit times, proc the
	// time between the VM's T2 and T3 reads, all in host ns.
	out, back, proc float64
}

// offset is the true theta, the VM's clock minus the host's, at host time h.
func (s sim) offset(h float64) float64 { return s.theta + (s.rate-1)*h }

// probe sends probe seq at host time h. It returns the probe and the true theta
// when the VM reads T2 and T3.
func (s sim) probe(seq int64, h float64) (p clock.Probe, at2, at3 float64) {
	r2 := h + s.out
	r3 := r2 + s.proc
	vm := func(h float64) int64 { return int64(math.Round(h + s.offset(h))) }
	p = clock.Probe{Seq: seq, T1: int64(math.Round(h)), T2: vm(r2), T3: vm(r3),
		T4: int64(math.Round(r3 + s.back))}
	return p, s.offset(r2), s.offset(r3)
}

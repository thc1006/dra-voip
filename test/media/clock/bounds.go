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

package clock

// Bounds holds a probe's two one-sided bounds on theta, the VM's clock minus
// the host's, in ns. Upper holds when the VM reads UpperAt, Lower when it
// reads LowerAt. They are different moments, so Lower can exceed Upper; they
// are not the ends of one interval.
type Bounds struct {
	Upper, UpperAt, Lower, LowerAt int64
}

// ProbeBounds returns the bounds of p, or zero Bounds when p is lost. The
// host's clock read at least T1 when the VM read T2, and at most T4 when the
// VM read T3.
func ProbeBounds(p Probe) Bounds {
	if p.Lost {
		return Bounds{}
	}
	return Bounds{Upper: p.T2 - p.T1, UpperAt: p.T2, Lower: p.T3 - p.T4, LowerAt: p.T3}
}

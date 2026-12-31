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

package sip

import (
	"testing"
	"time"
)

// When the capture lacks the bystander's 200, a call beside it came after
// only if it did by more than ua-a's clock may be off.
func TestBegunSlack(t *testing.T) {
	r, c := m08Run(t)
	r.Run = without(r.Run, "SIP/2.0 200 ")
	t0, _, _ := established(r.A.SIP)
	e := r.Calls[0] // 10 s after t0
	for slack, want := range map[time.Duration]string{0: "", 11 * time.Second: "its INVITE came before the bystander's call stood"} {
		c.Slack = slack
		if got := r.begun(e, c, t0); got != want {
			t.Errorf("a slack of %v: begun() = %q, want %q", slack, got, want)
		}
	}
}

// The first of the second call's offers counts, at whichever relay it is.
func TestM06EarliestOffer(t *testing.T) {
	t.Parallel()
	r, c := m06Run(t)
	t0, _, _ := established(r.A.SIP)
	for i := range 2 {
		x := r
		x.Bridge = nil
		for _, u := range r.Bridge {
			if !u.At.Equal(t0.Add(302 * time.Second)) {
				x.Bridge = append(x.Bridge, u)
			}
		}
		x.add(secondOffer(x, t0.Add(300*time.Second), i))
		x.add(secondOffer(x, t0.Add(302*time.Second), 1-i))
		if voids := x.replaced(c); len(voids) != 1 {
			t.Errorf("relay %d's offer 300 s on, the other's 302 s: got %q, want one void", i+1, voids)
		}
	}
}

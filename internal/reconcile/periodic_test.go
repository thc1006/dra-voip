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

package reconcile

import (
	"context"
	"errors"
	"testing"
	"time"

	clocktesting "k8s.io/utils/clock/testing"
)

func TestPeriodicRunsEvery5s(t *testing.T) {
	r, l, a := withAPI()
	clk := r.Clock.(*clocktesting.FakeClock)
	rounds := make(chan int, 1)
	n := 0
	round := func(context.Context) error {
		n++
		if n == 2 {
			clk.Step(3 * time.Second) // a slow round
		}
		rounds <- n
		if n == 1 {
			return errors.New("cooling not moved on")
		}
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Periodic(ctx, round) }()
	for deadline := time.Now().Add(10 * time.Second); !clk.HasWaiters(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no ticker")
		}
	}
	// step moves the clock by d and returns the round that ran, or 0
	// after wait.
	step := func(d, wait time.Duration) int {
		clk.Step(d)
		select {
		case got := <-rounds:
			return got
		case <-time.After(wait):
			return 0
		}
	}
	if got := step(5*time.Second-time.Nanosecond, 50*time.Millisecond); got != 0 {
		t.Fatalf("round %d before 5 seconds", got)
	}
	if got := step(time.Nanosecond, 10*time.Second); got != 1 {
		t.Fatalf("round %d, want 1", got)
	}
	// A failed round does not stop the next, which also syncs.
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
	if got := step(5*time.Second, 10*time.Second); got != 2 {
		t.Fatalf("round %d, want 2", got)
	}
	// The slow round does not push the next one back.
	if got := step(2*time.Second, 10*time.Second); got != 3 {
		t.Fatalf("round %d 15 seconds in, want 3", got)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || l.record().acked != 6 || a.latest().Status.Generation != 6 {
			t.Errorf("%v, ackedGen %d", err, l.record().acked)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Periodic did not stop")
	}
}

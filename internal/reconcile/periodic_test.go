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
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"k8s.io/utils/clock"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func noWait() (time.Duration, bool) { return 0, false }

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
	go func() { done <- r.Periodic(ctx, Period, round, noWait, nil) }()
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

// periodic runs r.Periodic with rounds that succeed until the test ends.
// It returns a function that moves the clock by d, waits for the round,
// and reports whether a heartbeat followed it.
func periodic(t *testing.T, r *Reconciler, a *fakeAPI) func(d time.Duration) bool {
	clk := r.Clock.(*clocktesting.FakeClock)
	rounds, beats := make(chan bool), make(chan bool, 1)
	a.onUpdate = func(context.Context, *v1alpha1.EndpointOwnership) error {
		beats <- true
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- r.Periodic(ctx, Period, func(context.Context) error { rounds <- true; return nil }, noWait, nil)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Periodic ended with %v, want context.Canceled", err)
		}
	})
	for deadline := time.Now().Add(10 * time.Second); !clk.HasWaiters(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no ticker")
		}
	}
	return func(d time.Duration) bool {
		t.Helper()
		clk.Step(d)
		select {
		case <-rounds:
		case <-time.After(10 * time.Second):
			t.Fatalf("no round %v on", d)
		}
		select {
		case <-beats:
			return true
		case <-time.After(200 * time.Millisecond):
			return false
		}
	}
}

func TestHeartbeatEvery10s(t *testing.T) {
	r, _, a := withAPI()
	step := periodic(t, r, a)
	for i, want := range []bool{true, false, true, false, true} {
		if got := step(Period); got != want {
			t.Errorf("round %d: heartbeat %v, want %v", i+1, got, want)
		}
	}
}

// TestHeartbeatTickJitter delivers the first tick 1 µs late, so the tick
// 10 s later is 1 µs short of 10 s after the heartbeat.
func TestHeartbeatTickJitter(t *testing.T) {
	r, _, a := withAPI()
	step := periodic(t, r, a)
	for i, c := range []struct {
		d    time.Duration
		want bool
	}{{Period + time.Microsecond, true}, {Period - time.Microsecond, false}, {Period, true}, {Period, false}, {Period, true}} {
		if got := step(c.d); got != c.want {
			t.Errorf("round %d: heartbeat %v, want %v", i+1, got, c.want)
		}
	}
}

func TestPeriodicSkipsWhenAPIDown(t *testing.T) {
	r, l, a := withAPI()
	step := periodic(t, r, a)
	a.mu.Lock()
	a.down = true
	a.mu.Unlock()
	if step(Period) {
		t.Error("heartbeat with the API down")
	}
	if rec := l.record(); rec.local != 5 || rec.acked != 5 || len(rec.intents) > 0 || len(rec.syncs) > 0 {
		t.Errorf("record %+v after a round with the API down, want it as it was", rec)
	}
	a.mu.Lock()
	a.down = false
	a.mu.Unlock()
	// The next round tries again, before heartbeatPeriod.
	if !step(Period) {
		t.Error("no heartbeat once the API is back")
	}
}

// A round runs when a wait ends, between ticks that stay 5 s apart, and only
// a tick's round writes a heartbeat.
func TestPeriodicWaits(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		name          string
		left          []time.Duration // what wait returns, in turn, then no wait
		took          []time.Duration // by each round, in turn, then none
		fails         int             // so many rounds first
		rounds, beats []time.Duration
	}{
		{"none", nil, nil, 0, []time.Duration{5000 * ms, 10000 * ms, 15000 * ms}, []time.Duration{5000 * ms, 15000 * ms}},
		{"before the tick", []time.Duration{4800 * ms}, nil, 0,
			[]time.Duration{4800 * ms, 5000 * ms, 10000 * ms, 15000 * ms}, []time.Duration{5000 * ms, 15000 * ms}},
		{"after the tick", []time.Duration{5300 * ms, 300 * ms, 1300 * ms}, nil, 0,
			[]time.Duration{5000 * ms, 6000 * ms, 7300 * ms, 10000 * ms, 15000 * ms}, []time.Duration{5000 * ms, 15000 * ms}},
		{"due, and each round fails", slices.Repeat([]time.Duration{-time.Second}, 100), nil, 100,
			[]time.Duration{1000 * ms, 2000 * ms, 3000 * ms, 4000 * ms}, nil},
		{"after a tick whose round fails", []time.Duration{5300 * ms, 300 * ms}, nil, 1,
			[]time.Duration{5000 * ms, 6000 * ms, 10000 * ms, 15000 * ms}, []time.Duration{10000 * ms}},
		{"a slow round", []time.Duration{0, 0, 0}, []time.Duration{1500 * ms, 200 * ms}, 0,
			[]time.Duration{1000 * ms, 4000 * ms, 5000 * ms, 10000 * ms, 15000 * ms}, []time.Duration{5000 * ms, 15000 * ms}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, _, a := withAPI()
				r.Clock = clock.RealClock{}
				start := time.Now()
				var rounds, beats []time.Duration
				a.onUpdate = func(context.Context, *v1alpha1.EndpointOwnership) error {
					beats = append(beats, time.Since(start))
					return nil
				}
				limit := 16 * time.Second
				if c.fails == 100 {
					limit = 4500 * ms
				}
				ctx, cancel := context.WithTimeout(t.Context(), limit)
				defer cancel()
				waits := 0
				err := r.Periodic(ctx, Period, func(context.Context) error {
					rounds = append(rounds, time.Since(start))
					if n := len(rounds); n <= len(c.took) {
						time.Sleep(c.took[n-1])
					}
					if len(rounds) <= c.fails {
						return errors.New("still due")
					}
					return nil
				}, func() (time.Duration, bool) {
					if waits++; waits > len(c.left) {
						return 0, false
					}
					return c.left[waits-1], true
				}, nil)
				if !errors.Is(err, context.DeadlineExceeded) || !slices.Equal(rounds, c.rounds) || !slices.Equal(beats, c.beats) {
					t.Errorf("%v, rounds at %v, heartbeats at %v; want %v and %v", err, rounds, beats, c.rounds, c.beats)
				}
			})
		})
	}
}

// A wake asks for the wait again and runs no round of its own. It brings a
// round on, and the wakes after it do not put that round off.
func TestPeriodicWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _, _ := withAPI()
		r.Clock = clock.RealClock{}
		ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
		defer cancel()
		start := time.Now()
		wake := make(chan struct{})
		var waiting atomic.Bool
		go func() {
			time.Sleep(1500 * time.Millisecond)
			waiting.Store(true)
			for range 10 {
				wake <- struct{}{}
				time.Sleep(400 * time.Millisecond)
			}
		}()
		var rounds []time.Duration
		_ = r.Periodic(ctx, Period, func(context.Context) error {
			rounds = append(rounds, time.Since(start))
			waiting.Store(false)
			return nil
		}, func() (time.Duration, bool) {
			if waiting.Load() {
				return 0, true
			}
			return 4800 * time.Millisecond, true
		}, wake)
		if want := []time.Duration{2500 * time.Millisecond, 5 * time.Second}; !slices.Equal(rounds, want) {
			t.Errorf("rounds at %v, want %v", rounds, want)
		}
	})
}

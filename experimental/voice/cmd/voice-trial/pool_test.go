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

package main

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestPool(t *testing.T) {
	p := newPool(config{Capacity: 3, Pressure: 2, Gate: "reject", Queue: 1})
	if err := p.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := p.acquire(t.Context()); !errors.Is(err, errFull) {
		t.Errorf("acquire() of a full pool = %v, want %v", err, errFull)
	}
	p.queue = 1
	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	if err := p.acquire(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("acquire() that waits = %v, want %v", err, context.DeadlineExceeded)
	}
	p.release()
	if err := p.acquire(t.Context()); err != nil || p.peak.Load() != 1 {
		t.Errorf("acquire() after release = %v with peak %d, want peak 1", err, p.peak.Load())
	}
}

func TestPoolQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPool(config{Capacity: 1, Gate: "wait", Queue: 2})
		if err := p.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
		got := make(chan error, 3)
		for range 2 {
			go func() { got <- p.acquire(t.Context()) }()
		}
		synctest.Wait()
		if err := p.acquire(t.Context()); !errors.Is(err, errFull) {
			t.Errorf("acquire() behind a full queue = %v, want %v", err, errFull)
		}
		p.release()
		synctest.Wait()
		go func() { got <- p.acquire(t.Context()) }() // takes the place that got free
		synctest.Wait()
		for range 2 {
			p.release()
			synctest.Wait()
		}
		for range 3 {
			if err := <-got; err != nil {
				t.Errorf("acquire() of a waiting call = %v", err)
			}
		}
	})
}

func TestPoolMaxWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPool(config{Capacity: 1, Gate: "wait", Queue: 9, MaxWait: 5 * time.Millisecond})
		if err := p.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute) // a slot that is long taken is no wait
		got := make(chan error, 3)
		for _, d := range []time.Duration{4 * time.Millisecond, time.Millisecond} {
			go func() { got <- p.acquire(t.Context()) }()
			time.Sleep(d)
		}
		if err := p.acquire(t.Context()); !errors.Is(err, errFull) {
			t.Errorf("acquire() behind a call that waits for 5ms = %v, want %v", err, errFull)
		}
		p.release()
		time.Sleep(3 * time.Millisecond)
		go func() { got <- p.acquire(t.Context()) }() // the oldest waits for 4ms
		synctest.Wait()
		for range 2 {
			p.release()
			synctest.Wait()
		}
		for range 3 {
			if err := <-got; err != nil {
				t.Errorf("acquire() of a waiting call = %v", err)
			}
		}
	})
}

// TestPoolReserve has a reserve of 20ms, so a budget of 30ms leaves 10 to wait.
func TestPoolReserve(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPool(config{Capacity: 1, Gate: "wait", Queue: 1, Reserve: 20 * time.Millisecond})
		if err := p.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			free, wait time.Duration // when the slot gets free, and how long the call waits
			err        error
		}{
			{9 * time.Millisecond, 9 * time.Millisecond, nil},
			{11 * time.Millisecond, 10 * time.Millisecond, errShort},
		} {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
			time.AfterFunc(tc.free, p.release)
			start := time.Now()
			if err := p.acquire(ctx); !errors.Is(err, tc.err) || time.Since(start) != tc.wait {
				t.Errorf("slot free after %s: acquire() = %v after %s, want %v after %s", tc.free, err, time.Since(start), tc.err, tc.wait)
			}
			time.Sleep(2 * time.Millisecond)
			cancel()
		}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		if err := p.acquire(ctx); !errors.Is(err, errShort) || len(p.slots) != 0 {
			t.Errorf("acquire() with only the reserve left = %v with %d slots taken, want %v and none", err, len(p.slots), errShort)
		}
		time.Sleep(20 * time.Millisecond)
		if err := p.acquire(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("acquire() after the deadline = %v, want %v", err, context.DeadlineExceeded)
		}
	})
}

// lateTimer is a context whose deadline passes after the first look at it,
// while its timer has not run.
type lateTimer struct {
	context.Context
	looks int
}

func (c *lateTimer) Deadline() (time.Time, bool) {
	c.looks++
	if c.looks == 1 {
		return time.Now().Add(time.Hour), true
	}
	return time.Now().Add(-time.Hour), true
}

func TestPoolLateTimer(t *testing.T) {
	p := newPool(config{Capacity: 1, Gate: "wait", Queue: 1})
	if err := p.acquire(&lateTimer{Context: t.Context()}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("acquire() = %v, want %v", err, context.DeadlineExceeded)
	}
	if len(p.slots) != 0 || p.peak.Load() != 0 {
		t.Errorf("%d slots taken and peak %d, want none", len(p.slots), p.peak.Load())
	}
}

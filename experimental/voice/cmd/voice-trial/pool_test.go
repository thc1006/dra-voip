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
	"time"
)

func TestPool(t *testing.T) {
	p := newPool(config{Capacity: 3, Pressure: 2, Gate: "reject"})
	if err := p.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := p.acquire(t.Context()); !errors.Is(err, errFull) {
		t.Errorf("acquire() of a full pool = %v, want %v", err, errFull)
	}
	p.wait = true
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
	p := newPool(config{Capacity: 1, Gate: "wait"})
	if err := p.acquire(&lateTimer{Context: t.Context()}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("acquire() = %v, want %v", err, context.DeadlineExceeded)
	}
	if len(p.slots) != 0 || p.peak.Load() != 0 {
		t.Errorf("%d slots taken and peak %d, want none", len(p.slots), p.peak.Load())
	}
}

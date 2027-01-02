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
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

var (
	errFull  = errors.New("no free slot")
	errShort = errors.New("only the reserve is left")
)

// pool limits the worker calls that run at once.
type pool struct {
	slots      chan struct{}
	used, peak atomic.Int32

	queue   int // the most calls that wait
	maxWait time.Duration
	reserve time.Duration // that a call must have left when it gets its slot
	mu      sync.Mutex
	waiting []*time.Time // since when, oldest first
}

func newPool(c config) *pool {
	p := &pool{slots: make(chan struct{}, c.Capacity-c.Pressure), reserve: c.Reserve}
	if c.Gate == "wait" {
		p.queue, p.maxWait = c.Queue, c.MaxWait
	}
	return p
}

// ended is ctx.Err, or the passed deadline that its timer has not seen yet.
func ended(ctx context.Context) error {
	if end, ok := ctx.Deadline(); ok && !time.Now().Before(end) {
		return context.DeadlineExceeded
	}
	return ctx.Err()
}

// acquire takes a slot, or waits in the queue for one. It fails with errShort
// once only the reserve is left of ctx, or if the queue takes no more.
func (p *pool) acquire(ctx context.Context) error {
	end, ok := ctx.Deadline()
	if !ok || p.reserve == 0 {
		return p.take(ctx)
	}
	if err := ended(ctx); err != nil {
		return err
	}
	ctx, cancel := context.WithDeadline(ctx, end.Add(-p.reserve))
	defer cancel()
	err := p.take(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		return errShort
	}
	return err
}

func (p *pool) take(ctx context.Context) error {
	if err := ended(ctx); err != nil {
		return err
	}
	select {
	case p.slots <- struct{}{}:
	default:
		if err := p.wait(ctx); err != nil {
			return err
		}
	}
	// select may take the slot although ctx ended too.
	if err := ended(ctx); err != nil {
		<-p.slots
		return err
	}
	used := p.used.Add(1)
	for old := p.peak.Load(); used > old && !p.peak.CompareAndSwap(old, used); {
		old = p.peak.Load()
	}
	return nil
}

// enqueue notes since when a call waits. It returns nil if the queue is full
// or its oldest call waits too long.
func (p *pool) enqueue() *time.Time {
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.waiting) >= p.queue || (p.maxWait > 0 && len(p.waiting) > 0 && now.Sub(*p.waiting[0]) >= p.maxWait) {
		return nil
	}
	p.waiting = append(p.waiting, &now)
	return &now
}

func (p *pool) dequeue(since *time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := slices.Index(p.waiting, since)
	p.waiting = slices.Delete(p.waiting, i, i+1)
}

func (p *pool) wait(ctx context.Context) error {
	since := p.enqueue()
	if since == nil {
		return errFull
	}
	defer p.dequeue(since)
	select {
	case p.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *pool) release() {
	p.used.Add(-1)
	<-p.slots
}

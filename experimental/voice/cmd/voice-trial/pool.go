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
	"sync/atomic"
	"time"
)

var errFull = errors.New("no free slot")

// pool limits the worker calls that run at once.
type pool struct {
	slots      chan struct{}
	queue      chan struct{} // the calls that wait for a slot
	used, peak atomic.Int32
}

func newPool(c config) *pool {
	p := &pool{slots: make(chan struct{}, c.Capacity-c.Pressure)}
	if c.Gate == "wait" {
		p.queue = make(chan struct{}, c.Queue)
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

// acquire takes a slot. Without one it waits in the queue until ctx ends, or
// fails if the queue is full too.
func (p *pool) acquire(ctx context.Context) error {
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

func (p *pool) wait(ctx context.Context) error {
	select {
	case p.queue <- struct{}{}:
	default:
		return errFull
	}
	defer func() { <-p.queue }()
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

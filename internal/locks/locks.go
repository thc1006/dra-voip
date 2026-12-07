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

// Package locks orders the locks of dra-voip-node.
package locks

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// Rank is a lock's place in the one order a path may take them: forward
// only, possibly skipping some, never back (decision 21).
type Rank int

const (
	GRPC     Rank = iota + 1 // the helper's gRPC mutex
	External                 // the external lock of an ownership record
	PerUID                   // a claim UID's files
	Local                    // one state.db transaction
)

var rankNames = [...]string{"", "GRPC", "External", "PerUID", "Local"}

func (r Rank) String() string { return rankNames[r] }

// PerUIDWait bounds a wait for a per-UID lock, T_un of decision 8.
const PerUIDWait = 1500 * time.Millisecond

var ErrLockTimeout = errors.New("locks: wait timed out")

// Lock is a mutex with a bounded wait.
type Lock struct{ ch chan struct{} }

func NewLock() *Lock { return &Lock{ch: make(chan struct{}, 1)} }

type heldKey struct{}

// Acquire takes l, of rank r, waiting at most wait, or without bound if
// wait is 0, and not past ctx. It returns ctx marked as holding r, for
// the calls made under the lock, and the function that releases it. In a
// test, taking a lock out of order panics.
func Acquire(ctx context.Context, r Rank, l *Lock, wait time.Duration) (context.Context, func(), error) {
	held, _ := ctx.Value(heldKey{}).(Rank)
	if testing.Testing() && held >= r {
		panic(fmt.Sprintf("locks: taking %v while holding %v", r, held))
	}
	if err := ctx.Err(); err != nil {
		return ctx, nil, err
	}
	var timeout <-chan time.Time
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		timeout = t.C
	}
	select {
	case l.ch <- struct{}{}:
		return context.WithValue(ctx, heldKey{}, r), func() { <-l.ch }, nil
	case <-timeout:
		return ctx, nil, ErrLockTimeout
	case <-ctx.Done():
		return ctx, nil, ctx.Err()
	}
}

// NoAPI is called before an API request. In a test it panics when ctx
// holds a per-UID or local lock: their holders must not wait on the API.
func NoAPI(ctx context.Context) {
	if held, _ := ctx.Value(heldKey{}).(Rank); testing.Testing() && held >= PerUID {
		panic(fmt.Sprintf("locks: API call while holding %v", held))
	}
}

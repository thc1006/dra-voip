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

package locks

import (
	"context"
	"errors"
	"testing"
	"time"
)

// panics reports whether f panics.
func panics(f func()) (p bool) {
	defer func() { p = recover() != nil }()
	f()
	return false
}

func TestAcquireOrder(t *testing.T) {
	uid := NewLock()
	ctx1, releaseExt, err := Acquire(context.Background(), External, NewLock(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseExt()
	// Forward, skipping PerUID.
	ctx2, releaseLocal, err := Acquire(ctx1, Local, NewLock(), 0)
	if err != nil {
		t.Fatal(err)
	}
	releaseLocal()
	if !panics(func() { _, _, _ = Acquire(ctx2, PerUID, NewLock(), 0) }) {
		t.Error("PerUID taken while holding Local")
	}
	ctx3, releaseUID, err := Acquire(ctx1, PerUID, uid, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseUID()
	if !panics(func() { _, _, _ = Acquire(ctx3, External, NewLock(), 0) }) {
		t.Error("External taken while holding PerUID")
	}
	if !panics(func() { _, _, _ = Acquire(ctx3, PerUID, NewLock(), 0) }) {
		t.Error("a second PerUID lock taken")
	}
}

func TestAcquireWait(t *testing.T) {
	l := NewLock()
	_, release, err := Acquire(context.Background(), PerUID, l, 0)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, _, err := Acquire(context.Background(), PerUID, l, 50*time.Millisecond); !errors.Is(err, ErrLockTimeout) || time.Since(start) < 50*time.Millisecond {
		t.Errorf("held lock: %v after %v, want ErrLockTimeout after 50ms", err, time.Since(start))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := Acquire(ctx, PerUID, l, 0); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled wait: %v", err)
	}
	waiting, cancelWait := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancelWait)
	if _, _, err := Acquire(waiting, PerUID, l, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled while waiting: %v", err)
	}
	// Not even a free lock, whichever way a select would go.
	for range 10 {
		if _, _, err := Acquire(ctx, PerUID, NewLock(), 0); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled ctx took a free lock: %v", err)
		}
	}
	time.AfterFunc(20*time.Millisecond, release)
	_, release, err = Acquire(context.Background(), PerUID, l, time.Minute)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	release()
}

func TestNoAPI(t *testing.T) {
	ctx := context.Background()
	if panics(func() { NoAPI(ctx) }) {
		t.Error("NoAPI panics without a lock")
	}
	for _, r := range []Rank{External, PerUID, Local} {
		held, release, err := Acquire(ctx, r, NewLock(), 0)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := panics(func() { NoAPI(held) }), r != External; got != want {
			t.Errorf("NoAPI under %v panics: %v, want %v", r, got, want)
		}
		release()
	}
}

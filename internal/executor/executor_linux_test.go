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

package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func TestOpenExclusive(t *testing.T) {
	dir := t.TempDir()
	e, err := Open(dir, nil, nil, Kube{})
	if err != nil {
		t.Fatal(err)
	}
	if second, err := Open(dir, nil, nil, Kube{}); err == nil {
		_ = second.Close()
		t.Fatal("a second executor took the flock")
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "lock")); err != nil {
		t.Errorf("lock file after Close: %v", err)
	}
	again, err := Open(dir, nil, nil, Kube{})
	if err != nil {
		t.Fatalf("Open after Close: %v", err)
	}
	_ = again.Close()
}

// TestOneAtATime checks that Fence, Apply, Reopen, Recover and Reenable hold the
// executor's lock whenever they call Kamailio, so that an apply that read
// an older term cannot write Kamailio after another goroutine's fence, and
// that the record is written only under it.
func TestOneAtATime(t *testing.T) {
	e, ctl, api := applier(t)
	var calls, free int
	watch := func() {
		ctl.hook = func() {
			calls++
			if e.mu.TryLock() {
				free++
				e.mu.Unlock()
			}
		}
	}
	// A call that waits for a lock it already holds, or one never released,
	// fails the test instead of hanging it.
	call := func(f func(context.Context) error) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = f(t.Context())
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("a call of the executor did not return within 10 s")
		}
	}
	apply := func(ctx context.Context) error { return e.Apply(ctx, 7) }
	reenable := func(ctx context.Context) error { return e.Reenable(ctx, sets(t, api)) }
	watch()
	api.term.Spec.Term, api.set.Spec.Term, api.set.Spec.Candidate = 4, 4, true
	call(e.Fence)
	call(apply)
	ctl.idle = map[string]bool{"udp:10.0.0.1:2223": true}
	call(reenable)
	restart(ctl)
	watch()
	call(e.Fence)
	call(e.Reopen)
	lose(t, e)
	call(apply)
	api.term.Spec.Recovery = v1alpha1.Recovery{UID: string(api.term.UID), Term: 4, Nonce: "n-1"}
	call(e.Recover)
	api.term.Spec.Term = 5
	call(e.Recover)
	if calls == 0 || free != 0 {
		t.Errorf("%d of %d calls to Kamailio ran without the executor's lock", free, calls)
	}
	defer func() {
		if recover() == nil {
			t.Error("the record was written without the executor's lock")
		}
	}()
	_ = e.save(Record{})
}

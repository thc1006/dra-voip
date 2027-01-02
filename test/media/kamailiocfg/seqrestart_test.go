//go:build g0a && linux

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

package kamailiocfg_test

import (
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// seqSet is the set of a sequence, which the comments call set 7.
var seqSet int32 = 7

// openWith reports whether Kamailio admits calls and set 7's key in cand
// is key. Either may be missing, as after a restart.
func (k *g2) openWith(key string) bool {
	got, kerr := k.call("htable.get", "cand", fmt.Sprintf("s:%d", seqSet))
	ready, rerr := k.call("pv.shvGet", "auth_ready")
	kv, rv := rpcStructs(got), rpcStructs(ready)
	return kerr == nil && rerr == nil && len(kv) == 1 && kv[0]["value"] == key && len(rv) == 1 && rv[0]["value"] == "1"
}

// executorLoop runs the executor's steps on set 7 with waits of up to limit
// between them, drawn from rng, until the function it returns is called.
func executorLoop(t *testing.T, e *executor.Executor, rng *rand.Rand, limit time.Duration) func() {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			// Errors are expected while Kamailio is down or closed.
			_ = e.Recover(t.Context())
			_ = e.Fence(t.Context())
			_ = e.Reopen(t.Context())
			_ = e.Apply(t.Context(), 7)
			select {
			case <-done:
				return
			case <-time.After(pause(rng, limit)):
			}
		}
	})
	return func() { close(done); wg.Wait() }
}

// TestSequenceKamailioRestart is sequence 5 of #2948: Kamailio restarts at
// a random time while the leader raises the term and the executor fences,
// reopens and applies set 7. The new leader writes its state once it sees
// its term's fenceAck from the new incarnation, and Kamailio ends open
// with that state. Once the executor read the new term it does not make
// the old state a candidate; it may withdraw it.
func TestSequenceKamailioRestart(t *testing.T) {
	runs, seed := seqRuns(t, 3)
	b := newNGBackend(t, false)
	k, c, db := seqKamailio(t, b.sock(7))
	a, l := seqAPI(b)
	kube := l.kube()
	dir := t.TempDir()
	if err := seqExecutor(t, dir, c, db, kube, l).Close(); err != nil {
		t.Fatal(err)
	}
	// A Socket dials again after Kamailio restarted.
	ctl := &tracedCtl{Ctl: &binrpc.Socket{Path: filepath.Join(k.ctl, "kamailio_ctl")}, l: l}
	e, err := executor.Open(dir, ctl, db, kube)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	seen := 0
	k.logErrors(&seen, false)

	for run := range runs {
		rng := rand.New(rand.NewPCG(seed, uint64(run)))
		erng := rand.New(rand.NewPCG(seed, uint64(runs+run)))
		faults := delays(t, rng)
		old := a.set.Spec
		newest := old
		newest.Term++
		newest.Revision++
		newest.Candidate = run%2 == 0
		ctl.wrote = nil
		stop := executorLoop(t, e, erng, 50*time.Millisecond)
		time.Sleep(pause(rng, 50*time.Millisecond)) //nolint:forbidigo // the run's random timing
		l.change(func(a *api) { a.term.Spec.Term = newest.Term })
		time.Sleep(pause(rng, 50*time.Millisecond)) //nolint:forbidigo // the run's random timing
		before, err := e.Load()
		if err != nil {
			t.Fatal(err)
		}
		// The new container's log starts again.
		if errs := k.logErrors(&seen, false); len(errs) > 0 {
			t.Errorf("seed %d run %d: kamailio logged %q before its restart", seed, run, errs)
		}
		k.restart()
		// The leader waits for the fenceAck of its term from a new incarnation.
		acked := eventuallyWithin(30*time.Second, func() bool {
			var f v1alpha1.FenceAck
			l.change(func(a *api) { f = a.term.Status.FenceAck })
			return f.Term == newest.Term && f.Incarnation != before.Incarnation
		})
		l.change(func(a *api) { a.set.Spec = newest })
		opened := eventuallyWithin(30*time.Second, func() bool { return k.openWith(candKey(newest)) })
		stop()
		for _, w := range ctl.wrote {
			if old.Candidate && w.term == newest.Term && w.value == candKey(old) {
				t.Errorf("seed %d run %d: the executor wrote %q of term %d after it read term %d", seed, run, w.value, old.Term, newest.Term)
			}
		}
		r, err := e.Load()
		// Not fatal: a Kamailio that did not reopen holds no token.
		tok, _ := k.call("htable.get", "tok", "s:token")
		token := rpcStructs(tok)
		if !acked || !opened || err != nil || r.Term != newest.Term || len(token) != 1 || r.Incarnation != token[0]["value"] ||
			r.Incarnation == before.Incarnation || r.Sets[7].Revision != newest.Revision {
			t.Errorf("seed %d run %d: fenceAck seen %t, Kamailio opened with revision %d %t; record %+v, %v; token %v, %q before",
				seed, run, acked, newest.Revision, opened, r, err, token, before.Incarnation)
		}
		wantDelays(t, faults, fault.ExecutorFenceBeforeAck, fault.ExecutorApplyBeforeWrite, fault.ExecutorApplyBeforeAck)
		// Kamailio's start logs that no set is the default.
		b, _ := k.rt.Followed(k.name)
		start, _, _ := strings.Cut(string(b), "G2-READY")
		seen = strings.Count(start, "\n")
		if errs := k.logErrors(&seen, run == runs-1); len(errs) > 0 {
			t.Errorf("seed %d run %d: kamailio logged %q", seed, run, errs)
		}
		if t.Failed() {
			break
		}
	}
}

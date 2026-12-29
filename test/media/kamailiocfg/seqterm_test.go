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
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// handover raises the ControlTerm's term while the executor fences and
// applies set 7 in a loop. After the raise the old leader writes old, if
// it has a revision. With applyFirst the loop starts after both, with an
// Apply before its first Fence. The new leader writes newest once its term
// has a fenceAck and the executor read old after that. It returns the
// executor's writes to set 7's key.
func handover(t *testing.T, e *executor.Executor, l *lockedAPI, ctl *tracedCtl, rng, erng *rand.Rand, old, newest v1alpha1.SetAuthoritySpec, applyFirst bool) []write {
	t.Helper()
	ctl.mu.Lock()
	ctl.wrote = nil
	ctl.mu.Unlock()
	raise := func() {
		time.Sleep(pause(rng, 10*time.Millisecond)) //nolint:forbidigo // the run's random timing
		l.change(func(a *api) { a.term.Spec.Term = newest.Term })
		if old.Revision > 0 {
			time.Sleep(pause(rng, 10*time.Millisecond)) //nolint:forbidigo // the run's random timing
			l.change(func(a *api) { a.set.Spec = old })
		}
	}
	if applyFirst {
		raise()
		_ = e.Apply(t.Context(), 7)
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			_ = e.Fence(t.Context())
			_ = e.Apply(t.Context(), 7)
			select {
			case <-done:
				return
			case <-time.After(pause(erng, 3*time.Millisecond)):
			}
		}
	})
	if !applyFirst {
		raise()
	}
	acked := eventually(func() bool {
		var term int64
		l.change(func(a *api) { term = a.term.Status.FenceAck.Term })
		return term == newest.Term
	})
	read := old.Revision == 0 || l.readsAgain(old)
	l.change(func(a *api) { a.set.Spec = newest })
	time.Sleep(pause(rng, 10*time.Millisecond)) //nolint:forbidigo // the run's random timing
	close(done)
	wg.Wait()
	if !acked {
		t.Errorf("no fenceAck of term %d within 10 s", newest.Term)
	}
	if !read {
		t.Errorf("the executor did not read revision %d of term %d within 10 s of the fenceAck of term %d", old.Revision, old.Term, newest.Term)
	}
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Errorf("Apply of term %d: %v", newest.Term, err)
	}
	return ctl.wrote
}

// seqTerm runs a handover per run: sequence 2 of #2948 when stale is set,
// sequence 3 when lose is. Kamailio ends with the new leader's state, and
// gets no state of the old term once the executor read the new one.
func seqTerm(t *testing.T, stale, lose bool) {
	runs, seed := seqRuns(t, 3)
	b := newNGBackend(t, false)
	k, c, db := seqKamailio(t, b.sock(7))
	a, l := seqAPI(b)
	ctl := &tracedCtl{Ctl: c, l: l}
	e := seqExecutor(t, t.TempDir(), ctl, db, l.kube(), l)
	seen := 0
	k.logErrors(&seen, false)

	for run := range runs {
		rng := rand.New(rand.NewPCG(seed, uint64(run)))
		erng := rand.New(rand.NewPCG(seed, uint64(runs+run)))
		dir := delays(t, rng)
		var old, newest v1alpha1.SetAuthoritySpec
		l.change(func(a *api) {
			newest = a.set.Spec
			if stale {
				old = newest
				old.Revision++
				old.Candidate = run%2 == 0
			}
			newest.Term++
			newest.Revision += 2
			newest.Candidate = run%2 == 1
			if lose {
				l.lost, l.lostApplied = 1+rng.IntN(3), run%2 == 0
			}
		})
		// Every other run of sequence 2 applies the old state before the fence.
		for _, w := range handover(t, e, l, ctl, rng, erng, old, newest, stale && run%2 == 0) {
			if w.term == newest.Term && w.value == candKey(old) {
				t.Errorf("seed %d run %d: the executor wrote %q of term %d after it read term %d", seed, run, w.value, old.Term, newest.Term)
			}
		}
		r, err := e.Load()
		if got := r.Sets[7]; err != nil || r.Term != newest.Term || got.Term != newest.Term || got.Revision != newest.Revision || got.Pending ||
			k.value("cand", 7) != candKey(newest) || a.term.Status.FenceAck.Term != newest.Term {
			t.Errorf("seed %d run %d: record %+v, %v; cand 7 %q; fenceAck %+v; want term %d and revision %d applied",
				seed, run, r, err, k.value("cand", 7), a.term.Status.FenceAck, newest.Term, newest.Revision)
		}
		wantDelays(t, dir, fault.ExecutorFenceBeforeAck, fault.ExecutorApplyBeforeWrite, fault.ExecutorApplyBeforeAck)
		if errs := k.logErrors(&seen, run == runs-1); len(errs) > 0 {
			t.Errorf("seed %d run %d: kamailio logged %q", seed, run, errs)
		}
		if t.Failed() {
			break
		}
	}
}

// TestSequenceOldTermFirst is sequence 2 of #2948: the executor committed
// term T, the leader raises it to T+1, and the old leader's state of term
// T arrives before the new leader's.
func TestSequenceOldTermFirst(t *testing.T) { seqTerm(t, true, false) }

// TestSequenceFenceReplyLost is sequence 3 of #2948: in turn, the API takes
// the first fenceAck write of the new term and its reply is lost, or it
// refuses the first one to three. The executor fences again in that term.
func TestSequenceFenceReplyLost(t *testing.T) { seqTerm(t, false, true) }

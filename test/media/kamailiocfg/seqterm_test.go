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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// handover raises the ControlTerm's term while the executor fences and
// applies set 7 in a loop. After the raise the old leader writes old, if
// it has a revision, and the new leader writes newest once it sees its
// term's fenceAck. It returns what the executor wrote to set 7's key, and
// how many of those came before its record held the new term.
func handover(t *testing.T, e *executor.Executor, l *lockedAPI, ctl *tracedCtl, rng, erng *rand.Rand, old, newest v1alpha1.SetAuthoritySpec) ([]string, int) {
	t.Helper()
	ctl.mu.Lock()
	ctl.wrote = nil
	ctl.mu.Unlock()
	fenced := -1
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			_ = e.Fence(t.Context())
			if r, err := e.Load(); err == nil && r.Term == newest.Term && fenced < 0 {
				ctl.mu.Lock()
				fenced = len(ctl.wrote)
				ctl.mu.Unlock()
			}
			_ = e.Apply(t.Context(), 7)
			select {
			case <-done:
				return
			case <-time.After(pause(erng, 3*time.Millisecond)):
			}
		}
	})
	time.Sleep(pause(rng, 10*time.Millisecond)) //nolint:forbidigo // the run's random timing
	l.change(func(a *api) { a.term.Spec.Term = newest.Term })
	if old.Revision > 0 {
		time.Sleep(pause(rng, 10*time.Millisecond)) //nolint:forbidigo // the run's random timing
		l.change(func(a *api) { a.set.Spec = old })
	}
	acked := eventually(func() bool {
		var term int64
		l.change(func(a *api) { term = a.term.Status.FenceAck.Term })
		return term == newest.Term
	})
	l.change(func(a *api) { a.set.Spec = newest })
	time.Sleep(pause(rng, 10*time.Millisecond)) //nolint:forbidigo // the run's random timing
	close(done)
	wg.Wait()
	if !acked {
		t.Errorf("no fenceAck of term %d within 10 s", newest.Term)
	}
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Errorf("Apply of term %d: %v", newest.Term, err)
	}
	if fenced < 0 {
		fenced = len(ctl.wrote)
	}
	return ctl.wrote, fenced
}

// seqTerm runs a handover per run: sequence 2 of #2948 when stale is set,
// sequence 3 when lose is. Kamailio ends with the new leader's state, and
// gets no state of the old term once the executor's record holds the new.
func seqTerm(t *testing.T, stale, lose bool) {
	runs, seed := seqRuns(t)
	b := newNGBackend(t, false)
	k, c, db := seqKamailio(t, b.sock(7))
	a, l := seqAPI(b)
	ctl := &tracedCtl{Ctl: c}
	e := seqExecutor(t, t.TempDir(), ctl, db, l.kube(), l)
	seen := 0
	k.logErrors(&seen)

	// Writes of the old term's state before the fence, over all runs.
	oldFirst := 0
	for run := range runs {
		rng := rand.New(rand.NewPCG(seed, uint64(run)))
		erng := rand.New(rand.NewPCG(seed, uint64(runs+run)))
		delays(t, rng)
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
				l.lost, l.lostApplied = 1+rng.IntN(3), rng.IntN(2) == 0
			}
		})
		wrote, fenced := handover(t, e, l, ctl, rng, erng, old, newest)
		for i, w := range wrote {
			switch {
			case !stale || !strings.HasPrefix(w, fmt.Sprintf("%d:", old.Revision)):
			case i < fenced:
				oldFirst++
			default:
				t.Errorf("seed %d run %d: the executor wrote %q of term %d after it committed term %d", seed, run, w, old.Term, newest.Term)
			}
		}
		r, err := e.Load()
		if got := r.Sets[7]; err != nil || r.Term != newest.Term || got.Term != newest.Term || got.Revision != newest.Revision || got.Pending ||
			k.value("cand", 7) != candKey(newest) || a.term.Status.FenceAck.Term != newest.Term {
			t.Errorf("seed %d run %d: record %+v, %v; cand 7 %q; fenceAck %+v; want term %d and revision %d applied",
				seed, run, r, err, k.value("cand", 7), a.term.Status.FenceAck, newest.Term, newest.Revision)
		}
		if errs := k.logErrors(&seen); len(errs) > 0 {
			t.Errorf("seed %d run %d: kamailio logged %q", seed, run, errs)
		}
		if t.Failed() {
			break
		}
	}
	t.Logf("old term's state written before the fence: %d times", oldFirst)
}

// TestSequenceOldTermFirst is sequence 2 of #2948: the executor committed
// term T, the leader raises it to T+1, and the old leader's state of term
// T arrives before the new leader's.
func TestSequenceOldTermFirst(t *testing.T) { seqTerm(t, true, false) }

// TestSequenceFenceReplyLost is sequence 3 of #2948: the API refuses the
// first one to three fenceAck writes of the new term, or takes the first
// and its reply is lost, and the executor fences again in the same term.
func TestSequenceFenceReplyLost(t *testing.T) { seqTerm(t, false, true) }

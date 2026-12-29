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
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// TestSequenceExecutorRestart is sequence 6 of #2948, a variant per run in
// turn: the executor restarts, its record is deleted, or the API goes back
// to a snapshot with the term below the committed one and an older state.
// After a deletion or a snapshot Kamailio closes and gets no state of set 7
// until an administrator's recovery and a new term; each run ends with the
// new leader's state applied and Kamailio open.
func TestSequenceExecutorRestart(t *testing.T) {
	runs, seed := seqRuns(t, 3)
	b := newNGBackend(t, false)
	k, c, db := seqKamailio(t, b.sock(7))
	_, l := seqAPI(b)
	ctl := &tracedCtl{Ctl: c, l: l}
	kube := l.kube()
	dir := t.TempDir()
	e := seqExecutor(t, dir, ctl, db, kube, l)
	// The executor of the last restart.
	t.Cleanup(func() { _ = e.Close() })
	seen := 0
	k.logErrors(&seen, false)
	shv := func(name string) string {
		v := rpcStructs(k.kamcmd("pv.shvGet", name))
		if len(v) != 1 {
			t.Fatalf("pv.shvGet %s: %v", name, v)
		}
		return v[0]["value"]
	}

	for run := range runs {
		rng := rand.New(rand.NewPCG(seed, uint64(run)))
		faults := delays(t, rng)
		variant := []string{"restart", "record deleted", "API snapshot"}[run%3]
		var newest v1alpha1.SetAuthoritySpec
		var term int64
		l.change(func(a *api) { newest, term = a.set.Spec, a.term.Spec.Term })
		newest.Revision += 2
		newest.Candidate = run%2 == 0
		stop := executorLoop(t, e, rand.New(rand.NewPCG(seed, uint64(runs+run))), 5*time.Millisecond)
		time.Sleep(pause(rng, 10*time.Millisecond)) //nolint:forbidigo // the run's random timing

		if variant == "restart" {
			stop()
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			// Only the next executor sees the new state.
			l.change(func(a *api) { a.set.Spec = newest })
			var err error
			if e, err = executor.Open(dir, ctl, db, kube); err != nil {
				t.Fatal(err)
			}
			stop = executorLoop(t, e, rand.New(rand.NewPCG(seed, uint64(2*runs+run))), 5*time.Millisecond)
		} else {
			ctl.mu.Lock()
			from := len(ctl.wrote)
			ctl.mu.Unlock()
			// Either the leader writes a new revision once the record is
			// gone, or the snapshot holds the term before and an older
			// revision.
			old := newest
			old.Revision -= 3
			if variant == "record deleted" {
				old.Revision += 2
				// A step under way may save the record it read before, so
				// delete it until the executor finds it lost.
				for lost := false; !lost; {
					if err := os.Remove(filepath.Join(dir, "state.json")); err != nil {
						t.Fatal(err)
					}
					r, err := e.Load()
					lost = r.Lost || errors.Is(err, executor.ErrRecordLost)
				}
			} else {
				old.Term = term - 1
				l.change(func(a *api) { a.term.Spec.Term = term - 1 })
			}
			l.change(func(a *api) { a.set.Spec = old })
			closed := eventually(func() bool { return shv("auth_ready") == "0" })
			time.Sleep(pause(rng, 20*time.Millisecond)) //nolint:forbidigo // the run's random timing
			ctl.mu.Lock()
			wrote := ctl.wrote[from:]
			ctl.mu.Unlock()
			if !closed || len(wrote) != 0 {
				t.Errorf("seed %d run %d, %s: auth_ready 0 %t, set 7's key written %v; want Kamailio closed, nothing written", seed, run, variant, closed, wrote)
			}
			newest.Term = term + 1
			l.change(func(a *api) {
				a.term.Spec.Recovery = v1alpha1.Recovery{Term: a.term.Spec.Term, Nonce: fmt.Sprintf("n-%d-%d", seed, run)}
				a.term.Spec.Term = newest.Term
			})
			acked := eventually(func() bool {
				var f v1alpha1.FenceAck
				l.change(func(a *api) { f = a.term.Status.FenceAck })
				return f.Term == newest.Term
			})
			if !acked {
				t.Errorf("seed %d run %d, %s: no fenceAck of term %d after the recovery", seed, run, variant, newest.Term)
			}
			l.change(func(a *api) { a.set.Spec = newest })
		}
		opened := eventually(func() bool { return k.openWith(candKey(newest)) })
		stop()
		r, err := e.Load()
		if !opened || err != nil || r.Lost || r.TermBehind || r.Term != newest.Term || r.Sets[7].Revision != newest.Revision || r.Sets[7].Pending {
			t.Errorf("seed %d run %d, %s: Kamailio open with revision %d %t; record %+v, %v", seed, run, variant, newest.Revision, opened, r, err)
		}
		// A restart in the same term has nothing to fence.
		if variant != "restart" {
			wantDelays(t, faults, fault.ExecutorFenceBeforeAck)
		}
		wantDelays(t, faults, fault.ExecutorApplyBeforeWrite, fault.ExecutorApplyBeforeAck)
		if errs := k.logErrors(&seen, run == runs-1); len(errs) > 0 {
			t.Errorf("seed %d run %d, %s: kamailio logged %q", seed, run, variant, errs)
		}
		if t.Failed() {
			break
		}
	}
}

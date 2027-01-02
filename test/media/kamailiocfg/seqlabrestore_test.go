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
	"os"
	"path/filepath"
	"time"

	"k8s.io/client-go/util/retry"

	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// lab5: Kamailio is killed around the new term.
func (s *seqLab) lab5(slot seqSlot, rng *rand.Rand) v1alpha1.SetAuthoritySpec {
	s.delayAll(rng)
	before := s.term().Status.FenceAck.Incarnation
	s.wait(rng)
	term := s.raise()
	s.fact("handover-started", "term %d", term)
	// The kill comes before or after the fence.
	time.Sleep(pause(rng, 3*time.Second)) //nolint:forbidigo // the run's random timing
	s.kill("kamailio")
	s.fact("kamailio-restarted", "after incarnation %s", before)
	s.acked(term, before)
	spec := s.write(next(term, slot.n%2 == 0))
	s.applied(spec)
	s.fact("membership-restored", "revision %d", spec.Revision)
	return spec
}

// lab6: the executor is killed, its record is deleted, or the API goes back
// to a snapshot from before the committed term. After the last two
// Kamailio closes, and nothing writes the set until an administrator's
// recovery and a new term.
func (s *seqLab) lab6(slot seqSlot, rng *rand.Rand) v1alpha1.SetAuthoritySpec {
	s.delayAll(rng)
	restore := s.loseRecord
	switch slot.Kind {
	case "executor-restarted":
		return s.restartExecutor(slot, rng)
	case "record-deleted":
	case "api-restored":
		name := fmt.Sprintf("seq-%d", time.Now().UnixNano())
		s.mustVM("snapshot", name)
		restore = func() { s.mustVM("restore", name) }
		term := s.raise()
		s.acked(term, "")
		s.applied(s.write(next(term, slot.n%2 == 1)))
	default:
		s.t.Fatalf("sequence 6 has no kind %q", slot.Kind)
	}
	committed := s.term().Spec.Term
	s.wait(rng)
	restore()
	s.fact("fault", "%s", slot.Kind)
	s.mu.Lock()
	wrote, opened := s.wrote, s.opened
	s.mu.Unlock()
	if !eventuallyWithin(time.Minute, func() bool {
		v, _ := s.k.call("pv.shvGet", "auth_ready")
		got := rpcStructs(v)
		return len(got) == 1 && got[0]["value"] == "0"
	}) {
		s.t.Fatal("Kamailio is open a minute after the loss")
	}
	s.wait(rng)
	s.mu.Lock()
	if s.wrote != wrote || s.opened != opened {
		s.t.Errorf("before the recovery the executor wrote the set %d times and opened Kamailio %d times", s.wrote-wrote, s.opened-opened)
	}
	s.mu.Unlock()
	s.recover()
	term := s.raise()
	for term <= committed {
		term = s.raise()
	}
	s.acked(term, "")
	s.fact("authority-checked-again", "closed until the recovery, then fenceAck %d", term)
	s.mu.Lock()
	newest := s.writes.newest
	s.mu.Unlock()
	return s.write(func(spec *v1alpha1.SetAuthoritySpec) {
		next(term, slot.n%2 == 0)(spec)
		spec.Revision = newest + 1
	})
}

// restartExecutor kills the executor around a new state of the set.
func (s *seqLab) restartExecutor(slot seqSlot, rng *rand.Rand) v1alpha1.SetAuthoritySpec {
	s.wait(rng)
	done := make(chan error, 1)
	go func() { _, err := s.vm("kill", "executor"); done <- err }()
	time.Sleep(pause(rng, time.Second)) //nolint:forbidigo // the run's random timing
	spec := s.write(next(s.term().Spec.Term, slot.n%2 == 0))
	if err := <-done; err != nil {
		s.t.Fatal(err)
	}
	s.fact("fault", "%s", slot.Kind)
	s.applied(spec)
	s.fact("authority-checked-again", "revision %d", spec.Revision)
	return spec
}

// loseRecord deletes the executor's record until it finds it lost: a step
// under way may save the record that it read before.
func (s *seqLab) loseRecord() {
	s.t.Helper()
	dir := filepath.Join(s.dir, "record")
	if !eventuallyWithin(30*time.Second, func() bool {
		r, err := executor.ReadRecord(dir)
		if err == nil && !r.Lost {
			if err := os.Remove(filepath.Join(dir, "state.json")); err != nil {
				s.t.Fatal(err)
			}
		}
		return err == nil && r.Lost
	}) {
		s.t.Fatal("the executor does not find its record lost")
	}
	s.note("observer", "record lost")
}

// recover writes an administrator's recovery request.
func (s *seqLab) recover() {
	s.t.Helper()
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		ct, err := s.admin.Get(s.t.Context(), "kamailio-0")
		if err != nil {
			return err
		}
		ct.Spec.Recovery = v1alpha1.Recovery{UID: string(ct.UID), Term: ct.Spec.Term, Nonce: fmt.Sprintf("n-%d", time.Now().UnixNano())}
		_, err = s.admin.Update(s.t.Context(), ct)
		return err
	})
	if err != nil {
		s.t.Fatalf("the recovery request: %v", err)
	}
	s.note("observer", "recovery")
}

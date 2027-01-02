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
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// TestLabSequences runs the sequences of #2948 that the test leads on the
// lab, with the chart's own executor in its dravoip_faults build.
func TestLabSequences(t *testing.T) {
	s := newSeqLab(t)
	s.applied(s.authority().Spec)
	// A run starts from what the one before leaves.
	s.run(map[int]seqBody{2: s.lab2, 3: s.lab3, 4: s.lab4, 5: s.lab5, 6: s.lab6, 7: s.lab7, 8: s.lab8})
}

// wait is the random timing between two steps: the executor ticks each
// second.
func (s *seqLab) wait(rng *rand.Rand) {
	time.Sleep(pause(rng, 1500*time.Millisecond)) //nolint:forbidigo // the run's random timing
}

// delayed returns a fault that delays each hit of point by up to 300 ms.
func delayed(rng *rand.Rand, point string) string {
	return fmt.Sprintf(`{"point":%q,"action":"delay","delay":%q,"count":1000000}`, point, pause(rng, 300*time.Millisecond))
}

// delayAll delays each of the executor's points.
func (s *seqLab) delayAll(rng *rand.Rand) {
	s.t.Helper()
	s.faults(delayed(rng, fault.ExecutorApplyBeforeWrite), delayed(rng, fault.ExecutorApplyBeforeAck), delayed(rng, fault.ExecutorFenceBeforeAck))
}

// hits returns how often the fault action fired at point.
func (s *seqLab) hits(point, action string) int {
	s.t.Helper()
	b, err := os.ReadFile(filepath.Join(s.dir, "executor", "fault-hits.log"))
	if err != nil {
		s.t.Fatal(err)
	}
	return strings.Count(string(b), point+" "+action+"\n")
}

// next is the leader's next state of the set, in term.
func next(term int64, candidate bool) func(*v1alpha1.SetAuthoritySpec) {
	return func(spec *v1alpha1.SetAuthoritySpec) {
		spec.Revision++
		spec.Term, spec.Candidate = term, candidate
	}
}

// lab2: the state of the old term reaches the API server after the new term
// and before the new leader's state, and the executor refuses it.
func (s *seqLab) lab2(slot seqSlot, rng *rand.Rand) v1alpha1.SetAuthoritySpec {
	s.delayAll(rng)
	old := s.term()
	if old.Status.FenceAck.Term != old.Spec.Term {
		s.t.Fatalf("the executor has not committed the old term: %+v", old)
	}
	s.fact("term-11-committed", "fenceAck %d", old.Status.FenceAck.Term)
	s.wait(rng)
	term := s.raise()
	s.fact("authority-at-12", "term %d", term)
	s.wait(rng)
	spec := s.write(next(old.Spec.Term, slot.n%2 == 0))
	s.fact("term-11-state-arrived", "revision %d of term %d", spec.Revision, spec.Term)
	s.acked(term, "")
	s.refused(fmt.Sprintf("term %d: the ControlTerm has %d", old.Spec.Term, term))
	s.fact("term-11-state-refused", "revision %d", spec.Revision)
	return s.write(next(term, slot.n%4 >= 2))
}

// lab3: the fenceAck of the new term fails 1 to 3 times before the API
// server takes it, or its reply is lost once after that.
func (s *seqLab) lab3(slot seqSlot, rng *rand.Rand) v1alpha1.SetAuthoritySpec {
	point, count := fault.ExecutorFenceBeforeAck, 1+rng.IntN(3)
	if slot.n%2 == 1 {
		point, count = fault.ExecutorFenceAfterAck, 1
	}
	s.faults(delayed(rng, fault.ExecutorApplyBeforeWrite), delayed(rng, fault.ExecutorApplyBeforeAck),
		fmt.Sprintf(`{"point":%q,"action":"error","errno":5,"count":%d}`, point, count))
	s.wait(rng)
	term := s.raise()
	if !eventuallyWithin(time.Minute, func() bool { return s.hits(point, "error") == count }) {
		s.t.Fatalf("%d errors at %s, want %d", s.hits(point, "error"), point, count)
	}
	s.fact("fence-reply-lost", "%d times at %s", count, point)
	// The record has the ack only once a fence ended without an error.
	if !eventuallyWithin(time.Minute, func() bool {
		r, err := executor.ReadRecord(filepath.Join(s.dir, "record"))
		return err == nil && r.Term == term && r.Acked
	}) {
		s.t.Fatalf("the executor did not retry the fence of term %d", term)
	}
	s.fact("fence-retried-in-term", "the record has the fenceAck of term %d", term)
	s.acked(term, "")
	s.fact("fence-confirmed", "the ControlTerm has the fenceAck of term %d", term)
	return s.write(next(term, slot.n%4 < 2))
}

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
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/util/retry"

	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// write writes f's change of the set as its leader, and returns the spec.
func (s *seqLab) write(f func(*v1alpha1.SetAuthoritySpec)) v1alpha1.SetAuthoritySpec {
	s.t.Helper()
	var spec v1alpha1.SetAuthoritySpec
	// The executor writes the status meanwhile.
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		sa, err := s.sets.Get(s.t.Context(), s.set)
		if err != nil {
			return err
		}
		f(&sa.Spec)
		spec = sa.Spec
		s.mu.Lock()
		s.writes.specs[spec.Revision] = spec
		s.mu.Unlock()
		_, err = s.sets.Update(s.t.Context(), sa)
		return err
	})
	if err != nil {
		s.t.Fatalf("write %+v: %v", spec, err)
	}
	s.note("observer", "set %+v", spec)
	return spec
}

// raise raises the term by 1, as a new leader does, and returns it.
func (s *seqLab) raise() int64 {
	s.t.Helper()
	var term int64
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		ct, err := s.terms.Get(s.t.Context(), "kamailio-0")
		if err != nil {
			return err
		}
		ct.Spec.Term++
		term = ct.Spec.Term
		_, err = s.terms.Update(s.t.Context(), ct)
		return err
	})
	if err != nil {
		s.t.Fatalf("raise the term to %d: %v", term, err)
	}
	s.note("observer", "term %d", term)
	return term
}

// acked waits for the fenceAck of term, from another incarnation than not.
func (s *seqLab) acked(term int64, not string) {
	s.t.Helper()
	if !eventuallyWithin(time.Minute, func() bool {
		a := s.term().Status.FenceAck
		return a.Term == term && a.Incarnation != not
	}) {
		s.t.Fatalf("no fenceAck of term %d within a minute: %+v", term, s.term().Status)
	}
	s.note("observer", "fenceAck %d", term)
}

// applied waits until Kamailio is open with want, and the executor's
// record and the set's status say so.
func (s *seqLab) applied(want v1alpha1.SetAuthoritySpec) {
	s.t.Helper()
	var state string
	if !eventuallyWithin(time.Minute, func() bool {
		st := s.authority().Status
		r, err := executor.ReadRecord(filepath.Join(s.dir, "record"))
		got := r.Sets[seqSet]
		open := s.k.openWith(candKey(want))
		state = fmt.Sprintf("open with it %t, status %+v, record %+v, %v", open, st, r, err)
		return open && st.ReadBack == "Matched" && st.Revision == want.Revision && st.Term == want.Term &&
			err == nil && !r.Lost && !r.TermBehind && r.Term == want.Term && got.Revision == want.Revision && !got.Pending
	}) {
		s.t.Fatalf("Kamailio does not hold %+v after a minute: %s", want, state)
	}
	s.note("observer", "applied revision %d", want.Revision)
}

// log returns the lines that container logged in this run.
func (s *seqLab) log(container string) []string {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(s.t.Context(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, filepath.Join(s.dir, "vm"), "logs", container).Output()
	if err != nil {
		s.t.Fatalf("the log of %s: %v", container, err)
	}
	for l := range strings.Lines(string(out)) {
		if !strings.HasSuffix(l, "\n") {
			break // the runtime still writes it
		}
		if at, _, _ := strings.Cut(l, " "); at > s.read[container] {
			s.read[container] = at
			s.lines[container] = append(s.lines[container], l)
		}
	}
	return s.lines[container]
}

// The first look at the log ends within a line.
func TestSeqLabLog(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	vm := "#!/bin/sh\ncd " + dir + "\nif [ -e looked ]; then printf '1 a\\n2 x ERROR: b\\n3 c\\n'; else touch looked; printf '1 a\\n2 x ERR'; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "vm"), []byte(vm), 0o755); err != nil {
		t.Fatal(err)
	}
	s := &seqLab{t: t, dir: dir, lines: map[string][]string{}, read: map[string]string{}}
	for _, want := range []string{"1 a\n", "1 a\n2 x ERROR: b\n3 c\n", "1 a\n2 x ERROR: b\n3 c\n"} {
		if got := strings.Join(s.log("kamailio"), ""); got != want {
			t.Errorf("log: %q, want %q", got, want)
		}
	}
}

// settledLog returns what Kamailio logged in this run until now, up to
// mark, which it writes to the same stderr.
func (s *seqLab) settledLog(mark string) []string {
	s.t.Helper()
	s.mustVM("mark", mark)
	if !eventually(func() bool { return strings.Contains(strings.Join(s.log("kamailio"), ""), mark) }) {
		s.t.Fatalf("no %q in Kamailio's log", mark)
	}
	return s.lines["kamailio"]
}

// refused waits until the executor logs that it refused what.
func (s *seqLab) refused(what string) {
	s.t.Helper()
	if !eventuallyWithin(30*time.Second, func() bool { return strings.Contains(strings.Join(s.log("executor"), ""), "refused "+what) }) {
		s.t.Fatalf("the executor does not log that it refused %s: %q", what, s.log("executor"))
	}
	s.note("observer", "refused %s", what)
}

// faults replaces the executor's faults, and forgets the hits.
func (s *seqLab) faults(entries ...string) {
	s.t.Helper()
	dir := filepath.Join(s.dir, "executor")
	tmp := filepath.Join(dir, "faults.json.new")
	err := os.WriteFile(tmp, []byte("["+strings.Join(entries, ",")+"]"), 0o644)
	if err == nil {
		err = os.Rename(tmp, filepath.Join(dir, "faults.json"))
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "fault-hits.log"), nil, 0o600)
	}
	if err != nil {
		s.t.Fatal(err)
	}
	s.note("observer", "faults %s", strings.Join(entries, " "))
}

// seqBody makes a run and returns the state that Kamailio then must hold.
type seqBody func(slot seqSlot, rng *rand.Rand) v1alpha1.SetAuthoritySpec

// run makes the plan's runs of bodies' sequences in its order, until one
// fails. The logs of a run are in out/<slot>, from the end of the one before
// or the call of run.
func (s *seqLab) run(bodies map[int]seqBody) {
	s.t.Helper()
	b, err := os.ReadFile(filepath.Join(s.dir, "plan.json"))
	if err != nil {
		s.t.Fatal(err)
	}
	var plan []seqSlot
	if err := json.Unmarshal(b, &plan); err != nil {
		s.t.Fatal(err)
	}
	s.read = map[string]string{"executor": stamp(), "kamailio": stamp()}
	whole, ran := s.t, 0
	for _, slot := range plan {
		if bodies[slot.Sequence] == nil {
			continue
		}
		ran++
		if !whole.Run(slot.Slot, func(t *testing.T) {
			s.t, s.k.t = t, t
			defer func() { s.t, s.k.t = whole, whole }()
			s.slot(slot, bodies[slot.Sequence])
		}) {
			return
		}
	}
	if ran == 0 {
		whole.Fatal("the plan has no run of this test")
	}
}

// slot makes one run of the plan.
func (s *seqLab) slot(slot seqSlot, body seqBody) {
	s.t.Helper()
	seed, file, err := slot.parse()
	if err != nil {
		s.t.Fatal(err)
	}
	dir := filepath.Join(s.dir, "out", slot.Slot)
	s.begin(dir)
	defer s.save(dir)
	defer func() {
		if s.t.Failed() {
			s.log("executor")
			s.log("kamailio")
		}
	}()
	if err := os.WriteFile(filepath.Join(dir, "slot.json"), file, 0o644); err != nil {
		s.t.Fatal(err)
	}
	want := body(slot, rand.New(rand.NewPCG(seed, 0)))
	s.applied(want)
	s.log("executor")
	errs := errorLines(s.settledLog("end of "+slot.Slot), s.started)
	if s.allow != nil {
		errs = s.allow(errs)
	}
	if len(errs) > 0 {
		s.t.Errorf("kamailio logged %q", errs)
	}
	s.mu.Lock()
	if len(s.bad) > 0 {
		s.t.Errorf("the executor wrote what it must not: %q", s.bad)
	}
	if s.writes.newest < want.Revision {
		s.t.Errorf("Kamailio holds revision %d, but the relay saw none after %d", want.Revision, s.writes.newest)
	}
	s.mu.Unlock()
	if s.t.Failed() {
		return
	}
	if err := os.WriteFile(filepath.Join(dir, "passed"), nil, 0o644); err != nil {
		s.t.Fatal(err)
	}
}

// begin starts the logs of a run in dir, a new directory.
func (s *seqLab) begin(dir string) {
	s.t.Helper()
	if err := os.Mkdir(dir, 0o755); err != nil {
		s.t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines, s.started = map[string][]string{}, ""
	for _, name := range []string{"ctl", "observer"} {
		if f := s.out[name]; f != nil {
			_ = f.Close()
		}
		f, err := os.Create(filepath.Join(dir, name+".log"))
		if err != nil {
			s.t.Fatal(err)
		}
		s.out[name] = f
	}
}

// save writes the containers' logs of the run to dir, each with its side of
// ctl.log: the executor's commands, and Kamailio's replies.
func (s *seqLab) save(dir string) {
	s.t.Helper()
	ctl, err := os.ReadFile(filepath.Join(dir, "ctl.log"))
	if err != nil {
		s.t.Error(err)
	}
	for name, lines := range withCommands(s.lines["executor"], s.lines["kamailio"], string(ctl)) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Join(lines, "")), 0o644); err != nil {
			s.t.Error(err)
		}
	}
}

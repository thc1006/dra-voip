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
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"

	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// offer has the API server take spec as the leader's next write, and
// reports whether it refused spec as invalid.
func (s *seqLab) offer(spec v1alpha1.SetAuthoritySpec) (refused bool) {
	s.t.Helper()
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		sa := s.authority()
		sa.Spec = spec
		_, err := s.sets.Update(s.t.Context(), sa)
		return err
	})
	if err != nil && !apierrors.IsInvalid(err) {
		s.t.Fatal(err)
	}
	s.note("observer", "the API server on %+v: %v", spec, err)
	return err != nil
}

// inject writes spec into etcd, past the API server's rules, with a status
// that has the executor apply it.
func (s *seqLab) inject(spec v1alpha1.SetAuthoritySpec) {
	s.t.Helper()
	sa := s.authority()
	sa.Spec, sa.Status.ReadBack = spec, "Unknown"
	sa.APIVersion, sa.Kind, sa.ResourceVersion = "dra.voip/v1alpha1", "SetAuthority", ""
	b, err := json.Marshal(sa)
	if err != nil {
		s.t.Fatal(err)
	}
	s.mustVM("put", s.set, string(b))
	s.note("observer", "etcd %+v", spec)
}

// lab4: the revision before the applied one, the applied one with other
// content, and the same once more, in a random order. The API server
// refuses the first two, so that only etcd brings them to the executor,
// which refuses them too.
func (s *seqLab) lab4(slot seqSlot, rng *rand.Rand) v1alpha1.SetAuthoritySpec {
	s.delayAll(rng)
	older := s.authority().Spec
	newest := s.write(next(older.Term, slot.n%2 == 0))
	s.applied(newest)
	other := newest
	other.Candidate = !newest.Candidate
	specs := []v1alpha1.SetAuthoritySpec{older, other, newest}
	order := rng.Perm(len(specs))
	for _, i := range order {
		if got := s.offer(specs[i]); got != (i < 2) {
			s.t.Errorf("the API server refused %+v: %t", specs[i], got)
		}
	}
	for _, i := range order {
		s.wait(rng)
		s.inject(specs[i])
		switch i {
		case 0:
			s.refused(fmt.Sprintf("revision %d, older than the applied %d", older.Revision, newest.Revision))
			s.fact("old-revision-refused", "revision %d", older.Revision)
		case 1:
			s.refused(fmt.Sprintf("revision %d: its content differs", newest.Revision))
			s.fact("other-content-refused", "revision %d", newest.Revision)
		default:
			s.applied(newest)
			s.fact("resend-accepted", "revision %d", newest.Revision)
		}
	}
	s.inject(newest)
	return newest
}

// lab7: around a new state a second executor starts on the executor's
// directory, or voip-controller's user writes the set over the ctl socket.
func (s *seqLab) lab7(slot seqSlot, rng *rand.Rand) v1alpha1.SetAuthoritySpec {
	s.delayAll(rng)
	var cmd []string
	var want string
	switch slot.Kind {
	case "second-executor":
		cmd, want = []string{"second"}, "another process holds the flock"
	case "controller-uid":
		// The executor's user gets through.
		s.mustVM("kamcmd", fmt.Sprint(os.Getuid()), fmt.Sprint(os.Getgid()), "core.uptime")
		cmd = []string{"kamcmd", controllerUID, controllerUID, "htable.sets", "cand", fmt.Sprintf("s:%d", seqSet), "s:1:1:claim-x:" + testEpoch}
		want = "Permission denied"
	default:
		s.t.Fatalf("sequence 7 has no kind %q", slot.Kind)
	}
	after, done := pause(rng, 2*time.Second), make(chan error, 1)
	go func() {
		time.Sleep(after) //nolint:forbidigo // the run's random timing
		s.fact("second-writer-tried", "%q", cmd)
		if _, err := s.vm(cmd...); err == nil || !strings.Contains(err.Error(), want) {
			done <- fmt.Errorf("%q: %v, want %q", cmd, err, want)
			return
		}
		done <- nil
	}()
	s.wait(rng)
	spec := s.write(next(s.term().Spec.Term, slot.n%4 < 2))
	if err := <-done; err != nil {
		s.t.Error(err)
	} else {
		s.fact("second-writer-kept-out", "%s", want)
	}
	return spec
}

// lab8: the executor is killed before it writes the set, once Kamailio took
// the write, once it read it back, and at a random time. The next one
// applies the set.
func (s *seqLab) lab8(slot seqSlot, rng *rand.Rand) v1alpha1.SetAuthoritySpec {
	where := []string{fault.ExecutorApplyBeforeWrite, "reply", fault.ExecutorApplyBeforeAck, "random"}[slot.n%4]
	goFile := "go-" + slot.Slot
	pauseAt := func(point string) string {
		return fmt.Sprintf(`{"point":%q,"action":"pause","file":"/var/lib/dra-voip/%s","count":1}`, point, goFile)
	}
	term := s.term().Spec.Term
	var spec v1alpha1.SetAuthoritySpec
	pending := true
	switch where {
	case "random":
		// The apply does not end before the kill.
		s.faults(delayed(rng, fault.ExecutorApplyBeforeWrite), pauseAt(fault.ExecutorApplyBeforeAck))
		spec = s.write(next(term, slot.n%8 < 4))
		if !eventually(func() bool {
			r, err := executor.ReadRecord(filepath.Join(s.dir, "record"))
			return err == nil && r.Sets[seqSet].Revision == spec.Revision
		}) {
			s.t.Fatalf("the executor does not start to apply revision %d", spec.Revision)
		}
		time.Sleep(pause(rng, 300*time.Millisecond)) //nolint:forbidigo // the run's random timing
	case "reply":
		s.delayAll(rng)
		held, release := s.holdReply()
		defer release()
		spec = s.write(next(term, slot.n%8 < 4))
		receive(s.t, held, "write of the set")
	default:
		s.faults(pauseAt(where))
		spec = s.write(next(term, slot.n%8 < 4))
		if !eventuallyWithin(30*time.Second, func() bool { return s.hits(where, "pause") == 1 }) {
			s.t.Fatalf("the executor does not pause at %s", where)
		}
		pending = where == fault.ExecutorApplyBeforeWrite
	}
	if where != "random" {
		r, err := executor.ReadRecord(filepath.Join(s.dir, "record"))
		if got := r.Sets[seqSet]; err != nil || got.Revision != spec.Revision || got.Pending != pending {
			s.t.Errorf("at %s the record has %+v, %v; want revision %d pending %t", where, got, err, spec.Revision, pending)
		}
	}
	if st := s.authority().Status; st.ReadBack == "Matched" && st.Revision == spec.Revision {
		s.t.Fatalf("the apply of revision %d ended before the kill at %s", spec.Revision, where)
	}
	s.fact("apply-started", "revision %d, kill at %s", spec.Revision, where)
	s.kill("executor")
	s.fact("executor-killed", "and it runs again")
	// The next executor may be the first to come to the pause.
	if err := os.WriteFile(filepath.Join(s.dir, "executor", goFile), nil, 0o644); err != nil {
		s.t.Fatal(err)
	}
	s.delayAll(rng)
	s.applied(spec)
	s.fact("state-recovered", "revision %d", spec.Revision)
	return spec
}

// holdReply keeps Kamailio's next reply to a write of the set from the
// executor until release.
func (s *seqLab) holdReply() (held chan struct{}, release func()) {
	held, done := make(chan struct{}), make(chan struct{})
	s.mu.Lock()
	s.hold = func() {
		close(held)
		<-done
	}
	s.mu.Unlock()
	return held, func() { close(done) }
}

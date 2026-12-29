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
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// The orders of TestControllerHandover: when the old leader's held write of
// set 7 goes on.
const (
	// The old leader resumes after the new one changed the membership.
	orderResumed = "resumed"
	// The new leader wrote first.
	orderAfter = "after"
	// The API server took the write before the new term, and its reply is lost.
	orderReplyLost = "reply-lost"
	// The new leader has its term and has written nothing.
	orderBefore = "before"
	// As orderAfter, with Kamailio restarted before the new leader's write.
	orderKamailioRestart = "kamailio-restart"
)

// handoverTest has one voip-controller that leads and one that stands by.
type handoverTest struct {
	*cluster
	t       *testing.T // of the whole test
	k       *g2
	tr      *executorTrace
	kc      kubernetes.Interface
	terms   *kube.ControlTerms
	sets    *kube.SetAuthorities
	leader  *controllerProcess
	started int
}

// start starts a voip-controller and waits until it asks for the Lease.
func (h *handoverTest) start() *controllerProcess {
	h.t.Helper()
	h.started++
	p := h.controller(h.t, fmt.Sprintf("voip-controller-%d", h.started))
	if !eventuallyWithin(30*time.Second, func() bool { return strings.Contains(logged(p.log), "Attempting to acquire") }) {
		h.t.Fatalf("voip-controller-%d does not ask for the Lease", h.started)
	}
	return p
}

// nodeReady sets whether the node controller hears from the relay's node.
// The leader makes set 7 a candidate, or takes it out.
func (h *handoverTest) nodeReady(t *testing.T, ready bool) {
	t.Helper()
	status := "Unknown"
	if ready {
		status = "True"
	}
	patch := fmt.Appendf(nil, `{"status":{"conditions":[{"type":"Ready","status":%q}]}}`, status)
	if _, err := h.kc.CoreV1().Nodes().Patch(t.Context(), "worker-a", types.StrategicMergePatchType, patch, metav1.PatchOptions{}, "status"); err != nil {
		t.Fatal(err)
	}
}

func (h *handoverTest) term(t *testing.T) *v1alpha1.ControlTerm {
	t.Helper()
	ct, err := h.terms.Get(t.Context(), "kamailio-0")
	if err != nil {
		t.Fatal(err)
	}
	return ct
}

func (h *handoverTest) set(t *testing.T) *v1alpha1.SetAuthority {
	t.Helper()
	sa, err := h.sets.Get(t.Context(), "set-7")
	if err != nil {
		t.Fatal(err)
	}
	return sa
}

// waitSet waits until the API server has set 7 at term, a candidate or not.
func (h *handoverTest) waitSet(t *testing.T, term int64, candidate bool) {
	t.Helper()
	var s v1alpha1.SetAuthoritySpec
	if !eventuallyWithin(30*time.Second, func() bool { s = h.set(t).Spec; return s.Term == term && s.Candidate == candidate }) {
		t.Fatalf("set 7 is %+v after 30 s, want term %d and candidate %t", s, term, candidate)
	}
}

// kamailioHas waits until the executor acknowledged the API server's set 7
// and Kamailio holds it: its key, the list of candidates and its member.
func (h *handoverTest) kamailioHas(t *testing.T) {
	t.Helper()
	var state string
	if !eventuallyWithin(30*time.Second, func() bool {
		sa := h.set(t)
		list, active := "", "0"
		if sa.Spec.Candidate {
			list = "7"
		}
		if sa.Spec.Available {
			active = "1"
		}
		sets, _ := h.k.call("htable.get", "cand", "s:sets")
		shown, _ := h.k.call("rtpengine.show", sa.Spec.Member)
		s, m := rpcStructs(sets), rpcStructs(shown)
		state = fmt.Sprintf("set 7 %+v, status %+v; cand sets %v, member %v", sa.Spec, sa.Status, s, m)
		return sa.Status.ReadBack == "Matched" && sa.Status.Term == sa.Spec.Term && sa.Status.Revision == sa.Spec.Revision &&
			h.k.openWith(candKey(sa.Spec)) && len(s) == 1 && s[0]["value"] == list && len(m) == 1 && m[0]["active"] == active
	}) {
		t.Fatalf("Kamailio does not hold the leader's set 7 after 30 s: %s", state)
	}
}

// receive returns what c gets, or ends the test.
func receive[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	var v T
	select {
	case v = <-c:
	case <-time.After(30 * time.Second):
		t.Fatalf("no %s in 30 s", what)
	}
	return v
}

// signal sends s to p.
func (h *handoverTest) signal(t *testing.T, p *controllerProcess, s syscall.Signal) {
	t.Helper()
	if err := p.Signal(s); err != nil {
		t.Fatal(err)
	}
}

// run stops the leader while its write of set 7 is under way, until another
// voip-controller leads.
func (h *handoverTest) run(t *testing.T, order string, rng *rand.Rand) {
	t.Helper()
	old, next := h.leader, h.start()
	h.leader = next
	before := h.set(t).Spec
	term := before.Term + 1
	// The held write makes the set a candidate or withdraws it, and the new
	// leader ends with the other.
	want := before.Candidate
	h.tr.mu.Lock()
	h.tr.wrote = nil
	h.tr.mu.Unlock()

	time.Sleep(pause(rng, time.Second)) //nolint:forbidigo // the run's random timing
	call := old.link.hold(http.MethodPut, "/setauthorities/set-7")
	h.nodeReady(t, !want)
	var stale v1alpha1.SetAuthority
	if err := json.Unmarshal(receive(t, call.held, "write of the old leader"), &stale); err != nil {
		t.Fatal(err)
	}
	if stale.Spec.Candidate == want {
		t.Fatalf("the old leader writes %+v, want candidate %t", stale.Spec, !want)
	}
	h.signal(t, old, syscall.SIGSTOP)
	release := func(reply bool, code int) {
		t.Helper()
		call.send <- reply
		if got := receive(t, call.code, "answer to the old leader's write"); got != code {
			t.Errorf("the old leader's write of term %d got %d, want %d", stale.Spec.Term, got, code)
		}
	}
	if order == orderReplyLost {
		release(false, http.StatusOK)
	}
	if order != orderResumed {
		h.nodeReady(t, want)
	}
	first := next.link.hold(http.MethodPut, "/setauthorities/set-7")
	if !eventuallyWithin(time.Minute, func() bool { return h.term(t).Spec.Term == term }) {
		t.Fatalf("no voip-controller raised the term to %d in a minute", term)
	}
	time.Sleep(pause(rng, 3*time.Second)) //nolint:forbidigo // the run's random timing
	switch order {
	case orderKamailioRestart:
		h.k.restart()
		h.tr.mu.Lock()
		h.tr.spec = v1alpha1.SetAuthoritySpec{}
		h.tr.mu.Unlock()
		if !eventuallyWithin(30*time.Second, func() bool {
			h.tr.mu.Lock()
			defer h.tr.mu.Unlock()
			return h.tr.term == term && h.tr.spec == before
		}) {
			t.Fatalf("the executor did not read %+v again after the restart", before)
		}
	case orderBefore:
		release(true, http.StatusOK)
		refused := fmt.Sprintf("set 7: refused term %d: the ControlTerm has %d", stale.Spec.Term, term)
		if !eventuallyWithin(30*time.Second, func() bool {
			h.tr.mu.Lock()
			defer h.tr.mu.Unlock()
			return h.tr.term == term && h.tr.spec == stale.Spec && strings.Contains(logged(h.tr.log), refused)
		}) {
			t.Fatalf("the executor did not read %+v and log %q", stale.Spec, refused)
		}
	}
	receive(t, first.held, "write of the new leader")
	first.send <- true
	h.waitSet(t, term, want != (order == orderResumed))
	if order == orderResumed {
		h.nodeReady(t, want)
		h.waitSet(t, term, want)
		h.signal(t, old, syscall.SIGCONT)
	}
	time.Sleep(pause(rng, time.Second)) //nolint:forbidigo // the run's random timing
	if order != orderReplyLost && order != orderBefore {
		release(true, http.StatusConflict)
	}
	if order != orderResumed {
		h.signal(t, old, syscall.SIGCONT)
	}
	if err := receive(t, old.exited, "end of the old leader"); err == nil || !strings.Contains(logged(old.log), "lost the Lease") {
		t.Errorf("the old leader ended with %v, want it to end as it lost the Lease", err)
	}

	h.kamailioHas(t)
	if s, ack := h.set(t).Spec, h.term(t).Status.FenceAck; s.Term != term || s.Candidate != want || ack.Term != term {
		t.Errorf("set 7 %+v, fenceAck %+v; want term %d and candidate %t", s, ack, term, want)
	}
	h.tr.mu.Lock()
	for _, w := range h.tr.wrote {
		// After a restart the executor may write an old state that is no
		// candidate, but not make the set a candidate with one.
		if w.term == term && w.spec.Term < term && (w.value == candKey(stale.Spec) || before.Candidate && w.value == candKey(before)) {
			t.Errorf("the executor wrote %q of term %d after it read term %d", w.value, w.spec.Term, w.term)
		}
	}
	h.tr.mu.Unlock()

	// The next run's held write goes the other way.
	h.nodeReady(t, !want)
	h.waitSet(t, term, !want)
	h.kamailioHas(t)
}

// TestControllerHandover hands Kamailio over between two voip-controller
// processes, in sequence 1 of #2948 and in the four orders of X03, against
// kube-apiserver with the chart's RBAC and policies. Kamailio takes no
// write of the old leader once the executor read the new term, and ends with
// the new leader's membership.
func TestControllerHandover(t *testing.T) {
	t.Parallel()
	runs, seed := seqRuns(t, 1)
	b := newNGBackend(t, false)
	c := startCluster(t, b.addr)
	k, _, db := seqKamailio(t, b.sock(7))
	h := &handoverTest{cluster: c, t: t, k: k, tr: c.runExecutor(t, k, db)}
	cfg := &rest.Config{Host: c.URL}
	var err error
	if h.kc, err = kubernetes.NewForConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if h.terms, err = kube.NewControlTerms(cfg); err != nil {
		t.Fatal(err)
	}
	if h.sets, err = kube.NewSetAuthorities(cfg); err != nil {
		t.Fatal(err)
	}
	h.nodeReady(t, true)
	h.leader = h.start()
	if !eventuallyWithin(30*time.Second, func() bool { return h.set(t).Spec.Candidate }) {
		t.Fatalf("set 7 is %+v after 30 s, want a candidate", h.set(t).Spec)
	}
	h.kamailioHas(t)

	for i, order := range []string{orderResumed, orderAfter, orderReplyLost, orderBefore, orderKamailioRestart} {
		ok := t.Run(order, func(t *testing.T) {
			for run := range runs {
				h.run(t, order, rand.New(rand.NewPCG(seed, uint64(i*runs+run))))
				if t.Failed() {
					t.Fatalf("run %d failed", run)
				}
			}
		})
		// The next order starts from what this one leaves.
		if !ok {
			break
		}
	}
}

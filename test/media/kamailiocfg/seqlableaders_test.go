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
	"bytes"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// leaderWrote learns the set from r, the API server's reply to a write of it.
func (s *seqLab) leaderWrote(r *http.Response) error {
	if r.Request.Method != http.MethodPut || r.StatusCode != http.StatusOK || !strings.HasSuffix(r.Request.URL.Path, "/setauthorities/"+s.set) {
		return nil
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	var sa v1alpha1.SetAuthority
	if err := json.Unmarshal(b, &sa); err != nil {
		return err
	}
	s.learn(sa.Spec)
	return nil
}

// cluster is the lab's for controller: the chart's voip-controller and its
// arguments, and an API server that takes any request as an
// administrator's, which a voip-controller's then impersonates.
func (s *seqLab) cluster() *cluster {
	s.t.Helper()
	cfg, err := kube.RESTConfig(filepath.Join(s.dir, "kubeconfig"))
	if err != nil {
		s.t.Fatal(err)
	}
	tr, err := rest.TransportFor(cfg)
	if err != nil {
		s.t.Fatal(err)
	}
	u, err := url.Parse(cfg.Host)
	if err != nil {
		s.t.Fatal(err)
	}
	srv := httptest.NewServer(&httputil.ReverseProxy{Transport: tr, FlushInterval: -1, ModifyResponse: s.leaderWrote,
		Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(u) }})
	s.t.Cleanup(srv.Close)
	s.t.Cleanup(srv.CloseClientConnections)
	c := &cluster{URL: srv.URL, bin: filepath.Join(s.dir, "voip-controller")}
	b, err := os.ReadFile(filepath.Join(s.dir, "controller-args.json"))
	if err != nil {
		s.t.Fatal(err)
	}
	if err := json.Unmarshal(b, &c.Args); err != nil {
		s.t.Fatal(err)
	}
	return c
}

// candidate waits until a leader of term has the set a candidate, or not.
func (s *seqLab) candidate(term int64, want bool) {
	s.t.Helper()
	if !eventuallyWithin(time.Minute, func() bool { spec := s.authority().Spec; return spec.Term == term && spec.Candidate == want }) {
		s.t.Fatalf("the set is %+v after a minute, want term %d and candidate %t", s.authority().Spec, term, want)
	}
}

// relayNode stops or starts kubelet on the relay's node, and waits until
// the Node is not Ready, or Ready. The leader takes the set out of the
// candidates, or makes it one.
func (s *seqLab) relayNode(kc kubernetes.Interface, ready bool) {
	s.t.Helper()
	verb := "stop"
	if ready {
		verb = "start"
	}
	s.mustVM("kubelet", verb)
	if !eventuallyWithin(3*time.Minute, func() bool {
		n, err := kc.CoreV1().Nodes().Get(s.t.Context(), "worker-a", metav1.GetOptions{})
		return err == nil && slices.ContainsFunc(n.Status.Conditions, func(c corev1.NodeCondition) bool {
			return c.Type == corev1.NodeReady && (c.Status == corev1.ConditionTrue) == ready
		})
	}) {
		s.t.Fatalf("worker-a is not Ready=%t 3 minutes after the %s of kubelet", ready, verb)
	}
	s.note("observer", "worker-a Ready=%t", ready)
}

// TestLabLeaderResumes is sequence 1 of #2948 on the lab, between two
// processes of the chart's voip-controller: the old leader is stopped with
// SIGSTOP while its write of the set is on its way, the new one changes the
// set twice, and the old one resumes and its write arrives.
func TestLabLeaderResumes(t *testing.T) {
	s := newSeqLab(t)
	h := &handoverTest{cluster: s.cluster(), t: t, k: s.k}
	kc, err := kubernetes.NewForConfig(&rest.Config{Host: h.URL})
	if err != nil {
		t.Fatal(err)
	}
	term := s.term().Spec.Term
	h.leader = h.start()
	if !eventuallyWithin(2*time.Minute, func() bool { spec := s.authority().Spec; return spec.Term > term && spec.Candidate }) {
		t.Fatalf("no leader after term %d has the set a candidate: %+v", term, s.authority().Spec)
	}
	s.applied(s.authority().Spec)
	s.run(map[int]seqBody{1: func(_ seqSlot, rng *rand.Rand) v1alpha1.SetAuthoritySpec {
		old, before := h.leader, s.authority().Spec
		h.leader = h.start()
		s.wait(rng)
		call := old.link.hold(http.MethodPut, "/setauthorities/"+s.set)
		s.relayNode(kc, false)
		var stale v1alpha1.SetAuthority
		if err := json.Unmarshal(receive(s.t, call.held, "write of the old leader"), &stale); err != nil {
			s.t.Fatal(err)
		}
		if stale.Spec.Candidate || stale.Spec.Term != before.Term {
			s.t.Fatalf("the old leader writes %+v, want term %d and no candidate", stale.Spec, before.Term)
		}
		h.signal(s.t, old, syscall.SIGSTOP)
		s.fact("old-leader-stopped", "its write %+v is held", stale.Spec)
		s.candidate(before.Term+1, false)
		s.wait(rng)
		s.relayNode(kc, true)
		s.candidate(before.Term+1, true)
		s.fact("change-completed", "%+v", s.authority().Spec)
		h.signal(s.t, old, syscall.SIGCONT)
		s.fact("old-leader-resumed", "term %d is over", before.Term)
		s.wait(rng)
		call.send <- true
		if code := receive(s.t, call.code, "answer to the old leader's write"); code != http.StatusConflict {
			s.t.Errorf("the old leader's write got %d, want %d", code, http.StatusConflict)
		} else {
			s.fact("queued-write-refused", "the API server answers %d", code)
		}
		h.lost(s.t, old)
		s.applied(s.authority().Spec)
		return s.authority().Spec
	}})
}

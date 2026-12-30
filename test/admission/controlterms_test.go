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

package admission

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// dropPolicy waits up to 30 s, with dry runs, until the binding of the
// policy name denies c's request, then deletes the binding and waits up to
// 30 s until the request is allowed. kube-apiserver loads bindings once a
// second: one deleted before it was loaded may still be loaded after the
// delete and deny for up to a second.
func dropPolicy(t *testing.T, e *env, name string, c *client, method, path string, body any) {
	t.Helper()
	untilDenied(t, c, method, path, body, "binding '"+name+"' denied")
	allowed(t, e.Admin(), http.MethodDelete, "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicybindings/"+name, nil)
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		code, resp := c.Do(t, method, path+"?dryRun=All", body)
		if code >= 200 && code <= 299 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s %s: %d %s, want it allowed within 30 s of deleting %s", method, path, code, resp, name)
		}
	}
}

func controlTerm(term int64) map[string]any {
	return map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "ControlTerm",
		"metadata": map[string]any{"name": "kamailio-0"}, "spec": map[string]any{"term": term}}
}

// A ControlTerm keeps its term and fence ACK through kube-apiserver, and
// its term never goes down. The writers are TestControlTermWriters', so
// this test drops their policy.
func TestControlTermRoundTrip(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	path := objectPath(controlTerm(0))
	mustCreate(t, e.Admin(), controlTerm(0))
	var c v1alpha1.ControlTerm
	fromObject(t, getObject(t, e.Admin(), path), &c)
	if c.Spec.Term != 0 || c.Status != (v1alpha1.ControlTermStatus{}) {
		t.Errorf("read back spec %+v status %+v, want term 0 and no status", c.Spec, c.Status)
	}
	c.Spec.Term = 1
	c.Spec.Recovery = v1alpha1.Recovery{UID: string(c.UID), Term: 0, Nonce: "n-1"}
	dropPolicy(t, e, "controlterms.dra.voip", e.Admin(), http.MethodPut, path, &c)
	allowed(t, e.Admin(), http.MethodPut, path, &c)
	fromObject(t, getObject(t, e.Admin(), path), &c)
	c.Status = v1alpha1.ControlTermStatus{FenceAck: v1alpha1.FenceAck{Term: 1, Incarnation: "tok-1", Time: "2026-12-12T00:00:00Z"},
		Admission: "ClosedUnconfirmed", AdmissionReason: "ctl socket not answering", Incarnation: "tok-2"}
	allowed(t, e.Admin(), http.MethodPut, path+"/status", &c)
	var got v1alpha1.ControlTerm
	fromObject(t, getObject(t, e.Admin(), path), &got)
	if got.Spec != c.Spec || got.Status != c.Status {
		t.Errorf("read back %+v %+v, want %+v %+v", got.Spec, got.Status, c.Spec, c.Status)
	}
	got.Spec.Term = 0
	denied(t, e.Admin(), http.MethodPut, path, &got, "spec.term never goes down")
}

func TestControlTermWriters(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	path := objectPath(controlTerm(0))
	mustCreate(t, e.Admin(), controlTerm(1))
	ctl, admin := ctlClient(e), kubeadmAdmin(e)
	const term = "only voip-controller changes spec.term, and only by adding 1"
	var c v1alpha1.ControlTerm
	fromObject(t, getObject(t, ctl, path), &c)
	c.Spec.Term = 2
	untilDenied(t, admin, http.MethodPut, path, &c, term)
	c.Spec.Term = 3
	denied(t, ctl, http.MethodPut, path, &c, term)
	c.Spec.Term = 2
	allowed(t, ctl, http.MethodPut, path, &c)

	// Only an administrator writes the recovery request; voip-controller
	// raises the term and keeps it.
	const recovery = "only an administrator writes spec.recovery"
	fromObject(t, getObject(t, ctl, path), &c)
	c.Spec.Recovery = v1alpha1.Recovery{UID: string(c.UID), Term: 2, Nonce: "n-1"}
	denied(t, ctl, http.MethodPut, path, &c, recovery)
	denied(t, e.Admin(), http.MethodPut, path, &c, recovery)
	allowed(t, admin, http.MethodPut, path, &c)
	fromObject(t, getObject(t, ctl, path), &c)
	c.Spec.Term = 3
	allowed(t, ctl, http.MethodPut, path, &c)
	fromObject(t, getObject(t, ctl, path), &c)
	c.Spec.Recovery = v1alpha1.Recovery{}
	denied(t, ctl, http.MethodPut, path, &c, recovery)

	fromObject(t, getObject(t, ctl, path), &c)
	c.Status.FenceAck = v1alpha1.FenceAck{Term: 2, Incarnation: "tok-1", Time: "2026-12-12T00:00:00Z"}
	if code, body := ctl.Do(t, http.MethodPut, path+"/status", &c); code != http.StatusForbidden {
		t.Errorf("voip-controller writes a ControlTerm's status: %d %s, want 403", code, body)
	}
	denied(t, admin, http.MethodPut, path+"/status", &c, "only the Kamailio executor writes the status of a ControlTerm")
	// The controller has no list: it reads each term by name.
	if code, body := ctl.Do(t, http.MethodGet, collection("dra.voip/v1alpha1", "ControlTerm", ""), nil); code != http.StatusForbidden {
		t.Errorf("voip-controller lists ControlTerms: %d %s, want 403", code, body)
	}
}

// A ControlTerm goes only while its term is 0, by name or with the rest.
func TestControlTermDelete(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin, ctl := kubeadmAdmin(e), ctlClient(e)
	path := objectPath(controlTerm(0))
	mustCreate(t, e.Admin(), controlTerm(0))
	untilAuthorized(t, ctl, path)
	allowed(t, admin, http.MethodDelete, path+"?dryRun=All", nil)
	var c v1alpha1.ControlTerm
	fromObject(t, getObject(t, ctl, path), &c)
	c.Spec.Term = 1
	allowed(t, ctl, http.MethodPut, path, &c)
	const msg = "a ControlTerm whose term was raised cannot be deleted"
	untilDenied(t, admin, http.MethodDelete, path, nil, msg)
	gc := e.As("system:serviceaccount:kube-system:generic-garbage-collector", []string{"system:masters"}, nil)
	denied(t, gc, http.MethodDelete, path, nil, msg)
	denied(t, admin, http.MethodDelete, collection("dra.voip/v1alpha1", "ControlTerm", ""), nil, msg)
}

// staleTerms runs before once, ahead of its first Update.
type staleTerms struct {
	*kube.ControlTerms
	before func()
}

func (s *staleTerms) Update(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	if s.before != nil {
		s.before()
		s.before = nil
	}
	return s.ControlTerms.Update(ctx, ct)
}

// voip-controller's Fence raises the term through kube-apiserver. A stale
// leader, which read the term before another leader raised it, fails and
// leaves the term to the other one. No executor writes a fenceAck here,
// so Fence then waits until its context ends.
func TestControlTermFence(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	path := objectPath(controlTerm(0))
	mustCreate(t, e.Admin(), controlTerm(4))
	terms, err := kube.NewControlTerms(&rest.Config{Host: e.url, Transport: e.admin.Transport,
		Impersonate: rest.ImpersonationConfig{UserName: ctlUser, Groups: []string{"system:serviceaccounts"}}})
	if err != nil {
		t.Fatal(err)
	}
	ctl := ctlClient(e)
	stale := &staleTerms{ControlTerms: terms, before: func() {
		var c v1alpha1.ControlTerm
		fromObject(t, getObject(t, ctl, path), &c)
		c.Spec.Term = 5
		allowed(t, ctl, http.MethodPut, path, &c)
	}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, err := controller.Fence(ctx, stale, "kamailio-0", log); err == nil || !strings.Contains(err.Error(), "another leader raised the term from 4 to 5") {
		t.Errorf("stale leader: %v, want another leader's term 5", err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, err := controller.Fence(ctx, terms, "kamailio-0", log); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("leader: %v, want the wait for the fenceAck to end with its context", err)
	}
	var c v1alpha1.ControlTerm
	fromObject(t, getObject(t, e.Admin(), path), &c)
	if c.Spec.Term != 6 || c.Status != (v1alpha1.ControlTermStatus{}) {
		t.Errorf("read back term %d, status %+v; want 6 and no status", c.Spec.Term, c.Status)
	}
}

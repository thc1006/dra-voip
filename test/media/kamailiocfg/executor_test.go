//go:build g0a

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
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
)

const testEpoch = "0123456789abcdef0123456789abcdef"

// api is the API of the executor in TestExecutor: one ControlTerm and the
// SetAuthority of set 7; epochs lists set 7's Registrable RelayEpoch.
type api struct {
	term v1alpha1.ControlTerm
	set  v1alpha1.SetAuthority
}

type terms struct{ *api }

func (a terms) Get(context.Context, string) (*v1alpha1.ControlTerm, error) {
	return a.term.DeepCopy(), nil
}

func (a terms) UpdateStatus(_ context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	a.term.Status = ct.Status
	return ct, nil
}

type sets struct{ *api }

func (a sets) Get(context.Context, string) (*v1alpha1.SetAuthority, error) {
	return a.set.DeepCopy(), nil
}

func (a sets) List(context.Context, metav1.ListOptions) (*v1alpha1.SetAuthorityList, error) {
	return &v1alpha1.SetAuthorityList{Items: []v1alpha1.SetAuthority{*a.set.DeepCopy()}}, nil
}

func (a sets) UpdateStatus(_ context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	a.set.Status = sa.Status
	return sa, nil
}

func event(context.Context, string, string) error { return nil }

type epochs struct{}

func (epochs) List(context.Context, metav1.ListOptions) (*v1alpha1.RelayEpochList, error) {
	return &v1alpha1.RelayEpochList{Items: []v1alpha1.RelayEpoch{{
		Spec:   v1alpha1.RelayEpochSpec{SetID: 7, ClaimUID: "claim-1", Epoch: testEpoch},
		Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Registrable"}}}}}, nil
}

// TestExecutor applies a set to g2.cfg in the pinned image over its ctl
// socket, starts a record when there is none and no token, fences it to
// term 1, closes the gate for good once the ControlTerm's term went below
// 1, and closes it when the record is lost while the token remains.
func TestExecutor(t *testing.T) {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Fatal(err)
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("%sexecutor-test-%d", containers.Prefix, os.Getpid())
	// g2.cfg loads its sets and dialogs from PostgreSQL.
	port := (&g2{t: t, rt: rt, name: name}).startDB("")
	g2cfg := bytes.ReplaceAll(kamailio.G2, []byte("@127.0.0.1:5432/"), []byte("@127.0.0.1:"+port+"/"))
	cfg, run := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(cfg, "g2.cfg"), g2cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Remove(context.Background(), name) })
	sip := fmt.Sprintf("udp:127.0.0.1:%d", freePort(t))
	err = rt.Start(t.Context(), containers.Spec{Name: name, Image: kamailiocfg.Image,
		Labels:      map[string]string{"io.dravoip.tool": "executor-test"},
		HostNetwork: true,
		Mounts:      []containers.Mount{{Host: cfg, Container: "/cfg", ReadOnly: true}, {Host: run, Container: "/run/kamailio"}},
		Args:        []string{"-f", "/cfg/g2.cfg", "-l", sip}})
	if err != nil {
		t.Fatal(err)
	}
	if err := g0a.WaitLog(t.Context(), rt, name, "G2-READY", time.Minute); err != nil {
		t.Fatal(err)
	}
	c, err := binrpc.Dial(t.Context(), filepath.Join(run, "kamailio_ctl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	get := func(method string, params ...any) binrpc.Value {
		t.Helper()
		vals, err := c.Call(t.Context(), method, params...)
		if err != nil || len(vals) != 1 {
			t.Fatalf("%s %v: %v, %v", method, params, vals, err)
		}
		if method == "htable.get" {
			return member(t, member(t, vals[0], "item"), "value")
		}
		return member(t, vals[0], "value")
	}

	a := &api{
		term: v1alpha1.ControlTerm{ObjectMeta: metav1.ObjectMeta{Name: "kamailio-0"}, Spec: v1alpha1.ControlTermSpec{Term: 1}},
		set: v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"}, Spec: v1alpha1.SetAuthoritySpec{
			SetID: 7, Member: "udp:127.0.0.1:2223", Revision: 1, Term: 1, ClaimUID: "claim-1", Epoch: testEpoch, Candidate: true}},
	}
	dir := t.TempDir()
	e, err := executor.Open(dir, c, executor.Kube{Term: "kamailio-0", ControlTerms: terms{a}, SetAuthorities: sets{a},
		RelayEpochs: epochs{}, Warn: event, Note: event})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	// A new Kamailio has no token: the executor starts a record that commits
	// to no term, and refuses the set of term 1 until it is fenced.
	if err := e.Apply(t.Context(), 7); err == nil || errors.Is(err, executor.ErrRecordLost) {
		t.Errorf("Apply without a record or a token: %v, want a refusal of term 1", err)
	}
	if r, err := e.Load(); err != nil || r.Term != 0 {
		t.Errorf("record %+v, %v; want a new one", r, err)
	}
	if err := e.Fence(t.Context()); err != nil || a.term.Status.FenceAck.Term != 1 {
		t.Fatalf("Fence: %v, fenceAck %+v; want term 1", err, a.term.Status.FenceAck)
	}

	for _, s := range []struct {
		revision  int64
		candidate bool
		key, list string
	}{{1, true, "1:1:claim-1:" + testEpoch, "7"}, {2, false, "2:0:claim-1:" + testEpoch, ""}} {
		a.set.Spec.Revision, a.set.Spec.Candidate = s.revision, s.candidate
		if err := e.Apply(t.Context(), 7); err != nil {
			t.Fatalf("Apply candidate %t: %v", s.candidate, err)
		}
		if k, l := get("htable.get", "cand", "7"), get("htable.get", "cand", "sets"); k.Str != s.key || l.Str != s.list {
			t.Errorf("candidate %t: cand 7 %+v, sets %+v; want %q and %q", s.candidate, k, l, s.key, s.list)
		}
		if a.set.Status.ReadBack != "Matched" {
			t.Errorf("candidate %t: status %+v", s.candidate, a.set.Status)
		}
	}
	for _, table := range []string{"admb", "adme"} {
		if v := get("htable.get", table, "7"); v.Kind != binrpc.Int || v.Int != 0 {
			t.Errorf("%s 7: %+v, want the int 0", table, v)
		}
	}

	// A ControlTerm term below the committed one closes the gate, which
	// stays closed when the term is back.
	for _, term := range []int64{0, 1} {
		if _, err := c.Call(t.Context(), "pv.shvSet", "auth_ready", "int", 1); err != nil {
			t.Fatal(err)
		}
		a.term.Spec.Term = term
		err := e.Fence(t.Context())
		if v := get("pv.shvGet", "auth_ready"); err == nil || v.Int != 0 || a.term.Status.Admission != "Closed" || a.term.Status.CommittedTerm != 1 {
			t.Errorf("term %d: Fence %v, auth_ready %+v, ControlTerm status %+v; want closed with committed 1", term, err, v, a.term.Status)
		}
	}

	// With its record lost and the token there, the executor closes the gate
	// it finds open.
	boot := get("htable.get", "tok", "boot").Str
	for _, args := range [][]any{{"htable.sets", "tok", "token", boot}, {"pv.shvSet", "auth_ready", "int", 1}} {
		if _, err := c.Call(t.Context(), args[0].(string), args[1:]...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	if err := e.Apply(t.Context(), 7); !errors.Is(err, executor.ErrRecordLost) {
		t.Errorf("Apply without a record: %v, want ErrRecordLost", err)
	}
	if v := get("pv.shvGet", "auth_ready"); v.Int != 0 || a.term.Status.Admission != "Closed" {
		t.Errorf("auth_ready %+v, ControlTerm status %+v; want 0 and Closed", v, a.term.Status)
	}
}

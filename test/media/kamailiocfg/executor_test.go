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
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/containers/containertest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
)

const testEpoch = "0123456789abcdef0123456789abcdef"

// api is the API of the executor in TestExecutor: one ControlTerm and the
// SetAuthority of set 7.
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

// waitRTPEngine waits until rtpengine's RPCs answer: they fault until every
// Kamailio process has started, which is later than G2-READY.
func waitRTPEngine(t *testing.T, c *binrpc.Client) {
	t.Helper()
	var err error
	if !eventually(func() bool {
		_, err = c.Call(t.Context(), "rtpengine.show", "all")
		f, ok := errors.AsType[*binrpc.Fault](err)
		return !ok || f.Message != "Initializing - try later"
	}) {
		t.Fatalf("rtpengine.show all 10 s after G2-READY: %v", err)
	}
}

// TestExecutor applies a set to g2.cfg in the pinned image over its ctl
// socket, starts a record when there is none and no token, fences it to
// term 1, removes the evidence counters of the set's ended relays, closes the
// gate while the record cannot be read, closes it for good once the
// ControlTerm's term went below 1, and closes it when the record is lost while
// the token remains.
func TestExecutor(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("podman"); err != nil {
		t.Fatal(err)
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("%sexecutor-test-%d", containers.Prefix, os.Getpid())
	// g2.cfg loads its sets and dialogs from PostgreSQL.
	// Kamailio loads set 7 from the set database; its member answers pings.
	b := newNGBackend(t, false)
	k := &g2{t: t, rt: rt, name: name}
	port := k.startDB(b.sock(7))
	db := &executor.Postgres{URL: "postgres://kamailio@127.0.0.1:" + port + "/kamailio"}
	cfg, run := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(cfg, "g2.cfg"), kamailio.G2, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { containertest.Remove(t, rt, name) })
	sip := fmt.Sprintf("udp:127.0.0.1:%d", freePort(t))
	err = rt.Start(t.Context(), containers.Spec{Name: name, Image: kamailiocfg.Image,
		Labels:      map[string]string{"io.dravoip.tool": "executor-test"},
		HostNetwork: true,
		AsCaller:    true,
		FollowLogs:  true,
		Mounts:      []containers.Mount{{Host: cfg, Container: "/cfg", ReadOnly: true}, {Host: run, Container: "/run/kamailio"}, listMount(t, uaList)},
		Args:        append(slices.Clone(g2Args), "-l", sip), Env: pgEnv(port)})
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
	waitRTPEngine(t, c)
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

	relay := func(claim string) v1alpha1.SetAuthority {
		return v1alpha1.SetAuthority{Spec: v1alpha1.SetAuthoritySpec{SetID: 7, ClaimUID: claim, Epoch: testEpoch}}
	}
	a := &api{
		term: v1alpha1.ControlTerm{ObjectMeta: metav1.ObjectMeta{Name: "kamailio-0"}},
		set: v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"}, Spec: v1alpha1.SetAuthoritySpec{
			SetID: 7, Member: "udp:" + b.addr, Revision: 1, Term: 1, ClaimUID: "claim-1", Epoch: testEpoch, Available: true, Candidate: true}},
	}
	dir := t.TempDir()
	kube := executor.Kube{Term: "kamailio-0", ControlTerms: terms{a}, SetAuthorities: sets{a},
		RelayEpochs:        registrable(relay("claim-1"), relay("claim-2")),
		EndpointOwnerships: owned("127.0.0.1", authorities{a.set}), Warn: event, Note: event}
	e, err := executor.Open(dir, c, db, kube)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	// A new Kamailio has no token: the executor starts a record that commits
	// to no term, and refuses the set of term 1 until the leader raises the
	// term from 0 and it is fenced.
	if err := e.Apply(t.Context(), 7); err == nil || errors.Is(err, executor.ErrRecordLost) {
		t.Errorf("Apply without a record or a token: %v, want a refusal of term 1", err)
	}
	if r, err := e.Load(); err != nil || r.Term != 0 {
		t.Errorf("record %+v, %v; want a new one", r, err)
	}
	if err := e.Fence(t.Context()); err == nil {
		t.Error("Fence at term 0, the new record's")
	}
	a.term.Spec.Term = 1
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

	dropsEvidence(t, c, func() error {
		a.set.Spec.Revision, a.set.Spec.ClaimUID, a.set.Spec.Candidate = 3, "claim-2", true
		return e.Apply(t.Context(), 7)
	})

	// A record that cannot be read closes the open gate, and the next executor
	// opens it.
	if err := e.Reopen(t.Context()); err != nil || get("pv.shvGet", "auth_ready").Int != 1 {
		t.Fatalf("Reopen: %v, want auth_ready 1", err)
	}
	file := filepath.Join(dir, "state.json")
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	if err := e.Fence(t.Context()); !errors.Is(err, fs.ErrPermission) || get("pv.shvGet", "auth_ready").Int != 0 {
		t.Errorf("Fence with the record unreadable: %v, want the read error and auth_ready 0", err)
	}
	if v, err := c.Call(t.Context(), "htable.get", "tok", "unread"); err != nil || !strings.Contains(fmt.Sprint(v), "open:1:") {
		t.Errorf("tok unread %+v, %v; want it open at term 1", v, err)
	}
	if err := errors.Join(e.Close(), os.Chmod(file, 0o600)); err != nil {
		t.Fatal(err)
	}
	if e, err = executor.Open(dir, c, db, kube); err != nil {
		t.Fatal(err)
	}
	if err := e.Reopen(t.Context()); err != nil || get("pv.shvGet", "auth_ready").Int != 1 {
		t.Errorf("Reopen by the next executor: %v, want auth_ready 1", err)
	}
	if v, err := c.Call(t.Context(), "htable.get", "tok", "unread"); err == nil {
		t.Errorf("tok unread %+v once open, want none", v)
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
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := e.Apply(t.Context(), 7); !errors.Is(err, executor.ErrRecordLost) {
		t.Errorf("Apply without a record: %v, want ErrRecordLost", err)
	}
	if v := get("pv.shvGet", "auth_ready"); v.Int != 0 || a.term.Status.Admission != "Closed" {
		t.Errorf("auth_ready %+v, ControlTerm status %+v; want 0 and Closed", v, a.term.Status)
	}
}

// dropsEvidence checks the evidence counters in Kamailio around apply,
// which makes claim-2 the candidate of set 7 after claim-1.
func dropsEvidence(t *testing.T, c *binrpc.Client, apply func() error) {
	t.Helper()
	counters := func() map[string]int {
		got := map[string]int{}
		for _, table := range []string{"evo", "evt"} {
			slots, err := c.Call(t.Context(), "htable.dump", table)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range dump(t, slots) {
				// Kamailio writes evt's now itself, each second.
				if k == "now" {
					continue
				}
				if v.Kind != binrpc.Int {
					t.Fatalf("%s %s: %+v, want an int", table, k, v)
				}
				got[table+" "+k] = int(v.Int)
			}
		}
		return got
	}
	ended, next := "7:claim-1:"+testEpoch, "7:claim-2:"+testEpoch
	if got, want := counters(), map[string]int{"evo " + ended: 0, "evt " + ended + ":b": 0, "evt " + ended + ":r": 0}; !maps.Equal(got, want) {
		t.Fatalf("counters %v, want %v", got, want)
	}
	// claim-0 owes evidence of one call. partial has a count without times.
	// Set 77 is another set.
	owes, partial, other := "7:claim-0:"+testEpoch, "7:claim-9:"+testEpoch, "77:claim-0:"+testEpoch
	want := map[string]int{"evo " + owes: 1, "evt " + owes + ":b": 5, "evt " + owes + ":r": 6,
		"evo " + other: 0, "evt " + other + ":b": 0, "evt " + other + ":r": 0}
	set := maps.Clone(want)
	set["evo "+partial] = 0
	for k, v := range set {
		table, key, _ := strings.Cut(k, " ")
		if _, err := c.Call(t.Context(), "htable.seti", table, key, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	want["evo "+next], want["evt "+next+":b"], want["evt "+next+":r"] = 0, 0, 0
	if got := counters(); !maps.Equal(got, want) {
		t.Errorf("counters %v, want %v", got, want)
	}
}

// TestExecutorRestart restarts Kamailio under the executor. Initial INVITEs
// get 503 Not Ready until the executor is fenced in the new incarnation,
// has applied the set again and read it back, and has set auth_ready to 1.
// It then recovers the executor from a lost record, which flushes cand.
func TestExecutorRestart(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("podman"); err != nil {
		t.Fatal(err)
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	k := &g2{t: t, rt: rt, sip: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), freePort(t)),
		name: fmt.Sprintf("%sexecutor-restart-%d", containers.Prefix, os.Getpid())}
	// The executor writes set 7 to the empty set database.
	port := k.startDB("")
	db := &executor.Postgres{URL: "postgres://kamailio@127.0.0.1:" + port + "/kamailio"}
	cfg, run, dir := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(cfg, "g2.cfg"), kamailio.G2, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { containertest.Remove(t, rt, k.name) })
	k.spec = containers.Spec{Name: k.name, Image: kamailiocfg.Image, HostNetwork: true, AsCaller: true, FollowLogs: true,
		Labels: map[string]string{"io.dravoip.tool": "executor-test"},
		Mounts: []containers.Mount{{Host: cfg, Container: "/cfg", ReadOnly: true}, {Host: run, Container: "/run/kamailio"}, listMount(t, uaList)},
		Args:   append(slices.Clone(g2Args), "-l", "udp:"+k.sip.String()), Env: pgEnv(port)}
	a := &api{
		term: v1alpha1.ControlTerm{ObjectMeta: metav1.ObjectMeta{Name: "kamailio-0"}},
		set: v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"}, Spec: v1alpha1.SetAuthoritySpec{
			SetID: 7, Member: "udp:127.0.0.1:2223", Revision: 1, Term: 1, ClaimUID: "claim-1", Epoch: testEpoch}},
	}

	var tokens []string
	for i := range 2 {
		if i == 0 {
			k.start()
		} else {
			k.restart()
		}
		ready := time.Now()
		c, err := binrpc.Dial(t.Context(), filepath.Join(run, "kamailio_ctl"))
		if err != nil {
			t.Fatal(err)
		}
		e, err := executor.Open(dir, c, db, executor.Kube{Term: "kamailio-0", ControlTerms: terms{a}, SetAuthorities: sets{a},
			RelayEpochs:        registrable(v1alpha1.SetAuthority{Spec: v1alpha1.SetAuthoritySpec{SetID: 7, ClaimUID: "claim-1", Epoch: testEpoch}}),
			EndpointOwnerships: owned("127.0.0.1", authorities{a.set}), Warn: event, Note: event})
		if err != nil {
			t.Fatal(err)
		}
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

		notReady(k, fmt.Sprintf("restart-%d-a", i))
		// The fenceAck of the last incarnation does not open this one.
		if err := e.Reopen(t.Context()); err == nil || get("pv.shvGet", "auth_ready").Int != 0 {
			t.Errorf("start %d: Reopen before the fence: %v; want Kamailio closed", i, err)
		}
		// A new record waits for the leader to raise the term.
		if i == 0 {
			if err := e.Fence(t.Context()); err == nil {
				t.Error("Fence at term 0, the new record's")
			}
			a.term.Spec.Term = 1
		}
		if err := e.Fence(t.Context()); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		notReady(k, fmt.Sprintf("restart-%d-f", i))
		// The first start needs a reload of the empty set database, which
		// Kamailio refuses within 10 s of its start; the executor's caller
		// tries again each second.
		err = e.Reopen(t.Context())
		for range 12 {
			if err == nil {
				break
			}
			time.Sleep(time.Second) //nolint:forbidigo // retry interval
			err = e.Reopen(t.Context())
		}
		if err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		t.Logf("start %d: the executor opened Kamailio %v after G2-READY", i, time.Since(ready))
		tok := get("htable.get", "tok", "token").Str
		if key := get("htable.get", "cand", "7").Str; key != "1:0:claim-1:"+testEpoch || get("pv.shvGet", "auth_ready").Int != 1 ||
			slices.Contains(tokens, tok) || a.term.Status.FenceAck.Incarnation != tok || a.set.Status.Incarnation != tok {
			t.Errorf("start %d: cand 7 %q, token %q after %q, ControlTerm status %+v; want set 7 applied, open, a new token", i, key, tok, tokens, a.term.Status)
		}
		// Set 7 is no candidate, so the route gets past the gate to no relay.
		if raw, _ := k.invite(fmt.Sprintf("restart-%d-b", i), "callee"); !bytes.HasPrefix(raw, []byte("SIP/2.0 503 No Relay")) {
			t.Errorf("start %d: INVITE after Reopen: %q, want 503 No Relay", i, raw)
		}
		if i == 1 {
			removesRow(k, e, a)
		}
		// Set 7 has no relay, so its member stays disabled, also after a restart.
		if n, err := c.Call(t.Context(), "rtpengine.show", "all"); err != nil || len(n) != 1 || member(t, n[0], "disabled").Int != 1 {
			t.Errorf("start %d: rtpengine.show all %+v, %v; want the member of set 7 disabled", i, n, err)
		}
		tokens = append(tokens, tok)
		if i == 1 {
			recoverLost(k, e, c, a, dir)
		}
		if err := errors.Join(e.Close(), c.Close()); err != nil {
			t.Fatal(err)
		}
	}
}

// notReady fails the test unless an initial INVITE gets 503 Not Ready.
func notReady(k *g2, callID string) {
	k.t.Helper()
	if raw, _ := k.invite(callID, "callee"); !bytes.HasPrefix(raw, []byte("SIP/2.0 503 Not Ready")) {
		k.t.Errorf("INVITE %s: %q, want 503 Not Ready", callID, raw)
	}
}

// removesRow gives set 9 a row that no SetAuthority names, which the second
// step of e removes from the set database and from Kamailio.
func removesRow(k *g2, e *executor.Executor, a *api) {
	k.t.Helper()
	k.psql("kamailio", "INSERT INTO rtpengine (setid, url) VALUES (9, 'udp:127.0.0.1:2224')")
	// Kamailio refuses a reload within 10 s of its start.
	for range 14 {
		_ = e.Reenable(k.t.Context(), []v1alpha1.SetAuthority{*a.set.DeepCopy()})
		time.Sleep(time.Second) //nolint:forbidigo // the executor's tick
	}
	if rows := k.psql("kamailio", "SELECT setid, url, disabled FROM rtpengine"); rows != "7|"+a.set.Spec.Member+"|1" {
		k.t.Errorf("set database %q, want set 7's row alone", rows)
	}
}

// recoverLost loses the record of e and recovers it at term 2. Kamailio
// stays closed until Reopen.
func recoverLost(k *g2, e *executor.Executor, c *binrpc.Client, a *api, dir string) {
	t := k.t
	t.Helper()
	if err := os.Remove(filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	if err := e.Apply(t.Context(), 7); !errors.Is(err, executor.ErrRecordLost) {
		t.Fatalf("Apply without a record: %v", err)
	}
	a.term.Spec.Recovery = v1alpha1.Recovery{Term: 1, Nonce: "n-1"}
	if err := e.Recover(t.Context()); err == nil {
		t.Error("Recover at the request's term 1")
	}
	a.term.Spec.Term = 2
	if err := e.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call(t.Context(), "htable.get", "cand", "7"); err == nil {
		t.Error("cand 7 after the recovery's flush")
	}
	notReady(k, "recover-a")
	a.set.Spec.Term, a.set.Spec.Revision = 2, 3
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	notReady(k, "recover-f")
	if err := e.Reopen(t.Context()); err != nil {
		t.Fatal(err)
	}
	vals, err := c.Call(t.Context(), "htable.get", "cand", "7")
	if err != nil || a.term.Status.Admission != "Open" || len(vals) != 1 || member(t, member(t, vals[0], "item"), "value").Str != "3:0:claim-1:"+testEpoch {
		t.Errorf("cand 7 %v, %v, ControlTerm status %+v; want revision 3 applied and open", vals, err, a.term.Status)
	}
}

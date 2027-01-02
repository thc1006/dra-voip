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

package executor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// A relay that is registered and drained without ever being a candidate
// gets evidence that it had no call.
func TestRegisterNeverCandidate(t *testing.T) {
	e, ctl, api := applier(t)
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if k := api.epochs[0].Status.Kamailio; !k.Registered || k.Token != "tok-1" {
		t.Fatalf("status.kamailio %+v, want registered under tok-1", k)
	}
	api.lists, ctl.calls = 0, nil
	if err := e.Register(t.Context(), []v1alpha1.SetAuthority{*api.set}); err != nil || api.lists != 0 || len(ctl.calls) != 0 {
		t.Errorf("once registered: %v, %d lists of RelayEpochs, calls %q; want none", err, api.lists, ctl.calls)
	}

	api.epochs[0].Status.Node = v1alpha1.RelayNodeStatus{Phase: "Ended", EvidenceRequest: nonce}
	api.set.Spec.Available = false
	api.set.Spec.Revision++
	ctl.tables["evt"]["now"] = "1000000000000:1765560000"
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	ev := api.epochs[0].Status.Kamailio.Evidence
	ev.ReadTime = ""
	if want := (v1alpha1.CleaningEvidence{Nonce: nonce, FirstToken: "tok-1", TokenStable: true, OutOfCandidates: true}); ev != want {
		t.Errorf("evidence %+v, want %+v", ev, want)
	}
}

// A tuple that may have had calls before its token was written, or whose
// relay no longer registers, is never registered.
func TestRegisterNot(t *testing.T) {
	for name, edit := range map[string]func(*Executor, *fakeCtl, *fakeAPI){
		"a record without the mark": func(e *Executor, _ *fakeCtl, _ *fakeAPI) {
			if err := e.Apply(t.Context(), 7); err != nil {
				t.Fatal(err)
			}
			r, err := e.Load()
			if err != nil {
				t.Fatal(err)
			}
			a := r.Sets[7]
			a.Unregistered = false
			r.Sets[7] = a
			store(t, e, r)
		},
		"not applied in this incarnation": func(e *Executor, _ *fakeCtl, a *fakeAPI) {
			if err := e.Apply(t.Context(), 7); err != nil {
				t.Fatal(err)
			}
			r, err := e.Load()
			if err != nil {
				t.Fatal(err)
			}
			s := r.Sets[7]
			s.Pending = true
			r.Sets[7] = s
			store(t, e, r)
			delete(a.sets, "set-7")
		},
		"ControlTerm behind the record": func(e *Executor, _ *fakeCtl, _ *fakeAPI) {
			if err := e.Apply(t.Context(), 7); err != nil {
				t.Fatal(err)
			}
			r, err := e.Load()
			if err != nil {
				t.Fatal(err)
			}
			r.TermBehind, r.BehindTerm = true, 2
			store(t, e, r)
		},
		"no record of an acknowledged set": func(_ *Executor, _ *fakeCtl, a *fakeAPI) { a.set.Status.Term = 2 },
		"Serving":                          func(_ *Executor, _ *fakeCtl, a *fakeAPI) { a.epochs[0].Status.Node.Phase = "Serving" },
		"evidence request":                 func(_ *Executor, _ *fakeCtl, a *fakeAPI) { a.epochs[0].Status.Node.EvidenceRequest = nonce },
		"another node's block":             func(_ *Executor, _ *fakeCtl, a *fakeAPI) { a.epochs[0].Spec.Node = "worker-b" },
		"another epoch":                    func(_ *Executor, _ *fakeCtl, a *fakeAPI) { a.epochs[0].Spec.Epoch = "f" + epoch[1:] },
		"evidence keys not written":        func(_ *Executor, c *fakeCtl, _ *fakeAPI) { failOn(c, "htable.seti evo", errDB) },
		"Kamailio restarted meanwhile": func(_ *Executor, c *fakeCtl, _ *fakeAPI) {
			onCall(c, "htable.seti evo", func() { clear(c.tables["tok"]) })
		},
	} {
		e, ctl, api := applier(t)
		edit(e, ctl, api)
		_ = e.Apply(t.Context(), 7)
		_ = e.Register(t.Context(), []v1alpha1.SetAuthority{*api.set})
		if k := api.epochs[0].Status.Kamailio; k.Registered || k.Token != "" {
			t.Errorf("%s: status.kamailio %+v, want it not registered", name, k)
		}
	}
}

// After its start the executor marks a relay whose set may have been a
// candidate, also one that drains or has ended, and no other.
func TestMark(t *testing.T) {
	tuple := `{"setID":7,"claimUID":"claim-1","epoch":"` + epoch + `"}`
	maybe := Applied{Term: 3, Revision: 4, Content: tuple}
	never := Applied{Term: 3, Revision: 4, Content: tuple, Unregistered: true}
	for _, c := range []struct {
		name  string
		set   Applied // the record's
		acked int64
		phase string
		epoch string // the RelayEpoch's, if not the set's
		token string
		past  string // the record's Past of the set
		gone  bool   // the SetAuthority
		want  bool
	}{
		{name: "maybe a candidate, Registrable", set: maybe, acked: 4, phase: "Registrable", want: true},
		{name: "maybe a candidate, Draining", set: maybe, acked: 4, phase: "Draining", want: true},
		{name: "maybe a candidate, DrainComplete", set: maybe, acked: 4, phase: "DrainComplete", want: true},
		{name: "no record", acked: 4, phase: "Draining", want: true},
		{name: "a later revision on another node", set: never, acked: 5, phase: "Draining", want: true},
		{name: "never a candidate", set: never, acked: 4, phase: "Draining"},
		{name: "the record of the set's last relay", set: Applied{Term: 3, Revision: 4, Content: `{"setID":7,"claimUID":"claim-0"}`}, acked: 4, phase: "Draining"},
		{name: "never a candidate, by the record of another SetAuthority", set: Applied{UID: "uid-0", Term: 3, Revision: 4, Content: tuple, Unregistered: true},
			acked: 4, phase: "Draining", want: true},
		{name: "never a candidate, by the record of this SetAuthority", set: Applied{UID: "uid-1", Term: 3, Revision: 4, Content: tuple, Unregistered: true},
			acked: 4, phase: "Draining"},
		{name: "never acknowledged", phase: "Draining"},
		{name: "never acknowledged, the relay of a removed set", phase: "Draining", past: "claim-1:" + epoch, want: true},
		{name: "never acknowledged, another relay of a removed set", phase: "Draining", past: "claim-0:" + epoch},
		{name: "maybe a candidate, its SetAuthority gone", set: maybe, phase: "Draining", gone: true, want: true},
		{name: "never a candidate, its SetAuthority gone", set: never, phase: "Draining", gone: true},
		{name: "another epoch, its SetAuthority gone", set: maybe, phase: "Draining", epoch: "f" + epoch[1:], gone: true},
		{name: "the relay of a removed set, its SetAuthority gone", phase: "Draining", past: "claim-1:" + epoch, gone: true, want: true},
		{name: "another relay of a removed set, its SetAuthority gone", phase: "Draining", past: "claim-0:" + epoch, gone: true},
		{name: "no record and no SetAuthority", phase: "Draining", gone: true},
		{name: "registered", set: maybe, acked: 4, phase: "Draining", token: "tok-1"},
		{name: "another epoch", set: maybe, acked: 4, phase: "Draining", epoch: "f" + epoch[1:]},
		{name: "Serving", set: maybe, acked: 4, phase: "Serving"},
		{name: "Ended", set: maybe, acked: 4, phase: "Ended", want: true},
		{name: "Quarantined", set: maybe, acked: 4, phase: "Quarantined"},
	} {
		e, _, api := applier(t)
		r := Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1"}
		if c.set.Content != "" {
			r.Sets = map[int32]Applied{7: c.set}
		}
		if c.past != "" {
			r.Past = map[int32]string{7: c.past}
		}
		store(t, e, r)
		api.set.UID = "uid-1"
		if c.acked != 0 {
			api.set.Status.Term, api.set.Status.Revision = 3, c.acked
		}
		sets := []v1alpha1.SetAuthority{*api.set}
		if c.gone {
			sets = nil
		}
		re := &api.epochs[0]
		if c.epoch != "" {
			re.Spec.Epoch = c.epoch
		}
		re.Status.Node.Phase, re.Status.Kamailio.Registered, re.Status.Kamailio.Token = c.phase, c.token != "", c.token
		if err := e.Mark(t.Context(), sets, true); err != nil || api.epochs[0].Status.Kamailio.Candidate != c.want {
			t.Errorf("%s: %v, status.kamailio %+v; want marked: %t", c.name, err, api.epochs[0].Status.Kamailio, c.want)
		}
	}
}

// oneFails fails each status write of the RelayEpoch name.
type oneFails struct {
	fakeEpochs
	name string
	err  error
}

func (f oneFails) UpdateStatus(ctx context.Context, re *v1alpha1.RelayEpoch) (*v1alpha1.RelayEpoch, error) {
	if re.Name == f.name {
		return nil, f.err
	}
	return f.fakeEpochs.UpdateStatus(ctx, re)
}

// After an error the marks are tried again, and once done, no more. A write
// that fails does not stop the others.
func TestMarkRetried(t *testing.T) {
	down := errors.New("etcdserver: request timed out")
	for _, list := range []bool{true, false} {
		e, _, api := applier(t)
		api.set.Status.Term, api.epochs[0].Status.Node.Phase = 2, "Draining"
		other := api.epochs[0]
		other.Name = "re-0"
		api.epochs = []v1alpha1.RelayEpoch{other, api.epochs[0]}
		sets := []v1alpha1.SetAuthority{*api.set}
		if list {
			api.listErr = down
		} else {
			e.kube.RelayEpochs = oneFails{fakeEpochs{api}, "re-0", down}
		}
		if err := e.Mark(t.Context(), sets, true); !errors.Is(err, down) || api.epochs[1].Status.Kamailio.Candidate == list || e.marked {
			t.Errorf("list fails %t: %v, status.kamailio %+v, done %t; want %v, marked: %t, not done", list, err, api.epochs[1].Status.Kamailio, e.marked, down, !list)
		}
		api.listErr, e.kube.RelayEpochs = nil, fakeEpochs{api}
		if err := e.reconcile(t.Context()); err != nil || !api.epochs[0].Status.Kamailio.Candidate || !api.epochs[1].Status.Kamailio.Candidate {
			t.Errorf("list fails %t: then %v, RelayEpochs %+v; want both marked", list, err, api.epochs)
		}
		api.lists = 0
		if err := e.Mark(t.Context(), sets, true); err != nil || api.lists != 0 {
			t.Errorf("once done: %v, %d lists of RelayEpochs, want none", err, api.lists)
		}
	}
}

// A relay that its set left before the marks were made is marked too.
func TestMarkNextRelay(t *testing.T) {
	e, _, api := applier(t)
	api.set.Status.Term, api.set.Spec.Candidate = 2, true
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Its mark is still to be made.
	api.epochs[0].Status.Kamailio, api.epochs[0].Status.Node.Phase = v1alpha1.RelayKamailioStatus{}, "Draining"
	e.marked = false
	api.set.Spec.ClaimUID, api.set.Spec.Epoch, api.set.Spec.Candidate = "claim-2", "f"+epoch[1:], false
	api.set.Spec.Revision++
	if err := e.reconcile(t.Context()); err != nil || !api.epochs[0].Status.Kamailio.Candidate {
		t.Errorf("%v, status.kamailio %+v; want it marked", err, api.epochs[0].Status.Kamailio)
	}
}

// A tick marks a relay of the record whose RelayEpoch has neither a
// registration nor a mark, also when the marks were made before, and the next
// one answers its node.
func TestEvidenceMarks(t *testing.T) {
	for _, c := range []struct {
		phase        string
		unregistered bool
		want         bool
	}{
		{phase: "Registrable", want: true},
		{phase: "Ended", want: true},
		{phase: "Ended", unregistered: true},
		{phase: "Serving"},
	} {
		e, _, api := applier(t)
		api.set.Spec.Candidate = true
		if err := e.reconcile(t.Context()); err != nil || !e.marked {
			t.Fatalf("%+v: %v, marks made %t", c, err, e.marked)
		}
		if c.unregistered {
			r, err := e.Load()
			if err != nil {
				t.Fatal(err)
			}
			a := r.Sets[7]
			a.Unregistered = true
			r.Sets[7] = a
			store(t, e, r)
		}
		api.epochs[0].Status = v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: c.phase, EvidenceRequest: "n-1"}}
		k := &api.epochs[0].Status.Kamailio
		if err := e.reconcile(t.Context()); err != nil || k.Candidate != c.want || (k.Evidence.Nonce == "") != c.want {
			t.Errorf("%+v: %v, status.kamailio %+v; want marked: %t, and answered if not", c, err, k, c.want)
		}
		if err := e.reconcile(t.Context()); err != nil || k.Evidence.Nonce != "n-1" || !k.Evidence.Untrusted {
			t.Errorf("%+v: next tick: %v, evidence %+v; want n-1 answered as untrusted", c, err, k.Evidence)
		}
	}
}

// A mark that is not written is an error, and is tried again.
func TestEvidenceMarkFails(t *testing.T) {
	e, _, api := applier(t)
	api.set.Spec.Candidate = true
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	api.epochs[0].Status.Kamailio = v1alpha1.RelayKamailioStatus{}
	api.epochErr = errors.New("etcdserver: request timed out")
	if err := e.reconcile(t.Context()); !errors.Is(err, api.epochErr) {
		t.Errorf("reconcile = %v, want %v", err, api.epochErr)
	}
	api.epochErr = nil
	if err := e.reconcile(t.Context()); err != nil || !api.epochs[0].Status.Kamailio.Candidate {
		t.Errorf("next tick: %v, status.kamailio %+v; want it marked", err, api.epochs[0].Status.Kamailio)
	}
}

// The relays of the record are marked before a set's next relay or a
// recovery takes the place in Past.
func TestMarkPastFirst(t *testing.T) {
	for name, start := range map[string]func(*fakeAPI, *Record){
		"next relay": func(api *fakeAPI, _ *Record) {
			api.set.Spec.ClaimUID, api.set.Spec.Revision = "claim-2", 5
		},
		"recovery": func(api *fakeAPI, r *Record) {
			r.TermBehind, r.BehindTerm = true, 2
			api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
		},
	} {
		e, _, api := applier(t)
		tuple := `{"setID":7,"claimUID":"claim-1","epoch":"` + epoch + `"}`
		r := Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Sets: map[int32]Applied{7: {Term: 3, Revision: 4, Content: tuple}},
			Past: map[int32]string{7: "claim-0:" + epoch}}
		api.epochs[0].Status.Node.Phase = "Draining"
		past := api.epochs[0]
		past.Name, past.Spec.ClaimUID = "re-0", "claim-0"
		api.epochs = append(api.epochs, past)
		start(api, &r)
		store(t, e, r)
		_ = e.reconcile(t.Context())
		if a, b := api.epochs[0].Status.Kamailio.Candidate, api.epochs[1].Status.Kamailio.Candidate; !a || !b {
			t.Errorf("%s: the set's relay marked %t, the one in Past %t; want both", name, a, b)
		}
		if r, err := e.Load(); err != nil || r.Past[7] != "claim-1:"+epoch {
			t.Errorf("%s: %v, Past %v; want claim-1", name, err, r.Past)
		}
	}
}

// While the mark of the relay in Past fails, the record keeps the relay past
// the set's next ones, or a recovery, until it is marked.
func TestMarkPastKept(t *testing.T) {
	down := errors.New("etcdserver: request timed out")
	for _, recovery := range []bool{false, true} {
		e, _, api := applier(t)
		tuple := `{"setID":7,"claimUID":"claim-1","epoch":"` + epoch + `"}`
		r := Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Sets: map[int32]Applied{7: {Term: 3, Revision: 4, Content: tuple}},
			Past: map[int32]string{7: "claim-0:" + epoch}}
		api.epochs[0].Status.Node.Phase = "Draining"
		past := api.epochs[0]
		past.Name, past.Spec.ClaimUID = "re-0", "claim-0"
		api.epochs = append(api.epochs, past)
		if recovery {
			r.TermBehind, r.BehindTerm = true, 2
			api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
			api.set.Spec.Term = 4
		}
		store(t, e, r)
		e.kube.RelayEpochs = oneFails{fakeEpochs{api}, "re-0", down}
		for _, claim := range []string{"claim-2", "claim-3"} {
			api.set.Spec.ClaimUID = claim
			api.set.Spec.Revision++
			if err := e.reconcile(t.Context()); !errors.Is(err, down) {
				t.Errorf("recovery %t, %s: reconcile = %v, want %v", recovery, claim, err, down)
			}
		}
		r, err := e.Load()
		if err != nil || r.Sets[7].Revision != 6 || api.epochs[1].Status.Kamailio.Candidate {
			t.Fatalf("recovery %t: %v, record %+v, claim-0 marked %t; want revision 6 and no mark", recovery, err, r, api.epochs[1].Status.Kamailio.Candidate)
		}
		// Named again, claim-0 is not one that had no call.
		again := v1alpha1.SetAuthority{Spec: v1alpha1.SetAuthoritySpec{SetID: 7, ClaimUID: "claim-0", Epoch: epoch}}
		if neverCandidate(&again, r) {
			t.Errorf("recovery %t: claim-0 taken for never a candidate by %+v", recovery, r)
		}
		e.kube.RelayEpochs = fakeEpochs{api}
		if err := e.reconcile(t.Context()); err != nil || !api.epochs[1].Status.Kamailio.Candidate {
			t.Errorf("recovery %t: then %v, status.kamailio %+v; want claim-0 marked", recovery, err, api.epochs[1].Status.Kamailio)
		}
	}
}

// The record keeps each relay that left Past until a tick finds its
// RelayEpoch registered, marked, quarantined or gone.
func TestUnmarkedDropped(t *testing.T) {
	down := errors.New("etcdserver: request timed out")
	for _, c := range []struct {
		name   string
		status v1alpha1.RelayEpochStatus
		gone   bool
		fail   func(*fakeAPI)
		keep   bool
	}{
		{name: "registered", status: v1alpha1.RelayEpochStatus{Kamailio: v1alpha1.RelayKamailioStatus{Registered: true}}},
		{name: "marked", status: v1alpha1.RelayEpochStatus{Kamailio: v1alpha1.RelayKamailioStatus{Candidate: true}}},
		{name: "quarantined", status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Quarantined"}}},
		{name: "gone", gone: true},
		{name: "not registrable yet", status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Serving"}}, keep: true},
		{name: "mark fails", status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Ended"}},
			fail: func(api *fakeAPI) { api.epochErr = down }, keep: true},
		{name: "list fails", gone: true, fail: func(api *fakeAPI) { api.listErr = down }, keep: true},
	} {
		e, _, api := applier(t)
		r := Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1"}
		for _, claim := range []string{"claim-a", "claim-0", "claim-b", "claim-b", "claim-1"} {
			r.retire(7)
			r.Sets = map[int32]Applied{7: {Content: `{"setID":7,"claimUID":"` + claim + `","epoch":"` + epoch + `"}`}}
		}
		store(t, e, r)
		for i, claim := range []string{"claim-a", "claim-0"} {
			re := api.epochs[0]
			re.Name, re.Spec.ClaimUID, re.Status = "re-"+claim, claim, v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Serving"}}
			if i == 1 {
				re.Status = c.status
			}
			if i == 0 || !c.gone {
				api.epochs = append(api.epochs, re)
			}
		}
		if c.fail != nil {
			c.fail(api)
		}
		_ = e.Evidence(t.Context())
		want := []string{"claim-a:" + epoch}
		if c.keep {
			want = append(want, "claim-0:"+epoch)
		}
		if r, err := e.Load(); err != nil || !slices.Equal(r.Unmarked, want) || r.Past[7] != "claim-b:"+epoch {
			t.Errorf("%s: %v, Unmarked %q, Past %q; want %q and claim-b", c.name, err, r.Unmarked, r.Past, want)
		}
	}
}

// At a set's next revision with the same relay, the record keeps the relay
// before it.
func TestPastSameRelay(t *testing.T) {
	e, _, api := applier(t)
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	r.Past = map[int32]string{7: "claim-0:" + epoch}
	store(t, e, r)
	api.set.Spec.Revision++
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r, err = e.Load(); err != nil || r.Sets[7].Revision != api.set.Spec.Revision || r.Past[7] != "claim-0:"+epoch {
		t.Errorf("%v, record %+v; want claim-0 in Past", err, r)
	}
}

// While the SetAuthorities cannot be read, the relays of the record are marked,
// and the others after that. While the ControlTerm is behind the record, the
// others are marked too, except one that was never a candidate.
func TestMarkRecordFirst(t *testing.T) {
	for name, c := range map[string]struct {
		fail, mend func(*fakeAPI)
		listed     bool
	}{
		"no list": {
			fail: func(api *fakeAPI) { api.setsErr = errors.New("not found") },
			mend: func(api *fakeAPI) { api.setsErr = nil },
		},
		"behind": {
			fail: func(api *fakeAPI) { api.term.Spec.Term = 2 },
			mend: func(api *fakeAPI) {
				api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
			},
			listed: true,
		},
	} {
		e, _, api := applier(t)
		tuple := `{"setID":7,"claimUID":"claim-1","epoch":"` + epoch + `"}`
		store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Sets: map[int32]Applied{7: {Term: 3, Revision: 4, Content: tuple}}})
		api.epochs[0].Status.Node.Phase = "Draining"
		// Of a set that the record does not have.
		other, set8 := api.epochs[0], *api.set
		other.Name, other.Spec.SetID = "re-8", 8
		set8.Name, set8.Spec.SetID, set8.Status.Term = "set-8", 8, 2
		never, set9 := other, set8
		never.Name, never.Spec.SetID, never.Spec.ClaimUID = "re-9", 9, "claim-9"
		set9.Name, set9.Spec.SetID, set9.Spec.ClaimUID, set9.Status.Term = "set-9", 9, "claim-9", 0
		api.epochs, api.sets["set-8"], api.sets["set-9"] = append(api.epochs, other, never), &set8, &set9
		c.fail(api)
		_ = e.reconcile(t.Context())
		if a, b := api.epochs[0].Status.Kamailio.Candidate, api.epochs[1].Status.Kamailio.Candidate; !a || b != c.listed || e.marked {
			t.Errorf("%s: the record's relay marked %t, the other %t, done %t; want true, %t, false", name, a, b, e.marked, c.listed)
		}
		c.mend(api)
		for range 2 {
			_ = e.reconcile(t.Context())
		}
		if !api.epochs[1].Status.Kamailio.Candidate || !e.marked {
			t.Errorf("%s: then the other marked %t, done %t; want both", name, api.epochs[1].Status.Kamailio.Candidate, e.marked)
		}
		if api.epochs[2].Status.Kamailio.Candidate {
			t.Errorf("%s: the relay that was never a candidate is marked", name)
		}
	}
}

// Mark waits while the record is lost.
func TestMarkWaits(t *testing.T) {
	e, _, api := applier(t)
	api.set.Status.Term, api.epochs[0].Status.Node.Phase = 3, "Draining"
	sets := []v1alpha1.SetAuthority{*api.set}
	store(t, e, Record{Lost: true, LostTerm: 3, TermUID: "uid-1"})
	if err := e.Mark(t.Context(), sets, true); err != nil || api.lists != 0 {
		t.Errorf("%v, %d lists of RelayEpochs, want none", err, api.lists)
	}
	store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1"})
	if err := e.Mark(t.Context(), sets, true); err != nil || !api.epochs[0].Status.Kamailio.Candidate {
		t.Errorf("then %v, status.kamailio %+v; want it marked", err, api.epochs[0].Status.Kamailio)
	}
}

// While the record is lost, the relays that drain are marked without their
// SetAuthority, with evidence counters or not. A mark that fails is tried again
// after the recovery, or after a restart of Kamailio.
func TestMarkLost(t *testing.T) {
	down := errors.New("etcdserver: request timed out")
	for name, c := range map[string]struct{ fails, restart bool }{"marked": {}, "fails, recovery": {fails: true}, "fails, restart": {true, true}} {
		e, ctl, api := applier(t)
		api.set.Status.Term, api.set.Spec.Candidate = 2, true
		if err := e.reconcile(t.Context()); err != nil || ctl.tables["cand"]["sets"] != "7" {
			t.Fatalf("reconcile = %v, cand sets %q; want set 7 a candidate", err, ctl.tables["cand"]["sets"])
		}
		api.epochs[0].Status = v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Draining"}}
		other := api.epochs[0]
		other.Name, other.Spec.ClaimUID = "re-0", "claim-0"
		api.epochs = append(api.epochs, other)
		delete(api.sets, "set-7")
		// Of another set, after set 7's in the table.
		evidence(ctl, "8:claim-9:"+epoch, 0)
		lose(t, e)
		if c.fails {
			e.kube.RelayEpochs = oneFails{fakeEpochs{api}, "re-1", down}
		}
		if err := e.reconcile(t.Context()); !errors.Is(err, ErrRecordLost) || api.epochs[0].Status.Kamailio.Candidate == c.fails || !api.epochs[1].Status.Kamailio.Candidate {
			t.Errorf("%s: reconcile = %v, RelayEpochs %+v; want the record lost, the first marked: %t, the other marked", name, err, api.epochs, !c.fails)
		}
		api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
		if c.restart {
			restart(ctl)
		} else if err := e.Recover(t.Context()); err != nil {
			t.Fatal(err)
		}
		e.kube.RelayEpochs = fakeEpochs{api}
		_ = e.reconcile(t.Context())
		if a, b := api.epochs[0].Status.Kamailio.Candidate, api.epochs[1].Status.Kamailio.Candidate; !a || !b {
			t.Errorf("%s: then the candidate marked %t, the other relay %t; want both", name, a, b)
		}
	}
}

// While the SetAuthorities cannot be listed, a loss still marks the relays
// that Kamailio has, and a node's evidence request is answered.
func TestEvidenceNoSets(t *testing.T) {
	for _, lost := range []bool{true, false} {
		e, ctl, api := applier(t)
		evidence(ctl, "7:claim-1:"+epoch, 0)
		ctl.tables["evt"]["now"] = "1000000000000:1765560000"
		re := &api.epochs[0].Status
		if lost {
			lose(t, e)
			re.Node.Phase = "Draining"
		} else {
			re.Node.EvidenceRequest, re.Kamailio.Registered, re.Kamailio.Token = nonce, true, "tok-1"
		}
		api.setsErr = errors.New("etcdserver: request timed out")
		if err := e.reconcile(t.Context()); !errors.Is(err, api.setsErr) || errors.Is(err, ErrRecordLost) != lost {
			t.Errorf("record lost %t: reconcile = %v, want %v and the record lost: %t", lost, err, api.setsErr, lost)
		}
		if k := re.Kamailio; k.Candidate != lost || (k.Evidence.Nonce == nonce) == lost {
			t.Errorf("record lost %t: status.kamailio %+v; want it marked: %t, and answered if not", lost, k, lost)
		}
	}
}

// While Kamailio's evidence counters cannot be read, a recovery waits, so that
// no relay is left out.
func TestMarkLostUnread(t *testing.T) {
	e, ctl, api := applier(t)
	evidence(ctl, "7:claim-1:"+epoch, 0)
	api.epochs[0].Status.Node.Phase = "Draining"
	delete(api.sets, "set-7")
	lose(t, e)
	unread := errors.New("ctl: i/o timeout")
	ctl.fail["htable.dump"] = unread
	if err := e.reconcile(t.Context()); !errors.Is(err, unread) || ctl.shv["auth_ready"] != 0 {
		t.Errorf("reconcile = %v, auth_ready %d; want %v and Kamailio closed", err, ctl.shv["auth_ready"], unread)
	}
	delete(ctl.fail, "htable.dump")
	if err := e.reconcile(t.Context()); !errors.Is(err, ErrRecordLost) || !api.epochs[0].Status.Kamailio.Candidate {
		t.Errorf("once read: reconcile = %v, status.kamailio %+v; want the record lost and it marked", err, api.epochs[0].Status.Kamailio)
	}
	api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
	ctl.fail["htable.dump"] = unread
	if err := e.Recover(t.Context()); !errors.Is(err, unread) {
		t.Errorf("Recover = %v, want %v", err, unread)
	}
}

// While the evidence counters cannot be read, a loss still marks the relays of
// the live calls and those that drain without one.
func TestMarkLostNoCounters(t *testing.T) {
	e, ctl, api := applier(t)
	api.epochs[0].Status.Node.Phase = "Draining"
	delete(api.sets, "set-7")
	lose(t, e)
	ctl.fail["htable.dump"] = errors.New("ctl: i/o timeout")
	ctl.reply["dlg.list"] = []binrpc.Value{dialog(4, "dra", call(7))}
	other := api.epochs[0]
	other.Name, other.Spec.ClaimUID = "re-0", "claim-0"
	api.epochs = append(api.epochs, other)
	err := e.reconcile(t.Context())
	if a, b := api.epochs[0].Status.Kamailio.Candidate, api.epochs[1].Status.Kamailio.Candidate; !errors.Is(err, ErrRecordLost) || !a || !b {
		t.Errorf("reconcile = %v, the call's relay marked %t, the other %t; want the record lost and both marked", err, a, b)
	}
}

// While the record is lost, a Warning Event says how many live calls name no
// relay, again each time the number changes. One that fails is tried again.
func TestMarkLostNoRelay(t *testing.T) {
	e, ctl, api := applier(t)
	lose(t, e)
	one := []binrpc.Value{dialog(4), dialog(5)}
	two := append(one, dialog(4))
	said := 0
	for i, c := range []struct {
		calls         []binrpc.Value
		fail, listErr error
		want          int
	}{
		{one, errors.New("events is forbidden"), nil, 1},
		{one, nil, nil, 1},
		{one, nil, nil, 0},
		{two, nil, nil, 1},
		{nil, nil, nil, 0},
		{two, nil, nil, 1},
		{nil, nil, errors.New("ctl: i/o timeout"), 0},
		{two, nil, nil, 0},
	} {
		ctl.reply["dlg.list"], ctl.fail["dlg.list"], api.warnErr = c.calls, c.listErr, c.fail
		if _, err := e.counted(t.Context()); !errors.Is(err, c.listErr) {
			t.Fatal(err)
		}
		if got := len(api.warnings) - said; got != c.want {
			t.Errorf("read %d: %d Warning Events, want %d: %q", i+1, got, c.want, api.messages)
		}
		said = len(api.warnings)
	}
	e = reopen(t, e, ctl)
	_ = e.reconcile(t.Context())
	if got := api.warnings[said:]; !slices.Equal(got, []string{"CallWithoutRelay", "RecordLost"}) {
		t.Errorf("warnings %q, want CallWithoutRelay and RecordLost", got)
	}
}

// A restart of Kamailio after the first of the two reads of a loss clears the
// evidence counters, which are read by then.
func TestMarkLostRestartBetween(t *testing.T) {
	e, ctl, api := applier(t)
	evidence(ctl, "7:claim-1:"+epoch, 0)
	api.epochs[0].Status.Node.Phase = "Draining"
	delete(api.sets, "set-7")
	lose(t, e)
	reads := 0
	ctl.hook = func() {
		if c := ctl.calls[len(ctl.calls)-1]; c != "htable.dump evo" && c != "dlg.list" {
			return
		}
		if reads++; reads == 2 {
			clear(ctl.tables["evo"])
			clear(ctl.tables["tok"])
		}
	}
	_ = e.reconcile(t.Context())
	if reads < 2 || !api.epochs[0].Status.Kamailio.Candidate {
		t.Errorf("after %d reads: status.kamailio %+v; want it marked", reads, api.epochs[0].Status.Kamailio)
	}
}

// The relays of the calls that a restarted Kamailio restored are marked while
// the record is lost, or in the one that starts anew, once the calls are read.
func TestMarkLostRestored(t *testing.T) {
	for _, started := range []bool{true, false} {
		e, ctl, api := applier(t)
		api.epochs[0].Status.Node.Phase = "Draining"
		ended := api.epochs[0]
		ended.Name, ended.Spec.ClaimUID = "re-0", "claim-0"
		counted := ended
		counted.Name, counted.Spec.ClaimUID = "re-2", "claim-2"
		api.epochs = append(api.epochs, ended, counted)
		delete(api.sets, "set-7")
		api.term.Status.Admission = "Open"
		restart(ctl)
		if started {
			_ = e.reconcile(t.Context())
		}
		lose(t, e)
		evidence(ctl, "8:claim-2:"+epoch, 0)
		ctl.reply["dlg.list"] = []binrpc.Value{dialog(4, "dra", call(7)), dialog(5, "dra", "7:claim-0:"+epoch+":1:r")}
		unread := errors.New("ctl: i/o timeout")
		ctl.fail["dlg.list"] = unread
		ctl.shv["auth_ready"] = 1
		for range 2 {
			if err := e.reconcile(t.Context()); !errors.Is(err, unread) || ctl.shv["auth_ready"] != 0 {
				t.Errorf("record started %t: reconcile = %v, auth_ready %d; want %v and Kamailio closed", started, err, ctl.shv["auth_ready"], unread)
			}
		}
		if api.term.Status.Admission != "Closed" || !slices.Equal(api.warnings, []string{"RecordLost"}) {
			t.Errorf("record started %t: ControlTerm status %+v, warnings %q; want Closed and one RecordLost", started, api.term.Status, api.warnings)
		}
		e = reopen(t, e, ctl)
		delete(ctl.fail, "dlg.list")
		if err := e.reconcile(t.Context()); errors.Is(err, ErrRecordLost) != started {
			t.Errorf("record started %t: reconcile = %v, want the record lost: %t", started, err, started)
		}
		// Without the record, nothing says that the ended call's was no candidate.
		if a, b := api.epochs[0].Status.Kamailio.Candidate, api.epochs[1].Status.Kamailio.Candidate; !a || !b {
			t.Errorf("record started %t: the call's relay marked %t, the ended call's %t; want both", started, a, b)
		}
		if !api.epochs[2].Status.Kamailio.Candidate {
			t.Errorf("record started %t: the relay with evidence counters is not marked", started)
		}
	}
}

// A record that is gone when Kamailio restarted may have had each relay that
// drains or has ended as a candidate, unless its SetAuthority shows that it
// was not. So may one whose SetAuthority goes away after that. Kamailio stays
// closed while that cannot be read.
func TestMarkGoneRestarted(t *testing.T) {
	e, ctl, api := applier(t)
	first := api.epochs[0]
	api.epochs = nil
	for _, c := range []struct {
		claim, phase string
		set          int32 // of a SetAuthority that was acknowledged
	}{{"claim-1", "Draining", 0}, {"claim-2", "Draining", 0}, {"claim-3", "Ended", 0}, {"claim-4", "Registrable", 0}, {"claim-5", "Quarantined", 0},
		{"claim-6", "Ended", 0}, {"claim-7", "Starting", 0}, {"claim-8", "Draining", 8}, {"claim-9", "Registrable", 9},
		{"claim-10", "DrainComplete", 0}, {"claim-11", "Serving", 0}, {"claim-12", "Draining", 12}} {
		re := first
		re.Name, re.Spec.ClaimUID, re.Status.Node.Phase = c.claim, c.claim, c.phase
		re.Status.Kamailio.Registered = c.claim == "claim-6"
		if c.set != 0 {
			re.Spec.SetID = c.set
			api.sets[c.claim] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: c.claim},
				Spec:   v1alpha1.SetAuthoritySpec{SetID: c.set, ClaimUID: c.claim, Epoch: re.Spec.Epoch},
				Status: v1alpha1.SetAuthorityStatus{Term: 3}}
		}
		api.epochs = append(api.epochs, re)
	}
	// One of another set that names claim-12 does not speak for its set.
	api.sets["claim-12"].Spec.SetID, api.sets["claim-12"].Status.Term = 13, 0
	lose(t, e)
	restart(ctl)
	down := errors.New("etcdserver: request timed out")
	for name, c := range map[string]struct {
		setsErr, listErr error
		next             string
	}{"no SetAuthorities": {setsErr: down}, "no RelayEpochs": {listErr: down}, "more SetAuthorities": {next: "next"}} {
		// A new executor writes the admission again.
		e = reopen(t, e, ctl)
		ctl.shv["auth_ready"], api.term.Status.Admission = 1, "Open"
		api.setsErr, api.listErr, api.setsNext = c.setsErr, c.listErr, c.next
		err := e.Reopen(t.Context())
		if st := api.term.Status; err == nil || ctl.shv["auth_ready"] != 0 || st.Admission != "Closed" || !strings.HasSuffix(st.AdmissionReason, relaysUnread) {
			t.Errorf("%s: %v, auth_ready %d, ControlTerm status %+v; want an error and Kamailio closed", name, err, ctl.shv["auth_ready"], st)
		}
		if _, err := e.Load(); !errors.Is(err, ErrRecordLost) {
			t.Errorf("%s: Load = %v, want no record", name, err)
		}
	}
	api.setsErr, api.listErr, api.setsNext = nil, nil, ""
	_ = e.Reopen(t.Context())
	for _, name := range []string{"claim-8", "claim-9", "claim-12"} {
		delete(api.sets, name)
	}
	_ = e.reconcile(t.Context())
	api.epochs[6].Status.Node.Phase = "Registrable"
	_ = e.reconcile(t.Context())
	var marked []string
	for _, re := range api.epochs {
		if re.Status.Kamailio.Candidate {
			marked = append(marked, re.Name)
		}
	}
	// set-7 names claim-1 and was never acknowledged.
	if want := []string{"claim-2", "claim-3", "claim-8", "claim-9", "claim-10", "claim-12"}; !slices.Equal(marked, want) {
		t.Errorf("marked %q, want %q", marked, want)
	}
}

// While the calls cannot be listed, a loss still marks the relays with evidence
// counters. The record keeps them once each, also over a restart of Kamailio,
// and a recovery waits for the list.
func TestMarkLostNoList(t *testing.T) {
	restored := []binrpc.Value{dialog(4, "dra", call(7))}
	for name, c := range map[string]struct {
		foreign bool
		calls   []binrpc.Value // after the restart
	}{
		"record of another token, call restored": {true, restored},
		"no record, call restored":               {false, restored},
		"no record, call ended":                  {false, nil},
	} {
		for _, fails := range []bool{false, true} {
			e, ctl, api := applier(t)
			api.epochs[0].Status.Node.Phase = "Draining"
			delete(api.sets, "set-7")
			evidence(ctl, "7:claim-1:"+epoch, 1)
			if c.foreign {
				store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-0"})
			} else {
				lose(t, e)
			}
			ctl.reply["dlg.list"] = slices.Repeat(restored, maxDialogs+1)
			if fails {
				api.epochErr = errors.New("etcdserver: request timed out")
			}
			for range 2 {
				_ = e.reconcile(t.Context())
			}
			if got := api.epochs[0].Status.Kamailio.Candidate; got == fails {
				t.Errorf("%s: marked %t before the restart, want %t", name, got, !fails)
			}
			r, err := e.Load()
			if err != nil || !r.Lost || fails && !slices.Equal(r.Unmarked, []string{"claim-1:" + epoch}) {
				t.Errorf("%s: record %+v, %v; want it lost, with the relay once until it is marked", name, r, err)
			}
			api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
			if err := e.Recover(t.Context()); reason(err) != "TooManyDialogs" {
				t.Errorf("%s: Recover = %v, want a TooManyDialogs refusal", name, err)
			}
			api.epochErr = nil
			restart(ctl)
			ctl.reply["dlg.list"] = c.calls
			_ = e.reconcile(t.Context())
			if !api.epochs[0].Status.Kamailio.Candidate {
				t.Errorf("%s, marks fail %t: not marked after the restart", name, fails)
			}
		}
	}
}

// A record of another token is lost, but the relays that its sets have or left
// are marked, also after a recovery or a restart of Kamailio. So is one that
// was never a candidate in that record.
func TestMarkAnotherToken(t *testing.T) {
	for name, end := range map[string]func(*Executor, *fakeCtl, *fakeAPI){
		"lost": func(*Executor, *fakeCtl, *fakeAPI) {},
		"recovery": func(e *Executor, _ *fakeCtl, api *fakeAPI) {
			api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
			if err := e.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
		},
		"restart": func(_ *Executor, ctl *fakeCtl, _ *fakeAPI) { restart(ctl) },
		"restart, no list before": func(_ *Executor, ctl *fakeCtl, _ *fakeAPI) {
			delete(ctl.fail, "dlg.list")
			restart(ctl)
		},
	} {
		e, ctl, api := applier(t)
		content := `{"claimUID":"%s","epoch":"` + epoch + `"}`
		store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-0", Unmarked: []string{"claim-a:" + epoch}, Past: map[int32]string{7: "claim-b:" + epoch},
			Sets: map[int32]Applied{7: {Content: fmt.Sprintf(content, "claim-c")}, 8: {Content: fmt.Sprintf(content, "claim-d"), Unregistered: true}, 9: {Content: fmt.Sprintf(content, "claim-e")}}})
		evidence(ctl, "10:claim-f:"+epoch, 0)
		re := api.epochs[0]
		re.Status.Node.Phase = "Draining"
		api.epochs = nil
		for _, claim := range []string{"claim-a", "claim-b", "claim-c", "claim-d", "claim-e", "claim-f"} {
			re.Name, re.Spec.ClaimUID = "re-"+claim, claim
			api.epochs = append(api.epochs, re)
		}
		delete(api.sets, "set-7")
		api.epochErr = errors.New("etcdserver: request timed out")
		if name == "restart, no list before" {
			ctl.fail["dlg.list"] = errors.New("ctl: i/o timeout")
		}
		if err := e.reconcile(t.Context()); !errors.Is(err, ErrRecordLost) {
			t.Errorf("%s: reconcile = %v, want the record lost", name, err)
		}
		end(e, ctl, api)
		api.epochErr = nil
		_ = e.reconcile(t.Context())
		for _, re := range api.epochs {
			if !re.Status.Kamailio.Candidate {
				t.Errorf("%s: %s is not marked", name, re.Name)
			}
		}
	}
}

// A record marked lost may lack relays. When Kamailio restarts, those that
// drain or have ended are marked with the record's own, except one whose
// SetAuthority was never acknowledged.
func TestMarkLostRestarted(t *testing.T) {
	e, ctl, api := applier(t)
	first := api.epochs[0]
	api.epochs = nil
	for claim, phase := range map[string]string{"claim-0": "Draining", "claim-1": "Draining", "claim-2": "Registrable", "claim-3": "Registrable"} {
		re := first
		re.Name, re.Spec.ClaimUID, re.Status.Node.Phase = claim, claim, phase
		api.epochs = append(api.epochs, re)
	}
	store(t, e, Record{Lost: true, LostTerm: 3, TermUID: "uid-1", Unmarked: []string{"claim-2:" + epoch}})
	restart(ctl)
	ctl.shv["auth_ready"] = 1
	api.setsErr = errors.New("etcdserver: request timed out")
	if err := e.Reopen(t.Context()); !errors.Is(err, api.setsErr) || ctl.shv["auth_ready"] != 0 {
		t.Errorf("without the list of SetAuthorities: Reopen = %v, auth_ready %d; want %v and Kamailio closed", err, ctl.shv["auth_ready"], api.setsErr)
	}
	if r, err := e.Load(); err != nil || !r.Lost {
		t.Errorf("without the list of SetAuthorities: record %+v, %v; want it lost", r, err)
	}
	api.setsErr = nil
	_ = e.reconcile(t.Context())
	// set-7 names claim-1.
	for _, re := range api.epochs {
		want := re.Name == "claim-0" || re.Name == "claim-2"
		if got := re.Status.Kamailio.Candidate; got != want {
			t.Errorf("%s marked %t, want %t", re.Name, got, want)
		}
	}
}

// A loss marks the relays that an acknowledged SetAuthority names, and a
// recovery also takes one that drains since the loss without a SetAuthority,
// but no registered one.
func TestMarkLostRecovered(t *testing.T) {
	e, _, api := applier(t)
	named, gone := api.epochs[0], api.epochs[0]
	api.epochs[0].Status.Kamailio = v1alpha1.RelayKamailioStatus{Registered: true, Token: "tok-1"}
	named.Name, named.Spec.ClaimUID, named.Spec.SetID = "re-2", "claim-2", 8
	gone.Name, gone.Spec.ClaimUID, gone.Status.Node.Phase = "re-0", "claim-0", "Registrable"
	never := gone
	never.Name, never.Spec.ClaimUID, never.Spec.SetID, never.Status.Node.Phase = "re-3", "claim-3", 9, "Draining"
	api.epochs = append(api.epochs, named, gone, never)
	api.sets["set-9"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-9"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 9, ClaimUID: "claim-3", Epoch: epoch}}
	api.sets["set-8"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-8"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 8, ClaimUID: "claim-2", Epoch: epoch}, Status: v1alpha1.SetAuthorityStatus{Term: 3}}
	store(t, e, Record{Lost: true, LostTerm: 3, TermUID: "uid-1"})
	// The second tick finds the mark of the first.
	for range 2 {
		_ = e.reconcile(t.Context())
	}
	api.epochs[2].Status.Node.Phase = "Draining"
	api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
	api.listErr = errors.New("etcdserver: request timed out")
	if err := e.Recover(t.Context()); !errors.Is(err, api.listErr) {
		t.Errorf("without the list of RelayEpochs: Recover = %v, want %v", err, api.listErr)
	}
	api.listErr = nil
	if err := e.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r, err := e.Load(); err != nil || !slices.Equal(r.Unmarked, []string{"claim-0:" + epoch}) {
		t.Errorf("record %+v, %v; want claim-0 alone in Unmarked", r, err)
	}
	_ = e.reconcile(t.Context())
	for i, want := range []bool{false, true, true, false} {
		if re := api.epochs[i]; re.Status.Kamailio.Candidate != want {
			t.Errorf("%s marked %t, want %t", re.Name, !want, want)
		}
	}
}

// A loss marks a relay that has ended only once the SetAuthorities and the
// RelayEpochs are listed, which each tick tries again.
func TestMarkLostListed(t *testing.T) {
	for _, sets := range []bool{true, false} {
		e, _, api := applier(t)
		api.epochs[0].Status.Node.Phase = "Ended"
		delete(api.sets, "set-7")
		lose(t, e)
		fail := &api.listErr
		if sets {
			fail = &api.setsErr
		}
		*fail = errors.New("etcdserver: request timed out")
		for _, want := range []bool{false, true} {
			if err := e.reconcile(t.Context()); !errors.Is(err, ErrRecordLost) || api.epochs[0].Status.Kamailio.Candidate != want {
				t.Errorf("SetAuthorities fail %t: reconcile = %v, status.kamailio %+v; want the record lost, marked: %t", sets, err, api.epochs[0].Status.Kamailio, want)
			}
			*fail = nil
		}
	}
}

var errOpen = errors.New("read while Kamailio is open")

// closedEpochs fails a List while Kamailio is open.
type closedEpochs struct {
	fakeEpochs
	ctl *fakeCtl
}

func (f closedEpochs) List(ctx context.Context, o metav1.ListOptions) (*v1alpha1.RelayEpochList, error) {
	if f.ctl.shv["auth_ready"] == 1 {
		return nil, errOpen
	}
	return f.fakeEpochs.List(ctx, o)
}

// closedTerms fails a Get while Kamailio is open.
type closedTerms struct {
	fakeTerms
	ctl *fakeCtl
}

func (f closedTerms) Get(ctx context.Context, name string) (*v1alpha1.ControlTerm, error) {
	if f.ctl.shv["auth_ready"] == 1 {
		return nil, errOpen
	}
	return f.fakeTerms.Get(ctx, name)
}

// At a loss, Kamailio is closed before the API server is read.
func TestMarkLostClosed(t *testing.T) {
	e, ctl, api := applier(t)
	e.kube.ControlTerms, e.kube.RelayEpochs = closedTerms{fakeTerms{api}, ctl}, closedEpochs{fakeEpochs{api}, ctl}
	lose(t, e)
	ctl.shv["auth_ready"] = 1
	if err := e.Reopen(t.Context()); !errors.Is(err, ErrRecordLost) || errors.Is(err, errOpen) || api.lists == 0 {
		t.Errorf("Reopen = %v after %d lists; want the record lost and the RelayEpochs listed", err, api.lists)
	}
}

// A record that an older executor marked lost has no relays: a recovery takes
// those that Kamailio counts for.
func TestMarkLostOlder(t *testing.T) {
	e, ctl, api := applier(t)
	evidence(ctl, "7:claim-1:"+epoch, 0)
	api.epochs[0].Status.Node.Phase = "Draining"
	delete(api.sets, "set-7")
	store(t, e, Record{Lost: true, LostTerm: 3, TermUID: "uid-1"})
	api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
	if err := e.reconcile(t.Context()); err != nil || !api.epochs[0].Status.Kamailio.Candidate {
		t.Errorf("reconcile = %v, status.kamailio %+v; want it marked", err, api.epochs[0].Status.Kamailio)
	}
}

// Another node's RelayEpoch of the same tuple does not keep the owner's
// from its registration.
func TestRegisterOwnedEpoch(t *testing.T) {
	e, _, api := applier(t)
	other := api.epochs[0]
	other.Name, other.Spec.Node, other.Status.Node.Phase = "re-0", "worker-b", "Ended"
	api.epochs = []v1alpha1.RelayEpoch{other, api.epochs[0]}
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if api.epochs[0].Status.Kamailio.Registered || !api.epochs[1].Status.Kamailio.Registered {
		t.Errorf("RelayEpochs %+v, want only re-1 registered", api.epochs)
	}
}

// The registration of another set, claim or epoch does not count.
func TestRegisterOtherRegistered(t *testing.T) {
	for name, edit := range map[string]func(*v1alpha1.RelayEpochSpec){
		"set":   func(s *v1alpha1.RelayEpochSpec) { s.SetID = 8 },
		"claim": func(s *v1alpha1.RelayEpochSpec) { s.ClaimUID = "claim-0" },
		"epoch": func(s *v1alpha1.RelayEpochSpec) { s.Epoch = "f" + epoch[1:] },
	} {
		e, _, api := applier(t)
		other := api.epochs[0]
		other.Name, other.Status.Node.Phase, other.Status.Kamailio.Registered = "re-0", "Ended", true
		edit(&other.Spec)
		api.epochs = append(api.epochs, other)
		if err := e.reconcile(t.Context()); err != nil || !api.epochs[0].Status.Kamailio.Registered {
			t.Errorf("another %s: %v, status.kamailio %+v; want it registered", name, err, api.epochs[0].Status.Kamailio)
		}
	}
}

// A write that fails leaves the set acknowledged, and is tried again.
func TestRegisterRetried(t *testing.T) {
	conflict := apierrors.NewConflict(schema.GroupResource{Resource: "relayepochs"}, "re-1", nil)
	for _, c := range []struct {
		err     error
		wantErr bool
	}{{conflict, false}, {errors.New("etcdserver: request timed out"), true}} {
		e, _, api := applier(t)
		api.epochErr = c.err
		if err := e.reconcile(t.Context()); (err != nil) != c.wantErr {
			t.Errorf("%v: reconcile = %v, want an error: %t", c.err, err, c.wantErr)
		}
		checkAck(t, api, 4, "Matched")
		api.epochErr = nil
		if err := e.reconcile(t.Context()); err != nil || !api.epochs[0].Status.Kamailio.Registered {
			t.Errorf("%v: then %v, status.kamailio %+v; want it registered", c.err, err, api.epochs[0].Status.Kamailio)
		}
	}
}

// A set first seen as a candidate, or not registered yet, is registered
// before Kamailio gives it a call.
func TestRegisterBeforeCandidate(t *testing.T) {
	for _, seen := range []bool{false, true} {
		e, ctl, api := applier(t)
		api.epochErr = errors.New("etcdserver: request timed out")
		if seen {
			_ = e.reconcile(t.Context())
			api.set.Spec.Revision++
		}
		api.set.Spec.Candidate = true
		if err := e.Apply(t.Context(), 7); !errors.Is(err, errRefused) || ctl.tables["cand"]["sets"] != "" {
			t.Errorf("seen before %t: Apply = %v, cand sets %q; want a refusal and no candidate", seen, err, ctl.tables["cand"]["sets"])
		}
		api.epochErr = nil
		onCall(ctl, "htable.sets cand 7", func() {
			if !api.epochs[0].Status.Kamailio.Registered {
				t.Errorf("seen before %t: a candidate before its registration", seen)
			}
		})
		if err := e.Apply(t.Context(), 7); err != nil || ctl.tables["cand"]["sets"] != "7" {
			t.Errorf("seen before %t: Apply = %v, cand sets %q; want set 7 a candidate", seen, err, ctl.tables["cand"]["sets"])
		}
	}
}

// Whichever call to Kamailio fails, or ends the executor, a relay is a
// candidate there only after its RelayEpoch was registered or marked. So a
// lost record loses no candidate without either.
func TestCandidateAfterMark(t *testing.T) {
	for _, older := range []bool{true, false} {
		for _, kill := range []bool{true, false} {
			calls := 0
			for at := 1; at == 1 || at <= calls; at++ {
				e, ctl, api := applier(t)
				if older {
					// Not newer than its SetAuthority: marked, not registered.
					api.set.CreationTimestamp = metav1.Unix(2, 0)
				}
				api.set.Spec.Candidate = true
				n := 0
				ctl.hook = func() {
					clear(ctl.fail)
					if n++; n == at && kill {
						panic(killed{})
					} else if n == at {
						ctl.fail[strings.Fields(ctl.calls[len(ctl.calls)-1])[0]] = errors.New("ctl: i/o timeout")
					}
					k := api.epochs[0].Status.Kamailio
					if c := ctl.tables["cand"]; (strings.Contains(c["7"], ":1:") || c["sets"] != "") && !k.Registered && !k.Candidate {
						t.Errorf("older %t, kill %t, call %d of %d: cand %q before %+v", older, kill, n, at, c, k)
					}
				}
				for range 3 {
					if tickKilled(t, e) {
						e = reopen(t, e, ctl)
					}
				}
				calls = max(calls, n)
				if k := api.epochs[0].Status.Kamailio; ctl.tables["cand"]["sets"] != "7" || k.Registered == older || k.Candidate != older {
					t.Errorf("older %t, kill %t at %d: cand sets %q, status.kamailio %+v; want set 7 a candidate, registered: %t", older, kill, at, ctl.tables["cand"]["sets"], k, !older)
				}
			}
		}
	}
}

// A RelayEpoch that is gone for a while is registered once it is back,
// before its set is a candidate.
func TestRegisterEpochBack(t *testing.T) {
	e, ctl, api := applier(t)
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	epochs := api.epochs
	api.epochs = nil
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	api.epochs = epochs
	api.set.Spec.Candidate = true
	api.set.Spec.Revision++
	if err := e.Apply(t.Context(), 7); err != nil || ctl.tables["cand"]["sets"] != "7" || !api.epochs[0].Status.Kamailio.Registered {
		t.Errorf("Apply = %v, cand sets %q, status.kamailio %+v; want a registered candidate",
			err, ctl.tables["cand"]["sets"], api.epochs[0].Status.Kamailio)
	}
}

// A candidate whose set may have had calls before the record began stays
// a candidate, but is not registered. Its status says so before Kamailio
// gives it a call, for the executor of another node, and its RelayEpoch, for
// the relay's node.
func TestRegisterNotCandidate(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Status.Term, api.set.Spec.Candidate = 2, true
	api.ackErr = errors.New("etcdserver: request timed out")
	if err := e.reconcile(t.Context()); !errors.Is(err, errRefused) || ctl.tables["cand"]["sets"] != "" {
		t.Fatalf("no status write: reconcile = %v, cand sets %q; want a refusal and no candidate", err, ctl.tables["cand"]["sets"])
	}
	api.ackErr = nil
	api.epochs[0].Status.Kamailio, api.epochErr = v1alpha1.RelayKamailioStatus{}, errors.New("etcdserver: request timed out")
	if err := e.reconcile(t.Context()); !errors.Is(err, errRefused) || ctl.tables["cand"]["sets"] != "" {
		t.Fatalf("no RelayEpoch write: reconcile = %v, cand sets %q; want a refusal and no candidate", err, ctl.tables["cand"]["sets"])
	}
	api.epochErr = nil
	onCall(ctl, "htable.sets cand 7", func() {
		if k := api.epochs[0].Status.Kamailio; api.set.Status.Revision != 4 || !k.Candidate {
			t.Errorf("a candidate before its status: %+v, status.kamailio %+v", api.set.Status, k)
		}
	})
	if err := e.reconcile(t.Context()); err != nil || ctl.tables["cand"]["sets"] != "7" {
		t.Fatalf("reconcile = %v, cand sets %q; want set 7 a candidate", err, ctl.tables["cand"]["sets"])
	}
	if k := api.epochs[0].Status.Kamailio; k.Registered || k.Token != "" {
		t.Errorf("status.kamailio %+v, want it not registered", k)
	}
}

// A relay that is not newer than its SetAuthority is not registered. Before
// Kamailio gives it a call, its RelayEpoch says that it is a candidate, for
// which its node quarantines the block.
func TestRegisterCreatedAgain(t *testing.T) {
	for _, candidate := range []bool{false, true} {
		e, ctl, api := applier(t)
		api.set.CreationTimestamp, api.set.Spec.Candidate = api.epochs[0].CreationTimestamp, candidate
		onCall(ctl, "htable.sets cand 7", func() {
			if candidate && !api.epochs[0].Status.Kamailio.Candidate {
				t.Error("a candidate before its RelayEpoch says so")
			}
		})
		if err := e.reconcile(t.Context()); err != nil || (ctl.tables["cand"]["sets"] == "7") != candidate {
			t.Fatalf("reconcile = %v, cand sets %q; want set 7 a candidate: %t", err, ctl.tables["cand"]["sets"], candidate)
		}
		if k := api.epochs[0].Status.Kamailio; k.Registered || k.Token != "" || k.Candidate != candidate {
			t.Errorf("candidate %t: status.kamailio %+v, want it not registered", candidate, k)
		}
	}
}

// Register compares the times of the SetAuthority that the record is of: a
// list may still have the last one.
func TestRegisterOldList(t *testing.T) {
	e, _, api := applier(t)
	api.set.UID = "set-uid-1"
	old := *api.set
	api.set.UID, api.set.CreationTimestamp = "set-uid-2", metav1.Unix(9, 0)
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if err := e.Register(t.Context(), []v1alpha1.SetAuthority{old}); err != nil || api.epochs[0].Status.Kamailio.Registered {
		t.Errorf("Register = %v, status.kamailio %+v; want it not registered", err, api.epochs[0].Status.Kamailio)
	}
}

// A set's next relay is registered too. But the record is the node's: once
// Kamailio ran on another node, whose executor acknowledged a later
// revision, the relay may have had a call there, and is not registered.
func TestRegisterOldRecord(t *testing.T) {
	for _, c := range []struct {
		name  string
		epoch string
		acked int64
		want  bool
	}{
		{"next relay", "f" + epoch[1:], 4, true},
		{"next relay, after another node", "f" + epoch[1:], 5, false},
		{"same relay", epoch, 4, true},
		{"same relay, after another node", epoch, 5, false},
	} {
		e, ctl, api := applier(t)
		if err := e.Apply(t.Context(), 7); err != nil {
			t.Fatal(err)
		}
		api.set.Status.Revision = c.acked
		api.set.Spec.Epoch, api.set.Spec.Revision, api.set.Spec.Candidate = c.epoch, 6, true
		api.epochs[0].Spec.Epoch = c.epoch
		if err := e.reconcile(t.Context()); err != nil || ctl.tables["cand"]["sets"] != "7" {
			t.Fatalf("%s: reconcile = %v, cand sets %q; want set 7 a candidate", c.name, err, ctl.tables["cand"]["sets"])
		}
		if k := api.epochs[0].Status.Kamailio; k.Registered != c.want || k.Candidate == c.want {
			t.Errorf("%s: status.kamailio %+v, want registered: %t, or else marked", c.name, k, c.want)
		}
	}
}

// Nor is it registered while the record stays the old one, because the
// later revision is refused.
func TestRegisterOldRecordRefused(t *testing.T) {
	e, ctl, api := applier(t)
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	api.set.Status.Revision, api.set.Status.Incarnation = 5, "tok-2"
	api.set.Spec.Revision, api.set.Spec.Candidate = 5, true
	ctl.fail["rtpengine.enable"] = errors.New("ctl: i/o timeout")
	if err := e.reconcile(t.Context()); !errors.Is(err, errRefused) || api.epochs[0].Status.Kamailio.Registered {
		t.Errorf("reconcile = %v, status.kamailio %+v; want a refusal and it not registered", err, api.epochs[0].Status.Kamailio)
	}
}

// A relay without a token that Kamailio had as a candidate is one again
// after a restart of Kamailio, even if a status write fails.
func TestRegisterNotAfterRestart(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Status.Term, api.set.Spec.Candidate = 2, true
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	restart(ctl)
	api.ackErr = errors.New("etcdserver: request timed out")
	if err := e.reconcile(t.Context()); !errors.Is(err, api.ackErr) || ctl.tables["cand"]["sets"] != "7" {
		t.Errorf("reconcile = %v, cand sets %q; want set 7 a candidate and the status not written", err, ctl.tables["cand"]["sets"])
	}
}

// A recovery does not need the record that the loss wrote.
func TestRecoverRecordGone(t *testing.T) {
	for _, gone := range []bool{true, false} {
		e, ctl, api := lostCandidate(t)
		lose(t, e)
		if !gone {
			if err := os.WriteFile(filepath.Join(e.dir, recordFile), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
		if err := e.Recover(t.Context()); err != nil {
			t.Errorf("record gone %t: Recover: %v", gone, err)
		}
		if r, err := e.Load(); err != nil || r.Term != 4 || !slices.Contains(r.Unmarked, "claim-1:"+epoch) {
			t.Errorf("record gone %t: record %+v, %v, evo %q; want term 4 and the relay counted", gone, r, err, ctl.tables["evo"])
		}
	}
}

// A recovery of a record that is only behind needs no list of the calls.
func TestRecoverBehindNoList(t *testing.T) {
	e, ctl, api := applier(t)
	api.term.Spec.Term = 2
	_ = e.reconcile(t.Context())
	ctl.fail["dlg.list"] = errors.New("ctl: i/o timeout")
	api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
	if err := e.Recover(t.Context()); err != nil {
		t.Errorf("Recover: %v", err)
	}
}

// Evidence returns the error of a record that it cannot write.
func TestUnmarkedNotSaved(t *testing.T) {
	e, _, _ := applier(t)
	store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Unmarked: []string{"claim-0:" + epoch}})
	if err := os.Chmod(e.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	err := e.Evidence(t.Context())
	if cerr := os.Chmod(e.dir, 0o700); cerr != nil {
		t.Fatal(cerr)
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("Evidence = %v, want the error of the write", err)
	}
}

// A recovery waits while the record that the loss wrote cannot be read, and
// then keeps its relays.
func TestRecoverRecordUnread(t *testing.T) {
	e, _, api := applier(t)
	store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-0", Unmarked: []string{"claim-1:" + epoch}})
	api.epochErr = errors.New("etcdserver: request timed out")
	_ = e.reconcile(t.Context())
	api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}

	file, kept := filepath.Join(e.dir, recordFile), filepath.Join(e.dir, "kept")
	if err := errors.Join(os.Rename(file, kept), os.Mkdir(file, 0o700)); err != nil {
		t.Fatal(err)
	}
	if _, ok := errors.AsType[*fs.PathError](e.Recover(t.Context())); !ok {
		t.Error("Recover does not return the read error")
	}
	if err := errors.Join(os.Remove(file), os.Rename(kept, file)); err != nil {
		t.Fatal(err)
	}
	if err := e.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r, err := e.Load(); err != nil || r.Term != 4 || !slices.Contains(r.Unmarked, "claim-1:"+epoch) {
		t.Errorf("record %+v, %v; want term 4 and the relay kept", r, err)
	}
}

// Mark goes on after an epoch that needs no mark, and after one that it marks.
func TestMarkEachEpoch(t *testing.T) {
	e, _, api := applier(t)
	store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1",
		Unmarked: []string{"claim-1:" + epoch, "claim-3:" + epoch, "claim-4:" + epoch}})
	first := api.epochs[0]
	api.epochs = nil
	for i, claim := range []string{"claim-1", "claim-2", "claim-3", "claim-4"} {
		re := *first.DeepCopy()
		re.Name, re.Spec.ClaimUID = "re-"+claim, claim
		re.Status.Kamailio.Registered = i == 0
		api.epochs = append(api.epochs, re)
	}
	if err := e.Mark(t.Context(), nil, true); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{false, false, true, true} {
		if got := api.epochs[i].Status.Kamailio.Candidate; got != want {
			t.Errorf("%s: marked %t, want %t", api.epochs[i].Name, got, want)
		}
	}
}

// counted returns the relay of each tuple with evidence counters.
func TestCountedEachRelay(t *testing.T) {
	e, ctl, _ := applier(t)
	evidence(ctl, "7:claim-1:"+epoch, 0)
	evidence(ctl, "8:claim-2:"+epoch, 1)
	got, err := e.counted(t.Context())
	slices.Sort(got)
	if want := []string{"claim-1:" + epoch, "claim-2:" + epoch}; err != nil || !slices.Equal(got, want) {
		t.Errorf("relays %q, %v; want %q", got, err, want)
	}
}

// The record does not say that a set it makes a candidate never was one.
func TestCandidateNotUnregistered(t *testing.T) {
	e, _, api := applier(t)
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if r, err := e.Load(); err != nil || !r.Sets[7].Unregistered {
		t.Fatalf("record %+v, %v; want set 7 unregistered", r, err)
	}
	api.set.Spec.Candidate = true
	api.set.Spec.Revision++
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if r, err := e.Load(); err != nil || r.Sets[7].Unregistered {
		t.Errorf("record %+v, %v; want set 7 a candidate that may have calls", r, err)
	}
}

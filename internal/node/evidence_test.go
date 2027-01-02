//go:build linux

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

package node

import (
	"cmp"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// drained returns an epoch whose first registration in Kamailio had token,
// "" for none, and whose relay ended after its drain report: its block is
// Cleaning.
func (tn *testNode) drained(t *testing.T, token string) ids.EpochID {
	t.Helper()
	alive := true
	epoch := tn.serving(t, &alive)
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeEpoch(testRecord, epoch, func(e *state.Epoch) error { e.RegisteredToken = token; return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.endDrained(t, epoch, &alive)
	return epoch
}

// endDrained ends the relay of epoch after its drain report.
func (tn *testNode) endDrained(t *testing.T, epoch ids.EpochID, alive *bool) {
	t.Helper()
	if r := tn.reportDrainComplete(os.Getpid(), epoch, tn.sealed(t, testUID, epoch)); r.Result != authority.OK {
		t.Fatalf("drain report: %+v", r)
	}
	*alive, tn.dumps = false, nil
	if err := tn.WatchEpochs(t.Context()); err != nil || tn.block(t).State != "Cleaning" {
		t.Fatalf("relay ended: %v, block %s", err, tn.block(t).State)
	}
}

// evidenceRound runs SyncEpochStatus with the executor's answer ev, unless
// nil, and returns the request then.
func (tn *testNode) evidenceRound(t *testing.T, epoch ids.EpochID, ev *v1alpha1.CleaningEvidence) string {
	t.Helper()
	name := tn.recorded(t, epoch)
	if ev != nil {
		tn.res.mu.Lock()
		tn.res.objs[name].Status.Kamailio.Evidence = *ev
		tn.res.mu.Unlock()
	}
	if err := tn.SyncEpochStatus(t.Context()); err != nil {
		t.Fatal(err)
	}
	re, err := tn.res.Get(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	return re.Status.Node.EvidenceRequest
}

func (tn *testNode) cleaned(t *testing.T) string {
	t.Helper()
	if err := tn.Clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	return tn.block(t).State
}

// A Cleaning block of an epoch registered in Kamailio waits for an answer
// to the node's request that holds; one that does not is asked for again
// evidenceRetry after it was made (design L736 to L739).
func TestCleaningEvidence(t *testing.T) {
	tn := newTestNode(t)
	boot := int64(42)
	tn.Boottime = func() int64 { return boot }
	tn.Monotonic = tn.Boottime
	epoch := tn.drained(t, "t1")
	first := tn.evidenceRound(t, epoch, nil)
	if tn.cleaned(t) != "Cleaning" {
		t.Fatalf("Cooling before an answer to %q", first)
	}
	tn.evidenceRound(t, epoch, &v1alpha1.CleaningEvidence{Nonce: first, FirstToken: "t2", TokenStable: true, OutOfCandidates: true})
	boot += int64(evidenceRetry)
	tn.res.late = true
	if err := tn.SyncEpochStatus(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("write of the next request = %v, want %v", err, context.DeadlineExceeded)
	}
	for _, c := range []struct {
		name   string
		change func(*v1alpha1.CleaningEvidence)
	}{
		{"another token", func(ev *v1alpha1.CleaningEvidence) { ev.FirstToken = "t2" }},
		{"token changed", func(ev *v1alpha1.CleaningEvidence) { ev.TokenStable = false }},
		{"a candidate", func(ev *v1alpha1.CleaningEvidence) { ev.OutOfCandidates = false }},
		{"a profile", func(ev *v1alpha1.CleaningEvidence) { ev.Profiles = 1 }},
		{"a call without evidence", func(ev *v1alpha1.CleaningEvidence) { ev.Unterminated = 1 }},
		{"time left", func(ev *v1alpha1.CleaningEvidence) { ev.RemainingWaitMillis = 1 }},
		// Unanswered, the request stands.
		{"another nonce", func(ev *v1alpha1.CleaningEvidence) { ev.Nonce = strings.Repeat("0", 32) }},
	} {
		req := tn.evidenceRound(t, epoch, nil)
		ev := v1alpha1.CleaningEvidence{Nonce: req, FirstToken: "t1", TokenStable: true, OutOfCandidates: true}
		c.change(&ev)
		if again := tn.evidenceRound(t, epoch, &ev); again != req || tn.cleaned(t) != "Cleaning" {
			t.Fatalf("%s: request %q to %q, block %s; want the same, Cleaning", c.name, req, again, tn.block(t).State)
		}
		boot += int64(evidenceRetry)
		if next := tn.evidenceRound(t, epoch, nil); (next == req) != (c.name == "another nonce") {
			t.Errorf("%s: request %q after %v, then %q", c.name, req, evidenceRetry, next)
		}
	}
	if n := strings.Count(tn.log.String(), `"kind":"epoch-status"`); n != 1 {
		t.Errorf("%d epoch-status events, want one: a request is no move of the phase", n)
	}
	// A packet in the time rule's wait comes before the quiet window.
	tn.Media = media(1)
	req := tn.evidenceRound(t, epoch, nil)
	tn.evidenceRound(t, epoch, &v1alpha1.CleaningEvidence{Nonce: req, FirstToken: "t1", TokenStable: true, OutOfCandidates: true})
	if got := tn.cleaned(t); got != "Cleaning" {
		t.Fatalf("block %s once the answer held, want Cleaning for the quiet window", got)
	}
	boot += int64(QuietWindow)
	if got := tn.cleaned(t); got != "Cooling" || !strings.Contains(tn.log.String(), req) {
		t.Errorf("block %s, nonce %s in the event log %v; want Cooling, true", got, req, strings.Contains(tn.log.String(), req))
	}
}

// The round after the request asks again when the answer does not hold,
// also one that comes a little early.
func TestCleaningEvidenceNextRound(t *testing.T) {
	tn := newTestNode(t)
	now := int64(42)
	tn.Boottime = func() int64 { return now }
	tn.Monotonic = tn.Boottime
	epoch := tn.drained(t, "t1")
	req := tn.evidenceRound(t, epoch, nil)
	now += int64(reconcile.Period - time.Millisecond)
	if next := tn.evidenceRound(t, epoch, &v1alpha1.CleaningEvidence{Nonce: req, FirstToken: "t1", TokenStable: true, Unterminated: 1}); next == req {
		t.Errorf("request %q stands after an answer that does not hold", req)
	}
}

// An epoch never registered in Kamailio gets no request and needs no
// answer: one that is there all the same changes nothing.
func TestCleaningWithoutRegistration(t *testing.T) {
	tn := newTestNode(t)
	epoch := tn.drained(t, "")
	req := tn.evidenceRound(t, epoch, &v1alpha1.CleaningEvidence{Nonce: strings.Repeat("0", 32), Untrusted: true, Profiles: 1})
	if got := tn.cleaned(t); got != "Cleaning" {
		t.Fatalf("block %s at the first read, want Cleaning for the quiet window", got)
	}
	tn.Boottime = func() int64 { return 42 + int64(QuietWindow) }
	if got := tn.cleaned(t); req != "" || got != "Cooling" {
		t.Errorf("request %q, block %s after the quiet window; want none, Cooling", req, got)
	}
}

// A relay that was ready to register may have calls through Kamailio until
// the node reads that its ended RelayEpoch is not registered. Without that
// its block goes to Quarantined at the Cleaning deadline.
func TestCleaningRegistrationUnread(t *testing.T) {
	for _, c := range []struct {
		name  string
		phase string // of the RelayEpoch as the node last read it; "" if never
		k     v1alpha1.RelayKamailioStatus
		want  string
		why   string // of a quarantine; "" for CleaningDeadline
	}{
		{name: "not read", want: "Quarantined"},
		{name: "read before the end", phase: "Registrable", want: "Quarantined"},
		{name: "read after the end", phase: "Ended", want: "Cooling"},
		{name: "registered, no answer", phase: "Ended", k: v1alpha1.RelayKamailioStatus{Registered: true, Token: "t1"}, want: "Quarantined"},
		{name: "registered without a token", phase: "Ended", k: v1alpha1.RelayKamailioStatus{Registered: true}, want: "Quarantined"},
		{name: "a candidate, not registered", phase: "Ended", k: v1alpha1.RelayKamailioStatus{Candidate: true}, want: "Quarantined", why: "KamailioDistrusted"},
		{name: "a candidate, read before the end", phase: "Registrable", k: v1alpha1.RelayKamailioStatus{Candidate: true}, want: "Quarantined", why: "KamailioDistrusted"},
		{name: "a candidate, registered", phase: "Ended", k: v1alpha1.RelayKamailioStatus{Registered: true, Token: "t1", Candidate: true}, want: "Quarantined", why: "KamailioDistrusted"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn := newTestNode(t)
			now := int64(42)
			tn.Boottime = func() int64 { return now }
			tn.Monotonic = tn.Boottime
			epoch := tn.drained(t, "")
			err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
				return tx.ChangeEpoch(testRecord, epoch, func(e *state.Epoch) error { e.ReadyToRegister = true; return nil })
			})
			if err != nil {
				t.Fatal(err)
			}
			if c.phase != "" {
				re := tn.res.objs[tn.recorded(t, epoch)]
				re.Status.Node.Phase, re.Status.Kamailio = c.phase, c.k
				tn.evidenceRound(t, epoch, nil)
			}
			for _, now = range []int64{42, 42 + int64(QuietWindow), 43 + int64(CleaningDeadline)} {
				tn.cleaned(t)
			}
			if got := tn.block(t).State; got != c.want || got == "Quarantined" && tn.reason(t) != cmp.Or(c.why, "CleaningDeadline") {
				t.Errorf("block %s, want %s for %q", got, c.want, c.why)
			}
		})
	}
}

// A candidate without a registration stays one for the node when its
// RelayEpoch is created again, goes back to an older version or says that
// it is registered. The relay is not told so.
func TestCleaningUnregisteredKept(t *testing.T) {
	for name, lose := range map[string]func(*testNode, string){
		"created again":    func(tn *testNode, re string) { delete(tn.res.objs, re) },
		"an older version": func(tn *testNode, re string) { tn.res.objs[re].Status = v1alpha1.RelayEpochStatus{} },
		"registered": func(tn *testNode, re string) {
			tn.res.objs[re].Status.Kamailio = v1alpha1.RelayKamailioStatus{Registered: true, Token: "t1"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			tn := newTestNode(t)
			alive := true
			epoch := tn.serving(t, &alive)
			tn.changeEpoch(t, epoch, func(e *state.Epoch) { e.ReadyToRegister = true })
			re := tn.recorded(t, epoch)
			// A later registration gives no evidence of the calls before it.
			for _, k := range []v1alpha1.RelayKamailioStatus{{Candidate: true}, {Candidate: true, Registered: true, Token: "t1"}} {
				tn.res.objs[re].Status.Kamailio = k
				tn.evidenceRound(t, epoch, nil)
			}
			if _, ps := tn.connect(t); len(ps) != 0 || tn.epochOf(t, epoch).RegisteredToken != state.Unregistered {
				t.Errorf("pushes %+v, token %q; want none, %s", ps, tn.epochOf(t, epoch).RegisteredToken, state.Unregistered)
			}
			lose(tn, re)
			tn.endDrained(t, epoch, &alive)
			if err := tn.SyncRelayEpochs(t.Context()); err != nil {
				t.Fatal(err)
			}
			tn.evidenceRound(t, epoch, nil)
			if got := tn.cleaned(t); got != "Quarantined" || tn.reason(t) != "KamailioDistrusted" {
				t.Errorf("block %s for %q, want Quarantined for KamailioDistrusted", got, tn.reason(t))
			}
		})
	}
}

// Unregistered of an epoch before the block's quarantines nothing. A mark
// that state.db did not take keeps the block from Cooling.
func TestCleaningUnregisteredOther(t *testing.T) {
	for _, c := range []struct {
		name  string
		older bool // the mark is of an epoch before the block's
		want  string
	}{{"an older epoch", true, "Cooling"}, {"not recorded", false, "Quarantined"}} {
		t.Run(c.name, func(t *testing.T) {
			tn := newTestNode(t)
			now := int64(42)
			tn.Boottime = func() int64 { return now }
			tn.Monotonic = tn.Boottime
			epoch, marked := tn.drained(t, ""), ids.EpochID{1}
			err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
				return errors.Join(tx.ChangeEpoch(testRecord, epoch, func(e *state.Epoch) error { e.ReadyToRegister = true; return nil }),
					tx.AddEpoch(testRecord, marked, state.Epoch{Block: testBlock, ClaimUID: testUID, BootID: testUID, End: "exited", RegisteredToken: state.Unregistered}))
			})
			if err != nil {
				t.Fatal(err)
			}
			re := v1alpha1.RelayEpoch{Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Ended"}}}
			if c.older {
				err = tn.cleaningEvidence(t.Context(), &re, marked)
			}
			re.Status.Kamailio.Candidate = !c.older
			if err = errors.Join(err, tn.cleaningEvidence(t.Context(), &re, epoch)); err != nil {
				t.Fatal(err)
			}
			for _, now = range []int64{42, 42 + int64(QuietWindow), 43 + int64(CleaningDeadline)} {
				tn.cleaned(t)
			}
			if c.older {
				err = tn.cleaningEvidence(t.Context(), &re, marked)
			}
			if got := tn.block(t).State; err != nil || got != c.want {
				t.Errorf("%v, block %s, want %s", err, got, c.want)
			}
		})
	}
}

// A mark that comes after the relay's end quarantines its block in
// Cleaning and in Cooling, also once the block has cooled without a claim,
// but not that of a relay that was never ready to register.
func TestCleaningUnregisteredLate(t *testing.T) {
	for _, c := range []struct {
		from   string
		cooled bool
		ready  bool
	}{{"Cleaning", false, true}, {"Cooling", false, true}, {"Cooling", true, true}, {"Cleaning", false, false}, {"Cooling", false, false}} {
		tn := newTestNode(t)
		now := int64(42)
		tn.Boottime = func() int64 { return now }
		tn.Monotonic = tn.Boottime
		epoch := tn.drained(t, "")
		tn.changeEpoch(t, epoch, func(e *state.Epoch) { e.ReadyToRegister = c.ready })
		// The second round reads the phase that the first wrote.
		tn.evidenceRound(t, epoch, nil)
		tn.evidenceRound(t, epoch, nil)
		tn.cleaned(t)
		if c.from == "Cooling" {
			now += int64(QuietWindow)
			tn.cleaned(t)
		}
		if c.cooled {
			now += int64(CoolingTime)
			if err := tn.unprepare(t, testUID); err != nil {
				t.Fatal(err)
			}
		}
		if got := tn.block(t).State; got != c.from {
			t.Fatalf("block %s before the mark, want %s", got, c.from)
		}
		tn.res.objs[tn.recorded(t, epoch)].Status.Kamailio.Candidate = true
		tn.evidenceRound(t, epoch, nil)
		if !c.ready {
			if got := tn.block(t).State; got != c.from {
				t.Errorf("block %s, marked in %+v; want %s", got, c, c.from)
			}
			continue
		}
		if got := tn.block(t).State; got != "Quarantined" || tn.reason(t) != "KamailioDistrusted" {
			t.Errorf("block %s for %q, marked in %+v; want Quarantined for KamailioDistrusted", got, tn.reason(t), c)
		}
	}
}

// cooledRelay returns the epoch of a relay that was ready to register and
// whose block has cooled and is held by no claim. With lost, an offer of
// the block took effect and its answer was lost.
func (tn *testNode) cooledRelay(t *testing.T, lost bool) ids.EpochID {
	t.Helper()
	now := int64(42)
	tn.Boottime = func() int64 { return now }
	tn.Monotonic = tn.Boottime
	epoch := tn.drained(t, "")
	tn.changeEpoch(t, epoch, func(e *state.Epoch) { e.ReadyToRegister = true })
	// The second round reads the phase that the first wrote.
	tn.evidenceRound(t, epoch, nil)
	tn.evidenceRound(t, epoch, nil)
	tn.cleaned(t)
	now += int64(QuietWindow)
	if got := tn.cleaned(t); got != "Cooling" {
		t.Fatalf("block %s, want Cooling", got)
	}
	now += int64(CoolingTime)
	if err := errors.Join(tn.unprepare(t, testUID), tn.Reconcile.SyncTightenings(t.Context())); err != nil {
		t.Fatal(err)
	}
	if lost {
		tn.api.lostCAS = 1
		if err := tn.FinishCooling(t.Context()); !errors.Is(err, reconcile.ErrUnknown) {
			t.Fatalf("offer: %v, want an unknown CAS outcome", err)
		}
	}
	return epoch
}

func (tn *testNode) changeEpoch(t *testing.T, epoch ids.EpochID, f func(*state.Epoch)) {
	t.Helper()
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeEpoch(testRecord, epoch, func(e *state.Epoch) error { f(e); return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A cooled block whose epoch state.db has as Unregistered is quarantined
// without its RelayEpoch, also when an offer of it took effect before and
// its answer was lost. One that was registered is offered.
func TestCoolingUnregistered(t *testing.T) {
	for _, c := range []struct {
		token string
		lost  bool // the answer to an offer before the token
		want  string
		why   string
	}{
		{state.Unregistered, false, "Quarantined", "KamailioDistrusted"},
		{state.Unregistered, true, "Quarantined", "KamailioDistrusted"},
		{"t1", false, "Available", ""},
	} {
		tn := newTestNode(t)
		tn.changeEpoch(t, tn.cooledRelay(t, c.lost), func(e *state.Epoch) { e.RegisteredToken = c.token })
		tn.RelayEpochs = unreadRelayEpochs{&tn.res}
		err := errors.Join(tn.Reconcile.SyncTightenings(t.Context()), tn.FinishCooling(t.Context()))
		if got := tn.block(t).State; err != nil || got != c.want || tn.reason(t) != c.why {
			t.Errorf("%+v: %v, block %s for %q", c, err, got, tn.reason(t))
		}
	}
}

// unreadRelayEpochs fails each Get.
type unreadRelayEpochs struct{ *fakeRelayEpochs }

func (unreadRelayEpochs) Get(context.Context, string) (*v1alpha1.RelayEpoch, error) {
	return nil, apierrors.NewServiceUnavailable("no answer")
}

// A cooled block of an epoch that was ready to register stays Cooling
// while its RelayEpoch cannot be read, in a round and at a start, and
// leaves no intent open. The block of any other epoch is offered without
// the read.
func TestCoolingRelayEpochUnread(t *testing.T) {
	marked := func(re *v1alpha1.RelayEpoch) { re.Status.Kamailio.Candidate = true }
	registered := func(re *v1alpha1.RelayEpoch) {
		re.Status.Kamailio = v1alpha1.RelayKamailioStatus{Registered: true, Token: "t1"}
	}
	other := func(re *v1alpha1.RelayEpoch) { re.Spec.Epoch = testUID }
	for _, c := range []struct {
		name  string
		ready bool
		re    func(*v1alpha1.RelayEpoch) // nil for a RelayEpoch that is gone
		fails bool                       // the first read
		first string                     // the block's state after it
		want  string                     // and after the next
	}{
		{"not marked, read fails", true, func(*v1alpha1.RelayEpoch) {}, true, "Cooling", "Available"},
		{"marked, read fails", true, marked, true, "Cooling", "Quarantined"},
		{"marked", true, marked, false, "Quarantined", "Quarantined"},
		{"registered", true, registered, false, "Quarantined", "Quarantined"},
		{"gone", true, nil, false, "Cooling", "Cooling"},
		{"another epoch's", true, other, false, "Cooling", "Cooling"},
		{"never ready, read fails", false, func(*v1alpha1.RelayEpoch) {}, true, "Available", "Available"},
		{"never ready, gone", false, nil, false, "Available", "Available"},
	} {
		for _, from := range []string{"a round", "a round after a lost answer", "a start after a lost answer"} {
			t.Run(c.name+", "+from, func(t *testing.T) {
				tn := newStartNode(t)
				ctx := t.Context()
				start := func() error { return tn.reconcileStart(ctx, tn.api.eo.DeepCopy()) }
				if err := errors.Join(start(), tn.Reconcile.SyncTightenings(ctx)); err != nil {
					t.Fatal(err)
				}
				epoch := tn.cooledRelay(t, from != "a round")
				tn.changeEpoch(t, epoch, func(e *state.Epoch) { e.ReadyToRegister = c.ready })
				if re := tn.recorded(t, epoch); c.re == nil {
					delete(tn.res.objs, re)
				} else {
					c.re(tn.res.objs[re])
				}
				if c.fails {
					tn.RelayEpochs = unreadRelayEpochs{&tn.res}
				}
				if from == "a start after a lost answer" {
					if err := start(); err != nil {
						t.Fatalf("start: %v", err)
					}
				} else {
					// The read's error is the round's.
					_ = errors.Join(tn.Reconcile.SyncTightenings(ctx), tn.FinishCooling(ctx))
				}
				if got := tn.block(t).State; got != c.first {
					t.Errorf("block %s, want %s", got, c.first)
				}
				if open := tn.openIntents(t); len(open) != 0 {
					t.Errorf("open intents %+v", open)
				}
				if token := tn.epochOf(t, epoch).RegisteredToken; token != "" && token != state.Unregistered {
					t.Errorf("token %q recorded before the quarantine", token)
				}
				tn.RelayEpochs = &tn.res
				err := errors.Join(tn.Reconcile.SyncTightenings(ctx), tn.FinishCooling(ctx))
				if got := tn.block(t).State; got != c.want || errors.Is(err, errRelayEpochGone) != (c.want == "Cooling") {
					t.Errorf("next round: %v, block %s, want %s", err, got, c.want)
				}
			})
		}
	}
}

// A registration that a round first reads while the block is Cooling
// quarantines the block, whatever the RelayEpoch's phase.
func TestCoolingRegistered(t *testing.T) {
	for _, phase := range []string{"Ended", "Registrable"} {
		tn := newTestNode(t)
		epoch := tn.cooledRelay(t, false)
		re := tn.res.objs[tn.recorded(t, epoch)]
		re.Status.Node.Phase = phase
		re.Status.Kamailio = v1alpha1.RelayKamailioStatus{Registered: true, Token: "t1"}
		if err := errors.Join(tn.SyncEpochStatus(t.Context()), tn.FinishCooling(t.Context())); err != nil {
			t.Errorf("phase %s: %v", phase, err)
		}
		if got := tn.block(t).State; got != "Quarantined" || tn.reason(t) != "KamailioDistrusted" {
			t.Errorf("phase %s: block %s for %q, want Quarantined for KamailioDistrusted", phase, got, tn.reason(t))
		}
		if token := tn.epochOf(t, epoch).RegisteredToken; token != state.Unregistered {
			t.Errorf("phase %s: token %q, want %s", phase, token, state.Unregistered)
		}
	}
}

// A RelayEpoch that went away once its relay had ended is created again,
// except one that may have had a mark: the relay was ready to register and
// state.db has no token. Its block is never offered.
func TestCoolingRelayEpochLost(t *testing.T) {
	for _, c := range []struct {
		lost  string // the block's state when the RelayEpoch goes away
		ready bool
		token string
		want  string
	}{
		{"Cleaning", true, "", "Quarantined"},
		{"Cooling", true, "", "Cooling"},
		{"Cleaning", false, "", "Available"},
		{"Cooling", false, "", "Available"},
		{"Cooling", true, "t1", "Available"},
	} {
		tn := newTestNode(t)
		now := int64(42)
		tn.Boottime = func() int64 { return now }
		tn.Monotonic = tn.Boottime
		epoch := tn.drained(t, "")
		tn.changeEpoch(t, epoch, func(e *state.Epoch) { e.ReadyToRegister = c.ready })
		re := tn.recorded(t, epoch)
		var err error // of the last round
		round := func(after time.Duration) {
			now += int64(after)
			ctx := t.Context()
			err = errors.Join(tn.Reconcile.SyncTightenings(ctx), tn.Clean(ctx), tn.SyncRelayEpochs(ctx), tn.SyncEpochStatus(ctx), tn.FinishCooling(ctx))
		}
		if c.lost == "Cleaning" {
			delete(tn.res.objs, re)
		}
		// The first round writes the phase Ended, the second reads it, and
		// the third starts the quiet window.
		for _, after := range []time.Duration{0, 0, 0, QuietWindow} {
			round(after)
		}
		if got := tn.block(t).State; c.lost == "Cooling" && got != c.lost {
			t.Fatalf("%+v: block %s: %v", c, got, err)
		}
		if c.lost == "Cooling" {
			tn.changeEpoch(t, epoch, func(e *state.Epoch) { e.RegisteredToken = c.token })
			delete(tn.res.objs, re)
		}
		round(CleaningDeadline)
		if created := tn.res.objs[re] != nil; created != (c.want == "Available") {
			t.Errorf("%+v: created again: %v", c, created)
		}
		if err := tn.unprepare(t, testUID); err != nil {
			t.Fatal(err)
		}
		round(CoolingTime)
		round(0)
		if got := tn.block(t).State; got != c.want {
			t.Errorf("%+v: block %s: %v", c, got, err)
		}
	}
}

// The RelayEpoch of a relay that runs is created again also when the relay
// was ready to register, as Kamailio can register it only there.
func TestRelayEpochLostRuns(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	tn.changeEpoch(t, epoch, func(e *state.Epoch) { e.ReadyToRegister = true })
	re := tn.recorded(t, epoch)
	delete(tn.res.objs, re)
	if err := tn.SyncRelayEpochs(t.Context()); err != nil || tn.res.objs[re] == nil {
		t.Errorf("%v, RelayEpoch %v", err, tn.res.objs[re])
	}
}

// slowRelayEpochs answers a Get after the deadline that the node sets, or
// late if there is none.
type slowRelayEpochs struct{ *fakeRelayEpochs }

func (s slowRelayEpochs) Get(ctx context.Context, name string) (*v1alpha1.RelayEpoch, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(5 * reconcile.TAPI):
		return s.fakeRelayEpochs.Get(ctx, name)
	}
}

// The read of the RelayEpoch ends after TAPI, and the block stays Cooling.
func TestCoolingRelayEpochSlow(t *testing.T) {
	tn := newTestNode(t)
	tn.cooledRelay(t, false)
	tn.RelayEpochs = slowRelayEpochs{&tn.res}
	if err := tn.FinishCooling(t.Context()); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, reconcile.ErrRetry) || tn.block(t).State != "Cooling" {
		t.Errorf("%v, block %s, want Cooling and a retry", err, tn.block(t).State)
	}
}

// A RelayEpoch that went back to an older phase says nothing until it is
// Ended again.
func TestCoolingRelayEpochNotEnded(t *testing.T) {
	for _, phase := range []string{"Registrable", ""} {
		tn := newTestNode(t)
		re := tn.res.objs[tn.recorded(t, tn.cooledRelay(t, false))]
		re.Status.Node.Phase = phase
		if err := tn.FinishCooling(t.Context()); !errors.Is(err, reconcile.ErrRetry) || tn.block(t).State != "Cooling" {
			t.Errorf("phase %q: %v, block %s, want Cooling and a retry", phase, err, tn.block(t).State)
		}
		if err := errors.Join(tn.SyncEpochStatus(t.Context()), tn.FinishCooling(t.Context())); err != nil || tn.block(t).State != "Available" {
			t.Errorf("phase %q, ended again: %v, block %s, want Available", phase, err, tn.block(t).State)
		}
	}
}

// The RelayEpoch of a held block is created again while its relay drains.
// Once the relay reported its drain or ended, that of one that was ready to
// register and has no token is not.
func TestRelayEpochLostWhileHeld(t *testing.T) {
	for _, c := range []struct {
		relay string
		ready bool
		token string
		want  bool // created again
	}{
		{"draining", true, "", true},
		{"reported", true, "", false},
		{"reported", false, "", true},
		{"reported", true, "t1", true},
		{"ended without a report", true, "", false},
	} {
		tn := newTestNode(t)
		alive := true
		epoch := tn.serving(t, &alive)
		tn.changeEpoch(t, epoch, func(e *state.Epoch) { e.ReadyToRegister, e.RegisteredToken = c.ready, c.token })
		re := tn.recorded(t, epoch)
		r := authority.Reply{Result: authority.OK}
		switch c.relay {
		case "draining":
			r = tn.reportDraining(os.Getpid(), epoch)
		case "reported":
			r = tn.reportDrainComplete(os.Getpid(), epoch, tn.sealed(t, testUID, epoch))
		default:
			alive = false
		}
		if err := tn.WatchEpochs(t.Context()); r.Result != authority.OK || err != nil {
			t.Fatalf("%+v: %+v, %v", c, r, err)
		}
		delete(tn.res.objs, re)
		if err := tn.SyncRelayEpochs(t.Context()); err != nil || (tn.res.objs[re] != nil) != c.want {
			t.Errorf("%+v: created again %v, %v", c, tn.res.objs[re] != nil, err)
		}
	}
}

// Before the RelayEpoch of a running relay that was ready to register is
// created again, state.db says so, and the block is quarantined once the
// relay ends, registered or not, also when the node stopped at the Create.
func TestRelayEpochCreatedAgain(t *testing.T) {
	for _, c := range []struct {
		name    string
		ready   bool
		drains  bool // before the RelayEpoch goes away
		stopped bool
		before  string // the token when the RelayEpoch goes away
		since   string // the token registered after the Create
		want    string
	}{
		{"never registered", true, false, false, "", "", "Quarantined"},
		{"draining", true, true, false, "", "", "Quarantined"},
		{"stopped at the Create", true, false, true, "", "", "Quarantined"},
		{"registered since", true, false, false, "", "t1", "Quarantined"},
		{"registered before", true, false, false, "t1", "t1", "Quarantined"},
		{"not ready to register", false, false, false, "", "", "Cleaning"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn := newTestNode(t)
			alive := true
			epoch := tn.serving(t, &alive)
			tn.changeEpoch(t, epoch, func(e *state.Epoch) { e.ReadyToRegister, e.RegisteredToken = c.ready, c.before })
			if c.drains {
				if r := tn.reportDraining(os.Getpid(), epoch); r.Result != authority.OK {
					t.Fatalf("drain begun: %+v", r)
				}
			}
			re := tn.recorded(t, epoch)
			delete(tn.res.objs, re)
			var stop error
			tn.res.onCreate = func() error {
				if tn.epochOf(t, epoch).Recreated != c.ready {
					t.Errorf("Recreated %v at the Create, want %v", !c.ready, c.ready)
				}
				return stop
			}
			if c.stopped {
				stop = errors.New("stopped")
				if err := tn.SyncRelayEpochs(t.Context()); !errors.Is(err, stop) {
					t.Fatal(err)
				}
				tn.asks, tn.never, tn.drains, stop = nil, nil, nil, nil
			}
			if err := tn.SyncRelayEpochs(t.Context()); err != nil || tn.res.objs[re] == nil {
				t.Fatalf("created again %v, %v", tn.res.objs[re] != nil, err)
			}
			k := &tn.res.objs[re].Status.Kamailio
			k.Registered, k.Token = c.since != "", c.since
			tn.endDrained(t, epoch, &alive)
			tn.evidenceRound(t, epoch, nil)
			if got := tn.block(t).State; got != c.want || got == "Quarantined" && tn.reason(t) != "KamailioDistrusted" {
				t.Errorf("block %s for %q, want %s", got, tn.reason(t), c.want)
			}
		})
	}
}

// A block that cooled under such a RelayEpoch is quarantined, not offered.
func TestCoolingRelayEpochCreatedAgain(t *testing.T) {
	tn := newTestNode(t)
	epoch := tn.cooledRelay(t, false)
	tn.changeEpoch(t, epoch, func(e *state.Epoch) { e.Recreated = true })
	if err := tn.FinishCooling(t.Context()); err != nil || tn.block(t).State != "Quarantined" || tn.reason(t) != "KamailioDistrusted" {
		t.Errorf("%v, block %s for %q; want Quarantined for KamailioDistrusted", err, tn.block(t).State, tn.reason(t))
	}
}

// The mark is also read from a RelayEpoch under the long name when state.db
// has no name, and is recorded.
func TestCoolingRelayEpochLongName(t *testing.T) {
	tn := newTestNode(t)
	epoch := tn.cooledRelay(t, false)
	short := tn.recorded(t, epoch)
	re := tn.res.objs[short]
	delete(tn.res.objs, short)
	re.Name = v1alpha1.RelayEpochName(tn.NodeName, testBlock, epoch.String(), true)
	re.Status.Kamailio.Candidate = true
	tn.res.objs[re.Name] = re
	tn.changeEpoch(t, epoch, func(e *state.Epoch) { e.RelayEpoch = "" })
	err := tn.FinishCooling(t.Context())
	if token := tn.epochOf(t, epoch).RegisteredToken; err != nil || tn.block(t).State != "Quarantined" || token != state.Unregistered {
		t.Errorf("%v, block %s, token %q", err, tn.block(t).State, token)
	}
}

// openIntents returns the intents not abandoned.
func (tn *testNode) openIntents(t *testing.T) []reconcile.Intent {
	t.Helper()
	var open []reconcile.Intent
	err := tn.Ledger.Update(func(tx reconcile.Tx) error {
		all, err := tx.Intents()
		open = slices.DeleteFunc(all, func(in reconcile.Intent) bool { return in.Abandoned })
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return open
}

// A cooled block whose RelayEpoch is gone can still be retired, but not as
// a clean one. While the read only fails, the retirement waits.
func TestCoolingRelayEpochGoneRetired(t *testing.T) {
	tn := newStartNode(t)
	if err := errors.Join(tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()), tn.Reconcile.SyncTightenings(t.Context())); err != nil {
		t.Fatal(err)
	}
	delete(tn.res.objs, tn.recorded(t, tn.cooledRelay(t, false)))
	tn.api.eo.Spec.Blocks[0].Retired = true
	tn.RelayEpochs = unreadRelayEpochs{&tn.res}
	if err := tn.FinishCooling(t.Context()); !errors.Is(err, reconcile.ErrRetry) || tn.block(t).State != "Cooling" {
		t.Errorf("read fails: %v, block %s, want Cooling and a retry", err, tn.block(t).State)
	}
	tn.RelayEpochs = &tn.res
	if err := tn.FinishCooling(t.Context()); err != nil || tn.block(t).State != "Retired" || tn.block(t).RetiredClean {
		t.Errorf("gone: %v, block %+v, want it Retired, not clean", err, tn.block(t))
	}
}

// The quiet window starts when the node takes in the answer that holds: a
// packet after it quarantines the block at the next round, and also after
// a restart of the node, which asks again (design L742).
func TestCleaningQuietWindowFromAnswer(t *testing.T) {
	for _, restart := range []bool{false, true} {
		tn := newTestNode(t)
		epoch := tn.drained(t, "t1")
		answer := func() {
			req := tn.evidenceRound(t, epoch, nil)
			tn.evidenceRound(t, epoch, &v1alpha1.CleaningEvidence{Nonce: req, FirstToken: "t1", TokenStable: true, OutOfCandidates: true})
		}
		tn.Media = media(5)
		answer()
		tn.Media = media(6)
		if restart {
			tn.asks = nil
			answer()
		}
		if got := tn.cleaned(t); got != "Quarantined" || tn.reason(t) != "CleaningEvidenceConflict" {
			t.Errorf("restart %v: block %s for %q, want Quarantined for CleaningEvidenceConflict", restart, got, tn.reason(t))
		}
	}
}

// answer answers a new request for the cleaning evidence of epoch with
// token t1 and wait ms of the time rule left.
func (tn *testNode) answer(t *testing.T, epoch ids.EpochID, wait int64) {
	t.Helper()
	req := tn.evidenceRound(t, epoch, nil)
	tn.evidenceRound(t, epoch, &v1alpha1.CleaningEvidence{Nonce: req, FirstToken: "t1", TokenStable: true, OutOfCandidates: true, RemainingWaitMillis: wait})
}

// An answer that still waits for the time rule sets a floor R/0.9 after its
// receipt on CLOCK_MONOTONIC, and the quiet window ends no earlier, even
// once an answer to a later request holds or the node restarted (design
// L742). A wait past the Cleaning deadline leaves the block to it.
func TestCleaningEvidenceFloor(t *testing.T) {
	for _, c := range []struct {
		name    string
		wait    int64 // ms
		restart bool
		floor   time.Duration // after the first answer; 0 for none before the deadline
	}{
		{"18 s", 18000, false, 20 * time.Second},
		{"18 s, restart", 18000, true, 20 * time.Second},
		{"1<<40 ms", 1 << 40, false, 0},
		{"the API's maximum", 9007199254740991, false, 0},
	} {
		tn := newTestNode(t)
		now := int64(42)
		tn.Boottime = func() int64 { return now }
		tn.Monotonic = tn.Boottime
		epoch := tn.drained(t, "t1")
		tn.answer(t, epoch, c.wait)
		now += int64(evidenceRetry)
		tn.answer(t, epoch, 0)
		if c.restart {
			tn.asks = nil
			tn.answer(t, epoch, 0)
		}
		steps := []struct {
			at   time.Duration
			want string
		}{{evidenceRetry + QuietWindow, "Cleaning"}, {c.floor - 1, "Cleaning"}, {c.floor, "Cooling"}}
		if c.floor == 0 {
			steps[1].at, steps[2].at, steps[2].want = CleaningDeadline, CleaningDeadline+1, "Quarantined"
		}
		for _, s := range steps {
			now = 42 + int64(s.at)
			if got := tn.cleaned(t); got != s.want {
				t.Fatalf("%s: block %s %v after the first answer, want %s", c.name, got, s.at, s.want)
			}
		}
	}
}

// The floor is of one boot's CLOCK_MONOTONIC: a new boot drops it with the
// window, and the new boot's answers set their own.
func TestCleaningEvidenceFloorNewBoot(t *testing.T) {
	tn := newTestNode(t)
	now := int64(42)
	tn.Boottime = func() int64 { return now }
	tn.Monotonic = tn.Boottime
	epoch := tn.drained(t, "t1")
	tn.answer(t, epoch, 18000)
	now += int64(evidenceRetry)
	tn.answer(t, epoch, 0)
	tn.reboot(t)
	tn.asks, now = nil, int64(time.Second)
	tn.answer(t, epoch, 0)
	now += int64(QuietWindow)
	if got := tn.cleaned(t); got != "Cooling" {
		t.Errorf("block %s a quiet window into the new boot, want Cooling", got)
	}
}

// An answer to the request that must not be used quarantines the block at
// once, with or without the token, and never holds; one to another request
// does not.
func TestCleaningDistrusted(t *testing.T) {
	for _, token := range []string{"", "t1"} {
		tn := newTestNode(t)
		now := int64(42)
		tn.Boottime = func() int64 { return now }
		epoch := tn.drained(t, "t1")
		req := tn.evidenceRound(t, epoch, nil)
		now += int64(reconcile.Period)
		tn.evidenceRound(t, epoch, &v1alpha1.CleaningEvidence{Nonce: strings.Repeat("0", 32), Untrusted: true})
		if b := tn.block(t); b.State != "Cleaning" {
			t.Fatalf("block %s after an answer to another request", b.State)
		}
		if next := tn.evidenceRound(t, epoch, &v1alpha1.CleaningEvidence{Nonce: req, Untrusted: true, FirstToken: token, TokenStable: true, OutOfCandidates: true}); next != req {
			t.Errorf("token %q: request %q after an untrusted answer to %q, want no other", token, next, req)
		}
		if ask, _ := tn.evidence(epoch); ask.held {
			t.Errorf("token %q: an untrusted answer held", token)
		}
		if b := tn.block(t); b.State != "Quarantined" || len(tn.bqs.objs) != 1 {
			t.Fatalf("token %q: block %s, %d BlockQuarantines; want Quarantined, 1", token, b.State, len(tn.bqs.objs))
		}
		for _, bq := range tn.bqs.objs {
			if s := bq.Spec; s.Reason != "KamailioDistrusted" || s.BlockState != "Cleaning" {
				t.Errorf("token %q: reason %s from %s, want KamailioDistrusted from Cleaning", token, s.Reason, s.BlockState)
			}
		}
	}
}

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
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// TestRun sends a request for a record that is not there, then one that
// is answered, then records whose update shows no request to answer, as
// eo-b's would once its witness had the nonce.
func TestRun(t *testing.T) {
	e, ctl, api := applier(t)
	api.eos = []v1alpha1.EndpointOwnership{record("eo-a", 8), record("eo-b", 9)}
	ctx, cancel := context.WithCancel(t.Context())
	records := make(chan controller.Ownership)
	var logs bytes.Buffer
	done := make(chan error)
	go func() { done <- e.Run(ctx, records, slog.New(slog.NewTextHandler(&logs, nil))) }()
	for _, o := range []controller.Ownership{{Name: "eo-c", RequestNonce: nonce}, {Name: "eo-a", RequestNonce: nonce},
		{Name: "eo-b", RequestNonce: nonce, WitnessNonce: nonce}, {Name: "eo-b"}} {
		records <- o
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Run: %v, want it canceled", err)
	}
	if api.eos[0].Status.Witness.Nonce != nonce || api.eos[1].Status.Witness.Nonce != "" {
		t.Errorf("witnesses %+v and %+v; want eo-a's alone", api.eos[0].Status.Witness, api.eos[1].Status.Witness)
	}
	if n := strings.Count(strings.Join(ctl.calls, "\n"), "dlg.list"); n != 1 {
		t.Errorf("%d reads of the dialogs, want 1: %q", n, ctl.calls)
	}
	if !strings.Contains(logs.String(), "record=eo-c") {
		t.Errorf("log %q, want eo-c's witness not written", logs.String())
	}
}

// A witness that is not written is tried again while the node waits, with
// no other update of its record, unless it was refused.
func TestRunRetries(t *testing.T) {
	for name, c := range map[string]struct {
		eo       v1alpha1.EndpointOwnership
		written  bool
		reads    int
		warnings []string
	}{
		"ctl reset once":    {eo: record("eo-a", 8), written: true, reads: 2},
		"set on two blocks": {eo: record("eo-a", 8, 8), warnings: []string{"SetShared"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e, ctl, api := applier(t)
				api.eos = []v1alpha1.EndpointOwnership{c.eo}
				ctl.fail["dlg.list"] = errors.New("ctl: connection reset")
				reads := 0
				onCall(ctl, "dlg.list", func() {
					if reads++; reads > 1 {
						delete(ctl.fail, "dlg.list")
					}
				})
				ctx, cancel := context.WithCancel(t.Context())
				records := make(chan controller.Ownership)
				done := make(chan error)
				go func() { done <- e.Run(ctx, records, slog.Default()) }()
				records <- controller.Ownership{Name: "eo-a", RequestNonce: nonce}
				time.Sleep(witnessWait)
				synctest.Wait()
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Errorf("Run: %v, want it canceled", err)
				}
				if w := api.eos[0].Status.Witness; (w.Nonce == nonce) != c.written || reads != c.reads || !slices.Equal(api.warnings, c.warnings) {
					t.Errorf("witness %+v after %d reads of the dialogs, warnings %q; want written %t after %d, warnings %q",
						w, reads, api.warnings, c.written, c.reads, c.warnings)
				}
			})
		})
	}
}

func TestRunWatchEnded(t *testing.T) {
	e, _, _ := applier(t)
	records := make(chan controller.Ownership)
	close(records)
	if err := e.Run(t.Context(), records, slog.Default()); err == nil || !strings.Contains(err.Error(), "watch of EndpointOwnerships ended") {
		t.Errorf("Run after the watch ended: %v, want the watch's end", err)
	}
}

// A tick fences the executor and applies set 7, whose status lags its
// spec.
func TestRunTicks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _, api := applier(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() { done <- e.Run(ctx, nil, slog.Default()) }()
		time.Sleep(tick)
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run: %v, want it canceled", err)
		}
		if a, st := api.term.Status.FenceAck, api.set.Status; a.Term != 3 || st.Revision != 4 || st.ReadBack != "Matched" {
			t.Errorf("after a tick: fenceAck %+v, set status %+v; want term 3 and revision 4 matched", a, st)
		}
	})
}

// A failure that comes back after a good tick is logged again.
func TestRunLogsReturn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, _ := applier(t)
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		// An idle tick shows the members once: the first and third fail.
		shows := 0
		onCall(ctl, "rtpengine.show", func() {
			if shows++; shows%2 == 1 {
				ctl.fail["rtpengine.show"] = errors.New("ctl: connection reset")
				return
			}
			delete(ctl.fail, "rtpengine.show")
		})
		ctx, cancel := context.WithCancel(t.Context())
		var logs bytes.Buffer
		done := make(chan error)
		go func() { done <- e.Run(ctx, nil, slog.New(slog.NewTextHandler(&logs, nil))) }()
		time.Sleep(3 * tick)
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run: %v, want it canceled", err)
		}
		if n := strings.Count(logs.String(), "kamailio not reconciled"); n != 2 || shows != 3 {
			t.Errorf("log %q after %d shows of the members; want the failure twice in three", logs.String(), shows)
		}
	})
}

// A failure that lasts is logged again a minute after its last line, with
// the ticks that failed since.
func TestRunLogsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _, api := applier(t)
		api.term.Spec.Term = 2
		ctx, cancel := context.WithCancel(t.Context())
		var logs bytes.Buffer
		done := make(chan error)
		go func() { done <- e.Run(ctx, nil, slog.New(slog.NewTextHandler(&logs, nil))) }()
		time.Sleep(tick + 2*relog)
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run: %v, want it canceled", err)
		}
		if n := strings.Count(logs.String(), "not reconciled"); n != 3 || strings.Count(logs.String(), "still not reconciled") != 2 ||
			strings.Count(logs.String(), " ticks=60\n") != 2 {
			t.Errorf("log %q after 121 failed ticks; want the failure, then again twice with ticks=60", logs.String())
		}
	})
}

// The repeat of a failure counts the ticks since the failure changed:
// from the 31st tick on, rtpengine.show fails too.
func TestRunLogsAgainAfterChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := applier(t)
		api.term.Spec.Term = 2
		shows := 0
		onCall(ctl, "rtpengine.show", func() {
			if shows++; shows == 31 {
				ctl.fail["rtpengine.show"] = errors.New("ctl: connection reset")
			}
		})
		ctx, cancel := context.WithCancel(t.Context())
		var logs bytes.Buffer
		done := make(chan error)
		go func() { done <- e.Run(ctx, nil, slog.New(slog.NewTextHandler(&logs, nil))) }()
		time.Sleep(31*tick + relog)
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run: %v, want it canceled", err)
		}
		lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
		if len(lines) != 3 || !strings.Contains(lines[2], "connection reset") || !strings.HasSuffix(lines[2], " ticks=60") {
			t.Errorf("log %q after 30 ticks of one failure and 61 of another; want three lines, the last with ticks=60", logs.String())
		}
	})
}

// A failure that each tick repeats is logged once, and again when it
// changes: from the third tick on, rtpengine.show fails too.
func TestRunLogsChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := applier(t)
		api.term.Spec.Term = 2
		shows := 0
		onCall(ctl, "rtpengine.show", func() {
			if shows++; shows == 3 {
				ctl.fail["rtpengine.show"] = errors.New("ctl: connection reset")
			}
		})
		ctx, cancel := context.WithCancel(t.Context())
		var logs bytes.Buffer
		done := make(chan error)
		go func() { done <- e.Run(ctx, nil, slog.New(slog.NewTextHandler(&logs, nil))) }()
		time.Sleep(5 * tick)
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run: %v, want it canceled", err)
		}
		if n := strings.Count(logs.String(), "kamailio not reconciled"); n != 2 || !strings.Contains(logs.String(), "connection reset") || shows != 5 {
			t.Errorf("log %q after %d reads of the members; want the term's failure once, then once with the reset", logs.String(), shows)
		}
	})
}

func TestReconcile(t *testing.T) {
	e, ctl, api := applier(t)
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a, st := api.term.Status.FenceAck, api.set.Status; a.Term != 3 || st.Revision != 4 || st.Incarnation != "tok-1" || st.ReadBack != "Matched" {
		t.Errorf("fenceAck %+v, set status %+v; want term 3 and revision 4 matched", a, st)
	}
	if k := api.epochs[0].Status.Kamailio; !k.Registered || k.SnapshotTime == "" {
		t.Errorf("RelayEpoch %+v, want it registered with a snapshot", k)
	}
	// An apply would write the status's time again.
	writes := len(ctl.writes())
	api.set.Status.Time = ""
	if err := e.reconcile(t.Context()); err != nil || len(ctl.writes()) != writes || api.set.Status.Time != "" {
		t.Errorf("reconcile with every status matched: %v, writes %q, set status %+v; want nil, no write, the status kept", err, ctl.writes()[writes:], api.set.Status)
	}
	api.set.Spec.Revision = 5
	if err := e.reconcile(t.Context()); err != nil || api.set.Status.Revision != 5 {
		t.Errorf("reconcile of revision 5: %v, set status %+v; want nil and revision 5", err, api.set.Status)
	}
	// Another incarnation's status lags too.
	api.set.Status.Incarnation = "tok-0"
	if err := e.reconcile(t.Context()); err != nil || api.set.Status.Incarnation != "tok-1" {
		t.Errorf("reconcile of a status of tok-0: %v, set status %+v; want nil and tok-1", err, api.set.Status)
	}
	// So does a write whose result was unknown: the set stays closed until
	// a read-back confirms it.
	api.set.Status.ReadBack = "Unknown"
	if err := e.reconcile(t.Context()); err != nil || api.set.Status.ReadBack != "Matched" {
		t.Errorf("reconcile of a status read back Unknown: %v, set status %+v; want it Matched", err, api.set.Status)
	}
}

// A tick after a Kamailio restart fences the new incarnation and opens it.
func TestReconcileReopens(t *testing.T) {
	e, ctl, api := applier(t)
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	clear(ctl.tables["tok"])
	ctl.shv["auth_ready"] = 0
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r, err := e.Load(); err != nil || r.Closed || ctl.shv["auth_ready"] != 1 || !slices.Equal(api.notes, []string{"Opened"}) {
		t.Errorf("record %+v, %v, auth_ready %d, notes %q; want it open", r, err, ctl.shv["auth_ready"], api.notes)
	}
}

// A tick ends a record loss on an administrator's recovery request once
// voip-controller raised the term, and opens Kamailio again.
func TestReconcileRecovers(t *testing.T) {
	e, ctl, api := lostCandidate(t)
	api.term.Spec.Recovery = v1alpha1.Recovery{UID: string(api.term.UID), Term: 3, Nonce: "n-1"}
	api.term.Spec.Term = 4
	api.set.Spec.Term, api.set.Spec.Revision = 4, 5
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r, err := e.Load(); err != nil || r.Term != 4 || r.Closed || ctl.shv["auth_ready"] != 1 || api.term.Status.Admission != "Open" {
		t.Errorf("record %+v, %v, auth_ready %d, ControlTerm status %+v; want term 4 open", r, err, ctl.shv["auth_ready"], api.term.Status)
	}
}

// A tick with nothing to do reads the ControlTerm once, lists the
// SetAuthorities and the RelayEpochs once each, and calls Kamailio at
// most nine times, but for the re-INVITE failures every reinviteEvery.
func TestReconcileIdle(t *testing.T) {
	e, ctl, api := applier(t)
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	api.termGets, api.setLists, api.lists, ctl.calls = 0, 0, 0, nil
	if err := e.reconcile(t.Context()); err != nil || api.termGets != 1 || api.setLists != 1 || api.lists != 1 || len(ctl.calls) > 10 {
		t.Errorf("idle reconcile: %v, %d gets of the ControlTerm, %d lists of SetAuthorities, %d of RelayEpochs, calls %q; want 1, 1, 1 and at most 10 calls",
			err, api.termGets, api.setLists, api.lists, ctl.calls)
	}
}

// While the ControlTerm is behind the record, a tick lists the RelayEpochs
// for the marks and for the evidence requests, and once more until the relays
// of the record are marked.
func TestReconcileBehindLists(t *testing.T) {
	e, _, api := applier(t)
	// Snapshot lists them too, every 10 s: not in these ticks.
	e.snapped = time.Now()
	api.term.Spec.Term = 2
	api.epochs[0].Status.Node.Phase = "Draining"
	store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Past: map[int32]string{7: "claim-1:" + epoch}})
	for i, want := range []int{3, 3, 2, 2} {
		api.lists, api.epochErr = 0, nil
		if i == 0 {
			api.epochErr = errors.New("etcdserver: request timed out")
		}
		_ = e.reconcile(t.Context())
		if api.lists != want {
			t.Errorf("tick %d: %d lists of RelayEpochs, want %d", i+1, api.lists, want)
		}
	}
}

// A set whose spec and status are both older than the record, as after a
// restore of the API server's data, is refused, and no longer Matched, until
// its revision passes the record's.
func TestReconcileRestoredSet(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Candidate, api.set.Spec.Revision = true, 9
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	api.set.Spec.Candidate, api.set.Spec.Revision, api.set.Status.Revision = false, 5, 5
	api.ackErr = errors.New("etcdserver: request timed out")
	if err := e.reconcile(t.Context()); !errors.Is(err, errRefused) || !errors.Is(err, api.ackErr) {
		t.Errorf("no status write: reconcile = %v, want the refusal and %v", err, api.ackErr)
	}
	api.ackErr = nil
	for range 2 {
		if err := e.reconcile(t.Context()); !errors.Is(err, errRefused) || !strings.Contains(err.Error(), "revision 5, older than the applied 9") {
			t.Errorf("reconcile: %v, want revision 5 refused", err)
		}
		checkAck(t, api, 5, "Mismatched")
	}
	if got, want := ctl.tables["cand"]["7"], "9:1:claim-1:"+epoch; got != want {
		t.Errorf("cand 7 is %q, want %q", got, want)
	}
	api.set.Spec.Revision = 10
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkAck(t, api, 10, "Matched")
	if got, want := ctl.tables["cand"]["7"], "10:0:claim-1:"+epoch; got != want {
		t.Errorf("cand 7 is %q, want %q", got, want)
	}
}

// A set of the inventory's fields alone, acknowledged at a later revision
// than the record's, is not applied again.
func TestReconcileLaterInventory(t *testing.T) {
	e, _, api := applier(t)
	store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Sets: map[int32]Applied{7: {Term: 3, Revision: 3, Content: `{"setID":7}`}}})
	api.set.Spec = v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:10.0.0.1:2223", Revision: 4}
	if err := e.reconcile(t.Context()); err != nil || api.set.Status.Revision != 4 || api.set.Status.ReadBack != "Matched" {
		t.Fatalf("reconcile = %v, status %+v; want revision 4 Matched", err, api.set.Status)
	}
	api.set.Status.Time = "unchanged"
	if err := e.reconcile(t.Context()); err != nil || api.set.Status.Time != "unchanged" {
		t.Errorf("next tick: %v, status %+v; want no new acknowledgement", err, api.set.Status)
	}
}

// A tick applies no set Apply can only refuse, so its calls to Kamailio
// do not grow with the sets: none while the record is lost, and before
// the first fence none of more than the inventory's fields.
func TestReconcileSkipsRefused(t *testing.T) {
	for name, r := range map[string]Record{
		"record lost":         {Lost: true, LostTerm: 3},
		"waiting for a fence": {Incarnation: "tok-1", FenceAbove: 3, Closed: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, ctl, api := applier(t)
			store(t, e, r)
			calls := func() int {
				ctl.calls = nil
				_ = e.reconcile(t.Context())
				return len(ctl.calls)
			}
			// Its first tick reads the relays of a lost record.
			calls()
			one := calls()
			for id := range int32(4) {
				name := fmt.Sprintf("set-%d", 20+id)
				api.sets[name] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1alpha1.SetAuthoritySpec{SetID: 20 + id,
					Member: fmt.Sprintf("udp:10.0.0.%d:2223", 20+id), Revision: 1, Term: 3, Available: true}}
			}
			if five := calls(); five != one {
				t.Errorf("%d calls to Kamailio in a tick with five sets, %d with one; want as many", five, one)
			}
		})
	}
}

// A new record waits for the leader's fence, and Kamailio stays closed,
// but a set with the inventory's fields alone is applied meanwhile.
func TestReconcileGoesOn(t *testing.T) {
	e, _, api := applier(t)
	store(t, e, Record{Incarnation: "tok-1", FenceAbove: 3, Closed: true})
	api.set.Spec = v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:10.0.0.1:2223", Revision: 1}
	if err := e.reconcile(t.Context()); err == nil || !strings.Contains(err.Error(), "waits for a fence above term 3") || api.set.Status.ReadBack != "Matched" {
		t.Errorf("reconcile before the fence: %v, set status %+v; want the wait for the fence and the set matched", err, api.set.Status)
	}
}

// A member is disabled before the executor or Kamailio waits for the relay
// of another set, wherever that is in the list.
func TestStepsDisableFirst(t *testing.T) {
	const member6, disable7 = "udp:10.0.0.6:2223", "rtpengine.enable " + member7 + " 0"
	for name, change := range map[string]func(*v1alpha1.SetAuthoritySpec){
		"not available":      off,
		"retired, available": func(s *v1alpha1.SetAuthoritySpec) { s.Disabled = true },
	} {
		t.Run(name, func(t *testing.T) {
			e, ctl, api := applier(t)
			runTick(t, e)
			e.loaded = "tok-1"
			api.sets["set-6"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-6"},
				Spec: v1alpha1.SetAuthoritySpec{SetID: 6, Member: member6, Revision: 1, Term: 3, Available: true}}
			row := Row{SetID: 6, URL: member6, Disabled: true}
			ctl.db.rows, ctl.nodes = append(ctl.db.rows, row), append(ctl.nodes, row)
			change(&api.set.Spec)
			api.set.Spec.Revision, ctl.calls = 5, nil
			pinged := false
			ping := e.ping
			e.ping = func(ctx context.Context, member string) error {
				if member == member6 && !pinged && !slices.Contains(ctl.writes(), disable7) {
					t.Errorf("writes %q before the ping of set 6, want %q", ctl.writes(), disable7)
				}
				pinged = pinged || member == member6
				return ping(ctx, member)
			}
			runTick(t, e)
			if !pinged {
				t.Error("the executor did not ping set 6")
			}
			// Reloaded by hand, set 7 is enabled, and Kamailio disabled set 6 for a while.
			runTick(t, e)
			for i := range ctl.nodes {
				ctl.nodes[i].Disabled = false
			}
			ctl.idle[member6], ctl.calls = true, nil
			runTick(t, e)
			if want := []string{disable7, "rtpengine.enable " + member6 + " 1"}; !slices.Equal(ctl.writes(), want) {
				t.Errorf("writes %q, want %q", ctl.writes(), want)
			}
		})
	}
}

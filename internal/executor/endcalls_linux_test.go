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
	"crypto/md5"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// ender returns an applier whose set 7 was applied drained, at revision 4.
func ender(t *testing.T) (*Executor, *fakeCtl, *fakeAPI) {
	t.Helper()
	e, ctl, api := applier(t)
	api.set.Spec.Registered, api.set.Spec.Drained = true, true
	api.epochs[0].Status.Kamailio = v1alpha1.RelayKamailioStatus{Registered: true, Token: "tok-1"}
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	ctl.calls = nil
	return e, ctl, api
}

// checkEnd fails unless set 7's status reports request 1 with result.
func checkEnd(t *testing.T, api *fakeAPI, result, reason string) {
	t.Helper()
	if st := api.set.Status.EndCalls; st.EndCalls != 1 || st.Epoch != epoch || st.Result != result || st.Reason != reason || st.Time == "" {
		t.Errorf("end calls status %+v, want request 1 of %s, %s %q", st, epoch, result, reason)
	}
}

func TestApplyEndCalls(t *testing.T) {
	e, ctl, api := ender(t)
	// A call that stays up keeps the request in progress.
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(3, 3, tuple7)}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if got := ctl.tables["endc"]["7:claim-1:"+epoch]; got != "1" {
		t.Errorf("endc of the tuple is %q, want 1", got)
	}
	checkAck(t, api, 5, "Matched")
	checkEnd(t, api, "InProgress", "")
	r, _ := e.Load()
	begun := r.Ends[7].Begun

	// The same request again neither begins anew nor marks again.
	api.set.Status = v1alpha1.SetAuthorityStatus{}
	ctl.calls = nil
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	checkAck(t, api, 5, "Matched")
	checkEnd(t, api, "InProgress", "")
	if r, _ := e.Load(); !r.Ends[7].Begun.Equal(begun) || len(ctl.writes()) != 0 {
		t.Errorf("begun %v, writes %q; want %v and none", r.Ends[7].Begun, ctl.writes(), begun)
	}
}

// A mark that does not read back leaves the revision pending; the next
// apply marks again.
func TestApplyEndCallsUnmarked(t *testing.T) {
	e, ctl, api := ender(t)
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(3, 3, tuple7)}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	onCall(ctl, "htable.sets endc", func() { ctl.lose = true })
	if err := e.Apply(t.Context(), 7); err == nil {
		t.Fatal("an unmarked end of calls was applied")
	}
	checkAck(t, api, 5, "Mismatched")
	if r, _ := e.Load(); !r.Sets[7].Pending {
		t.Errorf("record of set 7: %+v, want pending", r.Sets[7])
	}
	ctl.hook, ctl.lose = nil, false
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	checkAck(t, api, 5, "Matched")
	if got := ctl.tables["endc"]["7:claim-1:"+epoch]; got != "1" {
		t.Errorf("endc of the tuple is %q, want 1", got)
	}
}

func TestApplyEndCallsCandidate(t *testing.T) {
	e, ctl, api := ender(t)
	api.set.Spec.Revision, api.set.Spec.EndCalls, api.set.Spec.Drained = 5, 1, false
	api.set.Spec.Candidate = true
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	checkAck(t, api, 5, "Matched")
	checkEnd(t, api, "Refused", "Candidate")
	if len(ctl.tables["endc"]) != 0 {
		t.Errorf("endc %v, want empty", ctl.tables["endc"])
	}
}

// tuple7 is the tuple of set 7's epoch.
const tuple7 = "7:claim-1:" + epoch

// endDialog is a dialog of tuple t in state, with h_id id, Call-ID c<id>
// and the caller's CSeq 007. As Kamailio 6.1.6 does, it lists no
// variables in state 5.
func endDialog(state, id int32, t string) binrpc.Value {
	d := dialog(state)
	if state != 5 {
		d = dialog(state, "dra", t+":1765560000.1:r")
	}
	d.Members = append(d.Members, binrpc.Value{Kind: binrpc.Int, Name: "h_id", Int: id},
		binrpc.Value{Kind: binrpc.Str, Name: "call-id", Str: fmt.Sprintf("c%d", id)},
		binrpc.Value{Kind: binrpc.Struct, Name: "caller", Members: []binrpc.Value{{Kind: binrpc.Str, Name: "cseq", Str: "007"}}})
	return d
}

// round runs a round of set 7's end of calls.
func round(t *testing.T, e *Executor) {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	r, err := e.load()
	if err == nil {
		_, err = e.endRound(t.Context(), &r, 7)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// checkEnds fails unless ctl's calls that end calls are want, and clears
// its calls.
func checkEnds(t *testing.T, ctl *fakeCtl, want ...string) {
	t.Helper()
	var got []string
	for _, c := range ctl.calls {
		if strings.HasPrefix(c, "tm.cancel") || strings.HasPrefix(c, "dlg.end_dlg") {
			got = append(got, c)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	ctl.calls = nil
}

// The first round cancels the INVITE of each unanswered call of the tuple
// and ends each established one, once; a call that waits for its ACK is
// ended when the ACK comes. Other tuples' calls stay.
func TestEndCallsRound(t *testing.T) {
	e, ctl, api := ender(t)
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(1, 1, tuple7), endDialog(2, 2, tuple7), endDialog(3, 3, tuple7),
		endDialog(4, 4, tuple7), endDialog(5, 5, tuple7), endDialog(4, 6, "7:claim-1:"+strings.Repeat("f", 32)),
		endDialog(4, 7, "8:claim-1:"+epoch)}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	checkAck(t, api, 5, "Matched")
	checkEnds(t, ctl, "tm.cancel c1 007", "tm.cancel c2 007", "dlg.end_dlg 1 4")
	round(t, e)
	checkEnds(t, ctl)
	ctl.reply["dlg.list"][2] = endDialog(4, 3, tuple7)
	round(t, e)
	checkEnds(t, ctl, "dlg.end_dlg 1 3")
}

// An unanswered call is ended by RPC 8 s after its cancel; one answered
// after it 8 s after the answer, and one waiting for its ACK after 32 s.
func TestEndCallsWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := ender(t)
		dialogs := []binrpc.Value{endDialog(1, 1, tuple7), endDialog(2, 2, tuple7), endDialog(3, 3, tuple7)}
		ctl.reply["dlg.list"] = dialogs
		api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
		if err := e.Apply(t.Context(), 7); err != nil {
			t.Fatal(err)
		}
		checkEnds(t, ctl, "tm.cancel c1 007", "tm.cancel c2 007")
		time.Sleep(7 * time.Second)
		dialogs[0] = endDialog(4, 1, tuple7)
		round(t, e)
		checkEnds(t, ctl)
		time.Sleep(time.Second)
		round(t, e)
		checkEnds(t, ctl, "dlg.end_dlg 1 2")
		time.Sleep(7 * time.Second)
		round(t, e)
		checkEnds(t, ctl, "dlg.end_dlg 1 1")
		time.Sleep(16 * time.Second)
		round(t, e)
		checkEnds(t, ctl)
		time.Sleep(time.Second)
		round(t, e)
		checkEnds(t, ctl, "dlg.end_dlg 1 3")
	})
}

// A call ended by RPC before an answer is Done once it leaves the list,
// 128 s after the RPC.
func TestEndCallsRPCLingers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := ender(t)
		ctl.reply["dlg.list"] = []binrpc.Value{endDialog(2, 2, tuple7)}
		api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
		if err := e.Apply(t.Context(), 7); err != nil {
			t.Fatal(err)
		}
		time.Sleep(8 * time.Second)
		round(t, e)
		checkEnds(t, ctl, "tm.cancel c2 007", "dlg.end_dlg 1 2")
		ctl.reply["dlg.list"] = []binrpc.Value{endDialog(5, 2, tuple7)}
		for range 128 {
			time.Sleep(time.Second)
			round(t, e)
		}
		if st := status(t, e); st.Result != "InProgress" {
			t.Errorf("status %+v with the call listed, want InProgress", st)
		}
		ctl.reply["dlg.list"] = nil
		round(t, e)
		if st := status(t, e); st.Result != "Done" || st.Ended != 1 {
			t.Errorf("status %+v, want Done with one ended", st)
		}
	})
}

// A dlg.end_dlg that failed is sent again; a tm.cancel whose transaction
// is gone is done, and one with another fault 400 is sent again.
func TestEndCallsRetry(t *testing.T) {
	e, ctl, api := ender(t)
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(2, 2, tuple7), endDialog(4, 4, tuple7)}
	ctl.fail["dlg.end_dlg"] = errors.New("ctl: i/o timeout")
	ctl.fail["tm.cancel"] = &binrpc.Fault{Code: 400, Message: "Transaction not found"}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.Apply(t.Context(), 7); err == nil {
		t.Error("Apply: no error, want the failed dlg.end_dlg")
	}
	checkAck(t, api, 5, "Matched")
	checkEnds(t, ctl, "tm.cancel c2 007", "dlg.end_dlg 1 4")
	clear(ctl.fail)
	round(t, e)
	checkEnds(t, ctl, "dlg.end_dlg 1 4")

	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(1, 1, tuple7)}
	ctl.fail["tm.cancel"] = &binrpc.Fault{Code: 400, Message: "Callid and CSeq expected as parameters"}
	if err := e.EndCalls(t.Context()); err == nil {
		t.Error("EndCalls: no error, want the tm.cancel that failed")
	}
	clear(ctl.fail)
	round(t, e)
	checkEnds(t, ctl, "tm.cancel c1 007", "tm.cancel c1 007")
}

// status returns the status of set 7's end of calls in e's record.
func status(t *testing.T, e *Executor) v1alpha1.EndCallsStatus {
	t.Helper()
	r, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	return r.Ends[7].Status
}

// The request is Done once each call it acted on has ended, a call ended
// before an answer once it left the table, and then the mark goes. A
// call that had ended before counts nowhere.
func TestEndCallsDone(t *testing.T) {
	e, ctl, api := ender(t)
	dialogs := []binrpc.Value{endDialog(2, 2, tuple7), endDialog(4, 4, tuple7), endDialog(5, 5, tuple7)}
	ctl.reply["dlg.list"] = dialogs
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if st := api.set.Status.EndCalls; st.Result != "InProgress" || st.Establishing != 1 || st.Established != 1 || st.Ended != 0 {
		t.Errorf("status after the first round %+v, want InProgress with one establishing and one established", st)
	}
	dialogs[0], dialogs[1] = endDialog(5, 2, tuple7), endDialog(5, 4, tuple7)
	round(t, e)
	if st := status(t, e); st.Result != "InProgress" || st.Early != 1 || st.Ended != 1 || ctl.tables["endc"][tuple7] == "" {
		t.Errorf("status %+v, endc %v; want InProgress with one early and one ended, and the mark", st, ctl.tables["endc"])
	}
	ctl.reply["dlg.list"] = dialogs[1:]
	round(t, e)
	if st := status(t, e); st.Result != "Done" || st.Early != 0 || st.Ended != 2 || len(ctl.tables["endc"]) != 0 {
		t.Errorf("status %+v, endc %v; want Done with two ended, and no mark", st, ctl.tables["endc"])
	}
}

// A mark that could not be removed keeps the request in progress.
func TestEndCallsMarkStays(t *testing.T) {
	e, ctl, api := ender(t)
	ctl.fail["htable.delete"] = errors.New("ctl: i/o timeout")
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.Apply(t.Context(), 7); err == nil {
		t.Error("Apply: no error, want the failed htable.delete")
	}
	if st := status(t, e); st.Result != "InProgress" {
		t.Errorf("status %+v, want InProgress", st)
	}
	clear(ctl.fail)
	round(t, e)
	if st := status(t, e); st.Result != "Done" || len(ctl.tables["endc"]) != 0 {
		t.Errorf("status %+v, endc %v; want Done and no mark", st, ctl.tables["endc"])
	}
}

// A call still up at endBound makes the request Incomplete, and the mark
// stays for Kamailio's short timeout.
func TestEndCallsTimedOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := ender(t)
		ctl.reply["dlg.list"] = []binrpc.Value{endDialog(4, 4, tuple7)}
		api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
		if err := e.Apply(t.Context(), 7); err != nil {
			t.Fatal(err)
		}
		time.Sleep(endBound - time.Second)
		round(t, e)
		if st := status(t, e); st.Result != "InProgress" {
			t.Errorf("status a second before endBound %+v, want InProgress", st)
		}
		time.Sleep(time.Second)
		round(t, e)
		if st := status(t, e); st.Result != "Incomplete" || st.Reason != "TimedOut" || st.Established != 1 || ctl.tables["endc"][tuple7] != "1" {
			t.Errorf("status at endBound %+v, endc %v; want Incomplete, TimedOut, one established, and the mark", st, ctl.tables["endc"])
		}
	})
}

// endedUnread returns ender's executor after its first round on an
// established call, which then ends, with each read of a caller's side
// failing.
func endedUnread(t *testing.T) (*Executor, *fakeCtl) {
	t.Helper()
	e, ctl, api := ender(t)
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(4, 4, tuple7)}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	ctl.reply["dlg.list"] = []binrpc.Value{}
	failOn(ctl, "htable.get ans", errors.New("ctl: i/o timeout"))
	return e, ctl
}

// A round past the bound whose calls all ended, but whose callers' sides
// it could not read, makes the request Incomplete; with no call up, the
// mark goes.
func TestEndCallsTimedOutNoneUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl := endedUnread(t)
		time.Sleep(endBound)
		e.mu.Lock()
		r, _ := e.load()
		_, err := e.endRound(t.Context(), &r, 7)
		e.mu.Unlock()
		if st := status(t, e); err == nil || st.Result != "Incomplete" || st.Reason != "TimedOut" || st.Ended != 1 || len(ctl.tables["endc"]) != 0 {
			t.Errorf("round: %v, status %+v, endc %v; want the read's error, Incomplete, TimedOut, one ended, and no mark", err, st, ctl.tables["endc"])
		}
	})
}

// A tick that finds the bound passed makes the request Incomplete before
// any round, and keeps the mark, also with no call up.
func TestEndCallsBoundKeepsMark(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl := endedUnread(t)
		for range endBound / time.Second {
			time.Sleep(time.Second)
			_ = e.EndCalls(t.Context())
		}
		if st := status(t, e); st.Result != "Incomplete" || st.Reason != "TimedOut" || st.Ended != 1 || ctl.tables["endc"][tuple7] != "1" {
			t.Errorf("status %+v, endc %v; want Incomplete, TimedOut, one ended, and the mark", st, ctl.tables["endc"])
		}
	})
}

// Each tick carries the request one round on and reports it.
func TestEndCallsTicks(t *testing.T) {
	e, ctl, api := ender(t)
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(4, 4, tuple7)}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkEnds(t, ctl, "dlg.end_dlg 1 4")
	checkEnd(t, api, "InProgress", "")
	ctl.reply["dlg.list"] = nil
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkEnd(t, api, "Done", "")
	if st := api.set.Status.EndCalls; st.Ended != 1 || len(ctl.tables["endc"]) != 0 {
		t.Errorf("status %+v, endc %v; want one ended and no mark", st, ctl.tables["endc"])
	}
}

// A restarted executor goes on with the request without ending a call
// again.
func TestEndCallsExecutorRestart(t *testing.T) {
	e, ctl, api := ender(t)
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(2, 2, tuple7), endDialog(4, 4, tuple7)}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkEnds(t, ctl, "tm.cancel c2 007", "dlg.end_dlg 1 4")
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e, err := Open(e.dir, ctl, ctl.db, e.kube)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkEnds(t, ctl)
	checkEnd(t, api, "InProgress", "")
}

// A request whose set went to another epoch stops, and the new epoch's
// calls stay up.
func TestEndCallsSuperseded(t *testing.T) {
	e, ctl, api := ender(t)
	next := strings.Repeat("f", 32)
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(4, 4, tuple7), endDialog(4, 5, "7:claim-2:"+next)}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkEnds(t, ctl, "dlg.end_dlg 1 4")
	s := &api.set.Spec
	s.Revision, s.ClaimUID, s.Epoch, s.EndCalls, s.Drained = 6, "claim-2", next, 0, false
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkEnds(t, ctl)
	checkEnd(t, api, "Superseded", "EpochChanged")
}

// A request begun before Kamailio restarted is Incomplete: the new
// incarnation gets neither the mark nor an end. The next request ends the
// reloaded call by the id it reads now.
func TestEndCallsKamailioRestart(t *testing.T) {
	e, ctl, api := ender(t)
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(3, 3, tuple7)}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkEnd(t, api, "InProgress", "")
	clear(ctl.tables["tok"])
	clear(ctl.tables["endc"])
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(4, 9, tuple7)}
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkEnds(t, ctl)
	checkEnd(t, api, "Incomplete", "KamailioRestart")
	if len(ctl.tables["endc"]) != 0 || api.set.Status.Incarnation == "tok-1" {
		t.Errorf("endc %v, status %+v; want no mark and the new incarnation's status", ctl.tables["endc"], api.set.Status)
	}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 6, 2
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkEnds(t, ctl, "dlg.end_dlg 1 9")
	if got := ctl.tables["endc"][tuple7]; got != "2" {
		t.Errorf("endc of the tuple is %q, want 2", got)
	}
	ctl.reply["dlg.list"] = nil
	for _, c := range []struct{ phase, result, reason string }{{"Draining", "InProgress", "RelayNotDrained"}, {"DrainComplete", "Done", ""}} {
		api.epochs[0].Status.Node.Phase = c.phase
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		if st := api.set.Status.EndCalls; st.Result != c.result || st.Reason != c.reason || st.Ended != 1 {
			t.Errorf("%s relay: status %+v, want %s %q with one ended", c.phase, st, c.result, c.reason)
		}
	}
}

// Ticks after Apply's first round end an unanswered call 8 s after its
// cancel and one that waits for its ACK after 32 s, once each.
func TestEndCallsLaterRounds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := ender(t)
		ctl.reply["dlg.list"] = []binrpc.Value{endDialog(2, 2, tuple7), endDialog(3, 3, tuple7)}
		api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
		if err := e.Apply(t.Context(), 7); err != nil {
			t.Fatal(err)
		}
		checkEnds(t, ctl, "tm.cancel c2 007")
		for range 40 {
			time.Sleep(time.Second)
			if err := e.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		checkEnds(t, ctl, "dlg.end_dlg 1 2", "dlg.end_dlg 1 3")
	})
}

// A request whose set never closes for a read is Incomplete at endBound.
func TestEndCallsUnreadTimedOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := ender(t)
		ctl.tables["admb"]["7"] = "1"
		api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
		if err := e.Apply(t.Context(), 7); err != nil {
			t.Fatal(err)
		}
		for range endBound / time.Second {
			time.Sleep(time.Second)
			if err := e.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		checkEnd(t, api, "Incomplete", "TimedOut")
	})
}

// Kamailio lists a dialog in state 5 without its variables: one the
// request canceled keeps it in progress until it leaves the table.
func TestEndCallsEndedNoVariables(t *testing.T) {
	e, ctl, api := ender(t)
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(2, 2, tuple7)}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(5, 2, tuple7)}
	round(t, e)
	if st := status(t, e); st.Result != "InProgress" || st.Early != 1 || ctl.tables["endc"][tuple7] == "" {
		t.Errorf("status %+v, endc %v; want InProgress with one early call, and the mark", st, ctl.tables["endc"])
	}
}

// A round stops at an RPC without an answer: Kamailio may have restarted,
// and the ids it read may name other calls now.
func TestEndCallsRestartMidRound(t *testing.T) {
	e, ctl, api := ender(t)
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(1, 1, tuple7), endDialog(4, 4, tuple7)}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	onCall(ctl, "tm.cancel", func() {
		ctl.tables["tok"]["token"] = "tok-2"
		ctl.fail["tm.cancel"] = errors.New("binrpc: tm.cancel: EOF")
	})
	if err := e.Apply(t.Context(), 7); err == nil {
		t.Error("Apply: no error, want the tm.cancel without an answer")
	}
	checkEnds(t, ctl, "tm.cancel c1 007")
	if st := status(t, e); st.Result != "InProgress" {
		t.Errorf("status %+v, want InProgress", st)
	}
}

// answeredLater gives ender's set 7 a request whose first round finds a
// call waiting for its ACK, which then comes: the next round ends it.
func answeredLater(t *testing.T) (*Executor, *fakeCtl) {
	t.Helper()
	e, ctl, api := ender(t)
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(3, 3, tuple7)}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(4, 3, tuple7)}
	ctl.calls = nil
	return e, ctl
}

// A round ends nothing unless its read is of the request's incarnation,
// before and after the dialog list, and of the set closed.
func TestEndCallsReadRefused(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*fakeCtl)
	}{
		{"token before", func(ctl *fakeCtl) {
			ctl.tables["tok"]["token"] = "tok-2"
			onCall(ctl, "htable.dump", func() { ctl.tables["tok"]["token"] = "tok-1" })
		}},
		{"token after", func(ctl *fakeCtl) { onCall(ctl, "dlg.list", func() { ctl.tables["tok"]["token"] = "tok-2" }) }},
		{"admission open", func(ctl *fakeCtl) { ctl.tables["admb"]["7"] = "1" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl := answeredLater(t)
			c.change(ctl)
			round(t, e)
			checkEnds(t, ctl)
		})
	}
}

// A round marks the tuple again, and takes a dialog that is gone as
// ended.
func TestEndCallsRoundMarksAgain(t *testing.T) {
	e, ctl := answeredLater(t)
	clear(ctl.tables["endc"])
	ctl.fail["dlg.end_dlg"] = &binrpc.Fault{Code: 404, Message: "Dialog not found"}
	round(t, e)
	checkEnds(t, ctl, "dlg.end_dlg 1 3")
	clear(ctl.fail)
	round(t, e)
	checkEnds(t, ctl)
	if got := ctl.tables["endc"][tuple7]; got != "1" {
		t.Errorf("endc of the tuple is %q, want 1", got)
	}
}

// The first request of a new epoch begins anew, though its number is the
// one of the last epoch's request.
func TestEndCallsNextEpoch(t *testing.T) {
	e, ctl, api := ender(t)
	next := strings.Repeat("f", 32)
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(4, 5, "7:claim-2:"+next)}
	s := &api.set.Spec
	s.Revision, s.ClaimUID, s.Epoch, s.EndCalls = 6, "claim-2", next, 1
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkEnds(t, ctl, "dlg.end_dlg 1 5")
	if st := api.set.Status.EndCalls; st.Epoch != next || st.Result != "InProgress" {
		t.Errorf("status %+v, want the request of epoch %s in progress", st, next)
	}
}

// The request is in the record before its mark is written.
func TestApplyEndCallsRecordedFirst(t *testing.T) {
	e, ctl, api := ender(t)
	onCall(ctl, "htable.sets endc", func() { ctl.fail["htable.sets"] = errors.New("ctl: i/o timeout") })
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.Apply(t.Context(), 7); err == nil {
		t.Fatal("Apply: no error, want the failed mark")
	}
	if r, err := e.Load(); err != nil || r.Ends[7].EndCalls != 1 {
		t.Errorf("record %+v, %v; want request 1 of set 7", r.Ends, err)
	}
}

// twoEnds returns an executor with requests in progress on sets 7 and 8,
// each with a call waiting for its ACK.
func twoEnds(t *testing.T) (*Executor, *fakeCtl) {
	t.Helper()
	e, ctl, api := ender(t)
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(3, 3, tuple7)}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	s8 := api.set.DeepCopy()
	s8.Name, s8.Spec.SetID = "set-8", 8
	api.sets["set-8"] = s8
	r, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	r.Ends[8] = r.Ends[7]
	store(t, e, r)
	ctl.calls = nil
	return e, ctl
}

// A tick ends at an RPC without an answer: Kamailio may have restarted,
// and the next set's mark would go to the new incarnation.
func TestEndCallsRestartStopsTick(t *testing.T) {
	e, ctl := twoEnds(t)
	// Kamailio restarts as set 7's mark goes out, and answers again then.
	restarted := false
	ctl.hook = func() {
		delete(ctl.fail, "htable.sets")
		if !restarted && strings.HasPrefix(ctl.calls[len(ctl.calls)-1], "htable.sets endc 7:") {
			restarted = true
			clear(ctl.tables["tok"])
			clear(ctl.tables["endc"])
			ctl.fail["htable.sets"] = errors.New("binrpc: htable.sets: EOF")
		}
	}
	if err := e.EndCalls(t.Context()); err == nil {
		t.Error("EndCalls: no error, want the htable.sets without an answer")
	}
	if err := e.EndCalls(t.Context()); err != nil {
		t.Logf("second tick: %v", err)
	}
	if len(ctl.tables["endc"]) != 0 {
		t.Errorf("endc %v in the new incarnation, want none", ctl.tables["endc"])
	}
}

// A tick waits for at most one RPC that gets no answer.
func TestEndCallsHangStopsTick(t *testing.T) {
	e, ctl := twoEnds(t)
	n := 0
	onCall(ctl, "htable.sets endc", func() {
		n++
		ctl.fail["htable.sets"] = errors.New("binrpc: htable.sets: i/o timeout")
	})
	if err := e.EndCalls(t.Context()); err == nil || n != 1 {
		t.Errorf("EndCalls: %v after %d marks without an answer, want an error after 1", err, n)
	}
}

// A round marks nothing unless Kamailio is still the request's
// incarnation.
func TestEndCallsMarkOnlyInIncarnation(t *testing.T) {
	e, ctl := answeredLater(t)
	clear(ctl.tables["endc"])
	ctl.tables["tok"]["token"] = "tok-2"
	round(t, e)
	if len(ctl.tables["endc"]) != 0 {
		t.Errorf("endc %v under another token, want none", ctl.tables["endc"])
	}
}

// A request whose mark never reads back, so that Apply never acknowledges
// its revision, is Incomplete at endBound.
func TestEndCallsUnackedTimedOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := ender(t)
		onCall(ctl, "htable.sets endc", func() { ctl.lose = true })
		api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
		// The first tick begins it.
		for range endBound/time.Second + 1 {
			time.Sleep(time.Second)
			_ = e.reconcile(t.Context())
		}
		if st := status(t, e); st.Result != "Incomplete" || st.Reason != "TimedOut" {
			t.Errorf("status %+v, want Incomplete, TimedOut", st)
		}
	})
}

// While dlg.list fails, no call counts as ended.
func TestEndCallsNotListed(t *testing.T) {
	e, ctl := answeredLater(t)
	round(t, e)
	checkEnds(t, ctl, "dlg.end_dlg 1 3")
	errRead := errors.New("ctl: i/o timeout")
	ctl.fail["dlg.list"] = errRead
	if err := e.EndCalls(t.Context()); !errors.Is(err, errRead) || status(t, e).Result != "InProgress" {
		t.Errorf("EndCalls: %v, status %+v; want %v, InProgress", err, status(t, e), errRead)
	}
}

// A tick runs no round while the record is behind the ControlTerm's term,
// the set's spec is of another term than the record's or not acknowledged in
// this incarnation, or for another ControlTerm.
func TestEndCallsOtherTerm(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*Executor, *fakeAPI)
	}{
		{"record behind", func(e *Executor, _ *fakeAPI) {
			r, _ := e.Load()
			r.TermBehind, r.BehindTerm = true, 2
			store(t, e, r)
		}},
		{"spec of another term", func(_ *Executor, api *fakeAPI) {
			api.set.Spec.Term, api.set.Status.Term = 4, 4
		}},
		{"status of another term", func(_ *Executor, api *fakeAPI) { api.set.Status.Term = 2 }},
		{"status of another revision", func(_ *Executor, api *fakeAPI) { api.set.Status.Revision = 4 }},
		{"status of another incarnation", func(_ *Executor, api *fakeAPI) { api.set.Status.Incarnation = "tok-0" }},
		{"status not Matched", func(_ *Executor, api *fakeAPI) { api.set.Status.ReadBack = "Mismatched" }},
		{"another ControlTerm", func(_ *Executor, api *fakeAPI) { api.term.UID = "uid-2" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl := answeredLater(t)
			api := e.kube.SetAuthorities.(fakeSets).fakeAPI
			c.change(e, api)
			if err := e.EndCalls(t.Context()); err != nil {
				t.Fatal(err)
			}
			checkEnds(t, ctl)
		})
	}
}

// A request's result is recorded, and a tick leaves a finished request
// alone while another is in progress.
func TestEndCallsFinishedStays(t *testing.T) {
	e, ctl := twoEnds(t)
	r, _ := e.Load()
	end := r.Ends[7]
	end.Status.Result = "Done"
	r.Ends[7] = end
	store(t, e, r)
	api := e.kube.SetAuthorities.(fakeSets).fakeAPI
	api.sets["set-8"].Spec.Epoch = strings.Repeat("f", 32)
	if err := e.EndCalls(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, c := range ctl.calls {
		if strings.HasPrefix(c, "htable.sets endc 7:") {
			t.Errorf("a tick marked set 7's finished request again: %q", c)
		}
	}
	if r, _ := e.Load(); r.Ends[8].Status.Result != "Superseded" {
		t.Errorf("record of set 8's request: %+v, want Superseded", r.Ends[8].Status)
	}
}

// A request whose calls all ended is Incomplete when a caller got a 2xx
// but no BYE, and the mark goes. A call still up, a caller's side that
// could not be read and a mark that could not be removed keep it in
// progress, while each caller not told counts once.
func TestEndCallsCallerNotTold(t *testing.T) {
	e, ctl, api := ender(t)
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(4, 4, tuple7), endDialog(4, 5, tuple7), endDialog(4, 7, tuple7), endDialog(4, 6, tuple7)}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	h := func(call string) string { return fmt.Sprintf("%x", md5.Sum([]byte(call))) }
	ctl.tables["ans"] = map[string]string{h("c4") + ":tc": "1", h("c5") + ":tc": "1", h("c6") + ":tc": "1", h("c7") + ":tc": "1"}
	ctl.tables["evd"] = map[string]string{h("c4") + ":ep": tuple7 + ":1.1:c4", h("c5") + ":ep": tuple7 + ":1.1:c5",
		h("c5") + ":qc": ":2=1:", h("c6") + ":ep": "s", h("c7") + ":ep": tuple7 + ":1.1:c7"}
	ctl.reply["dlg.list"] = ctl.reply["dlg.list"][3:]
	round(t, e)
	round(t, e)
	if st := status(t, e); st.Result != "InProgress" || st.CallerNotTold != 2 || st.Ended != 3 {
		t.Errorf("status with c6 up %+v, want InProgress, CallerNotTold 2 of 3 ended", st)
	}
	ctl.reply["dlg.list"] = nil
	// Only the reads of the callers' sides fail.
	failOn(ctl, "htable.get ans", errors.New("ctl: i/o timeout"))
	e.mu.Lock()
	r, _ := e.load()
	_, err := e.endRound(t.Context(), &r, 7)
	e.mu.Unlock()
	if st := status(t, e); err == nil || st.Result != "InProgress" {
		t.Errorf("round with the caller's side unread: %v, status %+v; want an error and InProgress", err, st)
	}
	ctl.hook = nil
	clear(ctl.fail)
	ctl.fail["htable.delete"] = errors.New("ctl: i/o timeout")
	if err := e.EndCalls(t.Context()); err == nil {
		t.Error("EndCalls: no error, want the failed htable.delete")
	}
	if st := status(t, e); st.Result != "InProgress" || st.Reason != "" {
		t.Errorf("status with the mark left %+v, want InProgress with no reason", st)
	}
	clear(ctl.fail)
	round(t, e)
	if st := status(t, e); st.Result != "Incomplete" || st.Reason != "CallerNotTold" || st.CallerNotTold != 2 || st.Ended != 4 ||
		len(ctl.tables["endc"]) != 0 {
		t.Errorf("status %+v, endc %v; want Incomplete, CallerNotTold 2 of 4 ended, and no mark", st, ctl.tables["endc"])
	}
}

// What a round reads of the callers' sides after Kamailio restarted does
// not settle the request.
func TestEndCallsCallerReadRestart(t *testing.T) {
	e, ctl, api := ender(t)
	ctl.reply["dlg.list"] = []binrpc.Value{endDialog(4, 4, tuple7)}
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	ctl.reply["dlg.list"] = nil
	onCall(ctl, "htable.get ans", func() { ctl.tables["tok"]["token"] = "tok-2" })
	round(t, e)
	if st := status(t, e); st.Result != "InProgress" || len(ctl.tables["endc"]) == 0 {
		t.Errorf("status %+v, endc %v; want InProgress and the mark", st, ctl.tables["endc"])
	}
}

// A request begun after Kamailio restarted since the relay's registration
// is not Done before the relay has drained: Kamailio lost the calls that
// were not answered.
func TestEndCallsRelayHolds(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*fakeAPI)
		result string
	}{
		{"same incarnation", func(*fakeAPI) {}, "Done"},
		{"restarted, draining", func(a *fakeAPI) { a.epochs[0].Status.Kamailio.Token = "tok-0" }, "InProgress"},
		{"token not known", func(a *fakeAPI) { a.epochs[0].Status.Kamailio.Token = "" }, "InProgress"},
		{"restarted, drained", func(a *fakeAPI) {
			a.epochs[0].Status.Kamailio.Token, a.epochs[0].Status.Node.Phase = "tok-0", "DrainComplete"
		}, "Done"},
		{"restarted, ended", func(a *fakeAPI) {
			a.epochs[0].Status.Kamailio.Token, a.epochs[0].Status.Node.Phase = "tok-0", "Ended"
		}, "Done"},
		{"restarted, quarantined", func(a *fakeAPI) {
			a.epochs[0].Status.Kamailio.Token, a.epochs[0].Status.Node.Phase = "tok-0", "Quarantined"
		}, "InProgress"},
		{"restarted, drained on one of two nodes", func(a *fakeAPI) {
			a.epochs[0].Status.Kamailio.Token = "tok-0"
			a.epochs = append(a.epochs, a.epochs[0])
			a.epochs[0].Status.Node.Phase, a.epochs[1].Spec.Node = "DrainComplete", "worker-b"
		}, "InProgress"},
		{"RelayEpoch of another epoch", func(a *fakeAPI) { a.epochs[0].Spec.Epoch = strings.Repeat("f", 32) }, "InProgress"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl, api := ender(t)
			api.epochs[0].Status.Node.Phase = "Draining"
			c.change(api)
			api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
			if err := e.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			reason := ""
			if c.result == "InProgress" {
				reason = "RelayNotDrained"
			}
			checkEnd(t, api, c.result, reason)
			if marked := ctl.tables["endc"][tuple7] != ""; marked != (c.result == "InProgress") {
				t.Errorf("endc %v with %s", ctl.tables["endc"], c.result)
			}
		})
	}
}

// A request whose relay has not drained by the bound says so, and its
// status changes only then.
func TestEndCallsRelayHoldsBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _, api := ender(t)
		api.epochs[0].Status.Kamailio.Token = "tok-0"
		api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		begun := api.set.Status.EndCalls
		time.Sleep(endBound - time.Second)
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		if st := api.set.Status.EndCalls; st != begun {
			t.Errorf("status a second before endBound %+v, want %+v as at the first round", st, begun)
		}
		time.Sleep(time.Second)
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		checkEnd(t, api, "Incomplete", "RelayNotDrained")
	})
}

// A request whose RelayEpochs cannot be read is not Done.
func TestEndCallsRelayUnread(t *testing.T) {
	e, _, api := ender(t)
	api.listErr = errors.New("the API server is away")
	api.set.Spec.Revision, api.set.Spec.EndCalls = 5, 1
	if err := e.Apply(t.Context(), 7); !errors.Is(err, api.listErr) {
		t.Errorf("Apply = %v, want %v", err, api.listErr)
	}
	checkEnd(t, api, "InProgress", "RelayNotDrained")
	api.listErr = nil
	round(t, e)
	if st := status(t, e); st.Result != "Done" {
		t.Errorf("status %+v, want Done", st)
	}
}

// RelayEpochs that cannot be read stop no tick: the request that waits for
// its relay reports so, and the next set gets its round.
func TestEndCallsRelayUnreadNextSet(t *testing.T) {
	e, ctl := twoEnds(t)
	api := e.kube.RelayEpochs.(fakeEpochs).fakeAPI
	ctl.reply["dlg.list"], api.listErr = nil, errors.New("the API server is away")
	if err := e.EndCalls(t.Context()); !errors.Is(err, api.listErr) {
		t.Errorf("EndCalls = %v, want %v", err, api.listErr)
	}
	checkEnd(t, api, "InProgress", "RelayNotDrained")
	if got := ctl.tables["endc"]["8:claim-1:"+epoch]; got != "1" {
		t.Errorf("endc of set 8 is %q, want 1", got)
	}
}

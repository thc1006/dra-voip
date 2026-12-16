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
// and the caller's CSeq 007.
func endDialog(state, id int32, t string) binrpc.Value {
	d := dialog(state, "dra", t+":1765560000.1:r")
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
		err = e.endRound(t.Context(), &r, 7)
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

// A dlg.end_dlg that failed is sent again; a tm.cancel whose transaction
// is gone is done.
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
}

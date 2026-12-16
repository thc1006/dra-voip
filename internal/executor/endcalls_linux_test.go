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
	"testing"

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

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
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

const epoch = "0123456789abcdef0123456789abcdef"

// applier returns an executor committed to term 3, whose ControlTerm has
// term 3 and whose set 7 is at revision 4 of term 3.
func applier(t *testing.T) (*Executor, *fakeCtl, *fakeAPI) {
	t.Helper()
	ctl := newCtl()
	set := &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:10.0.0.1:2223", Revision: 4, Term: 3, ClaimUID: "claim-1", Epoch: epoch}}
	api := &fakeAPI{sets: map[string]*v1alpha1.SetAuthority{"set-7": set}, set: set,
		term: v1alpha1.ControlTerm{ObjectMeta: metav1.ObjectMeta{Name: "kamailio-0"}, Spec: v1alpha1.ControlTermSpec{Term: 3}}}
	e, err := Open(t.TempDir(), ctl, Kube{Term: "kamailio-0", ControlTerms: fakeTerms{api}, SetAuthorities: fakeSets{api}, Warn: api.warn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	if err := e.Save(Record{Term: 3, Incarnation: "tok-1"}); err != nil {
		t.Fatal(err)
	}
	return e, ctl, api
}

// checkAck fails unless set 7's status acknowledges revision with readBack.
func checkAck(t *testing.T, api *fakeAPI, revision int64, readBack string) {
	t.Helper()
	st := api.set.Status
	if st.Term != 3 || st.Revision != revision || st.Incarnation != "tok-1" || st.ReadBack != readBack || st.Time == "" {
		t.Errorf("status %+v, want term 3, revision %d, tok-1, %s", st, revision, readBack)
	}
}

func TestApply(t *testing.T) {
	e, ctl, api := applier(t)
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if got, want := ctl.tables["cand"]["7"], "4:0:claim-1:"+epoch; got != want {
		t.Errorf("cand 7 is %q, want %q", got, want)
	}
	checkAck(t, api, 4, "Matched")
	r, err := e.Load()
	if a := r.Sets[7]; err != nil || a.Term != 3 || a.Revision != 4 || a.Pending || a.Content == "" {
		t.Errorf("record of set 7: %+v, %v", a, err)
	}

	// The same revision again is acknowledged, not applied again.
	api.set.Status = v1alpha1.SetAuthorityStatus{}
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	checkAck(t, api, 4, "Matched")
	if w := ctl.writes(); len(w) != 2 {
		t.Errorf("writes %q, want the list and the key once", w)
	}
}

func TestApplyRefused(t *testing.T) {
	applied := func(r *Record, api *fakeAPI) {
		r.Sets = map[int32]Applied{7: {Term: 3, Revision: 5, Content: "x"}}
		api.set.Spec.Revision = 5
	}
	for _, c := range []struct {
		name   string
		change func(*Record, *fakeAPI)
	}{
		{"term below the ControlTerm's", func(_ *Record, api *fakeAPI) { api.term.Spec.Term = 4 }},
		{"term above the committed one", func(r *Record, _ *fakeAPI) { r.Term = 2 }},
		{"revision older than the applied", func(r *Record, api *fakeAPI) { applied(r, api); api.set.Spec.Revision = 4 }},
		{"same revision, other content", applied},
	} {
		e, ctl, api := applier(t)
		r, _ := e.Load()
		c.change(&r, api)
		if err := e.Save(r); err != nil {
			t.Fatal(err)
		}
		if err := e.Apply(t.Context(), 7); err == nil {
			t.Errorf("%s: applied", c.name)
		}
		if len(ctl.calls) != 0 || api.set.Status != (v1alpha1.SetAuthorityStatus{}) {
			t.Errorf("%s: calls %q, status %+v; want none", c.name, ctl.calls, api.set.Status)
		}
	}
}

func TestApplyUnknownWrite(t *testing.T) {
	e, ctl, api := applier(t)
	ctl.fail["htable.sets"] = errors.New("ctl: i/o timeout")
	if err := e.Apply(t.Context(), 7); err == nil {
		t.Fatal("a failed write was applied")
	}
	checkAck(t, api, 4, "Unknown")
	if r, _ := e.Load(); !r.Sets[7].Pending {
		t.Errorf("record of set 7 after a failed write: %+v, want pending", r.Sets[7])
	}
	// The intent of the same revision is written again.
	delete(ctl.fail, "htable.sets")
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	checkAck(t, api, 4, "Matched")
	if r, _ := e.Load(); r.Sets[7].Pending || ctl.tables["cand"]["7"] != "4:0:claim-1:"+epoch {
		t.Errorf("record %+v, writes %q; want the key written again", r.Sets[7], ctl.writes())
	}
}

func TestApplyMismatch(t *testing.T) {
	e, ctl, api := applier(t)
	ctl.tables["cand"]["7"] = "3:0::"
	ctl.tables["cand"]["sets"] = ""
	ctl.lose = true
	if err := e.Apply(t.Context(), 7); err == nil {
		t.Fatal("a write that read back another value was applied")
	}
	checkAck(t, api, 4, "Mismatched")
}

func TestApplyCandidate(t *testing.T) {
	e, ctl, api := applier(t)
	key := func(rev int, cand string) string {
		return fmt.Sprintf("htable.sets cand 7 %d:%s:claim-1:%s", rev, cand, epoch)
	}
	for _, c := range []struct {
		candidate bool
		writes    []string
	}{
		// The counters come first, then the key, then the list.
		{true, []string{"htable.seti admb 7 0", "htable.seti adme 7 0", key(5, "1"), "htable.sets cand sets 7"}},
		// The list goes first, then the key.
		{false, []string{"htable.sets cand sets", key(6, "0")}},
		// Counters are created once in an incarnation.
		{true, []string{key(7, "1"), "htable.sets cand sets 7"}},
	} {
		api.set.Spec.Revision++
		api.set.Spec.Candidate = c.candidate
		ctl.calls = nil
		if err := e.Apply(t.Context(), 7); err != nil {
			t.Fatal(err)
		}
		if w := ctl.writes(); !slices.Equal(w, c.writes) {
			t.Errorf("revision %d: writes %q, want %q", api.set.Spec.Revision, w, c.writes)
		}
		checkAck(t, api, api.set.Spec.Revision, "Matched")
	}
}

func TestApplyCountersFail(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Candidate = true
	ctl.fail["htable.seti"] = errors.New("ctl: i/o timeout")
	if err := e.Apply(t.Context(), 7); err == nil {
		t.Fatal("a set without counters became a candidate")
	}
	if w := ctl.writes(); len(w) != 1 || ctl.tables["cand"]["7"] != "" {
		t.Errorf("writes %q, cand 7 %q; want only the failed counter", w, ctl.tables["cand"]["7"])
	}
	checkAck(t, api, 4, "Unknown")
}

func TestApplyListOnlyReadBack(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Candidate = true
	ctl.fail["htable.sets"] = errors.New("ctl: i/o timeout")
	_ = e.Apply(t.Context(), 7)
	delete(ctl.fail, "htable.sets")
	set8 := api.set.DeepCopy()
	set8.Name, set8.Spec.SetID, set8.Spec.ClaimUID = "set-8", 8, "claim-8"
	api.sets["set-8"] = set8
	if err := e.Apply(t.Context(), 8); err != nil {
		t.Fatal(err)
	}
	// Set 7's write failed, so Kamailio may not hold its key.
	if got := ctl.tables["cand"]["sets"]; got != "8" {
		t.Errorf("cand sets %q after set 7 failed and set 8 applied, want 8", got)
	}
}

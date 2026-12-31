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
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

const (
	epoch = "0123456789abcdef0123456789abcdef"
	// enable7 is the call that enables the member of set 7, and disable7
	// the one that disables it for good.
	enable7  = "rtpengine.enable udp:10.0.0.1:2223 1"
	disable7 = "rtpengine.enable udp:10.0.0.1:2223 0"
)

// applier returns an executor committed to term 3, whose ControlTerm has
// term 3, whose set 7 is at revision 4 of term 3, and whose epoch of set 7
// is Registrable.
func applier(t *testing.T) (*Executor, *fakeCtl, *fakeAPI) {
	t.Helper()
	ctl := newCtl()
	set := &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:10.0.0.1:2223", Revision: 4, Term: 3, ClaimUID: "claim-1", Epoch: epoch,
			Available: true}}
	api := &fakeAPI{sets: map[string]*v1alpha1.SetAuthority{"set-7": set}, set: set,
		term: v1alpha1.ControlTerm{ObjectMeta: metav1.ObjectMeta{Name: "kamailio-0", UID: "uid-1"}, Spec: v1alpha1.ControlTermSpec{Term: 3}},
		epochs: []v1alpha1.RelayEpoch{{ObjectMeta: metav1.ObjectMeta{Name: "re-1", CreationTimestamp: metav1.Unix(1, 0)},
			Spec:   v1alpha1.RelayEpochSpec{Node: "worker-a", Block: "ep-7", Incarnation: 1, ClaimUID: "claim-1", Epoch: epoch, SetID: 7},
			Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Registrable"}}}},
		eos: []v1alpha1.EndpointOwnership{{ObjectMeta: metav1.ObjectMeta{Name: "eo-1"}, Spec: v1alpha1.EndpointOwnershipSpec{
			Blocks: []v1alpha1.BlockEntry{{Name: "ep-7", KamailioSetID: 7}, {Name: "ep-8", KamailioSetID: 8}},
			Owners: []v1alpha1.Owner{{NodeName: "worker-a", Incarnation: 1}}}}}}
	e, err := Open(t.TempDir(), ctl, ctl.db, Kube{Term: "kamailio-0", ControlTerms: fakeTerms{api}, SetAuthorities: fakeSets{api},
		RelayEpochs: fakeEpochs{api}, EndpointOwnerships: fakeEOs{api}, Warn: api.warn, Note: api.note})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	e.ping = func(_ context.Context, member string) error {
		if ctl.down[member] {
			return os.ErrDeadlineExceeded
		}
		return nil
	}
	e.connect = func(member string) error {
		if ctl.cut[member] {
			return unix.ENETUNREACH
		}
		return nil
	}
	store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1"})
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
		{"Claim UID with a colon", func(_ *Record, api *fakeAPI) { api.set.Spec.ClaimUID = "claim:1" }},
	} {
		e, ctl, api := applier(t)
		r, _ := e.Load()
		c.change(&r, api)
		store(t, e, r)
		if err := e.Apply(t.Context(), 7); !errors.Is(err, errRefused) {
			t.Errorf("%s: %v, want a refusal", c.name, err)
		}
		if len(ctl.writes()) != 0 || api.set.Status != (v1alpha1.SetAuthorityStatus{}) {
			t.Errorf("%s: writes %q, status %+v; want none", c.name, ctl.writes(), api.set.Status)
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

func TestApplyShown(t *testing.T) {
	const url = "udp:10.0.0.1:2223"
	other := Row{SetID: 7, URL: "udp:10.0.0.9:2223"}
	for _, c := range []struct {
		name     string
		disabled bool
		rows     []Row // the set database's, which Kamailio shows
		refused  bool
	}{
		{"another member", false, []Row{other}, true},
		{"another member, retired", true, []Row{other}, true},
		{"two members", false, []Row{{SetID: 7, URL: url}, other}, true},
		{"disabled", false, []Row{{SetID: 7, URL: url, Disabled: true}}, false},
		{"disabled now", true, []Row{{SetID: 7, URL: url}}, false},
		{"retired", true, []Row{{SetID: 7, URL: url, Disabled: true}, {SetID: 8, URL: url}}, false},
	} {
		e, ctl, api := applier(t)
		api.set.Spec.Disabled = c.disabled
		ctl.db.rows, ctl.nodes = c.rows, slices.Clone(c.rows)
		err := e.Apply(t.Context(), 7)
		if slices.Contains(ctl.writes(), "rtpengine.enable "+url+" 0") && c.refused {
			t.Errorf("%s: writes %q to a member Kamailio lacks", c.name, ctl.writes())
		}
		if c.refused && (!errors.Is(err, errRefused) || ctl.tables["cand"]["7"] != "" || api.set.Status != (v1alpha1.SetAuthorityStatus{})) {
			t.Errorf("%s: %v, cand 7 %q, status %+v; want a refusal and no key", c.name, err, ctl.tables["cand"]["7"], api.set.Status)
		}
		if !c.refused && err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// A set retired now gets its row disabled, not only its member.
	e, ctl, api := applier(t)
	api.set.Spec.Disabled = true
	if err := e.Apply(t.Context(), 7); err != nil || !ctl.db.rows[0].Disabled {
		t.Errorf("Apply of a retired set: %v, set database %+v; want its row disabled", err, ctl.db.rows)
	}
	// Without an answer the set is not refused, so Reopen keeps Kamailio closed.
	e, ctl, _ = applier(t)
	ctl.fail["rtpengine.show"] = errors.New("ctl: i/o timeout")
	if err := e.Apply(t.Context(), 7); err == nil || errors.Is(err, errRefused) || len(ctl.writes()) != 0 {
		t.Errorf("Apply after a failed rtpengine.show all: %v, writes %q; want an error that is no refusal, and no write", err, ctl.writes())
	}
}

// TestApplyWritesDatabase starts from an empty Kamailio and a set
// database without the rows of sets 7 and 8.
func TestApplyWritesDatabase(t *testing.T) {
	e, ctl, api := applier(t)
	for id, d := range map[int32]bool{8: false, 9: true, 10: false} {
		name := fmt.Sprintf("set-%d", id)
		api.sets[name] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: v1alpha1.SetAuthoritySpec{SetID: id, Member: fmt.Sprintf("udp:10.0.0.%d:2223", id), Disabled: d, Revision: 1}}
	}
	// Set 9 is retired now, set 10 stays retired.
	ctl.db.rows = []Row{{SetID: 9, URL: "udp:10.0.0.9:2223"}, {SetID: 10, URL: "udp:10.0.0.10:2223", Disabled: true}}
	ctl.nodes = nil
	if err := errors.Join(e.Apply(t.Context(), 7), e.Apply(t.Context(), 8)); err != nil {
		t.Fatal(err)
	}
	want := []Row{{SetID: 9, URL: "udp:10.0.0.9:2223", Disabled: true}, {SetID: 10, URL: "udp:10.0.0.10:2223", Disabled: true},
		{SetID: 7, URL: "udp:10.0.0.1:2223"}, {SetID: 8, URL: "udp:10.0.0.8:2223", Disabled: true}}
	if !slices.Equal(ctl.db.rows, want) || !slices.Contains(ctl.writes(), "rtpengine.reload") {
		t.Errorf("set database %+v, writes %q; want %+v after a reload", ctl.db.rows, ctl.writes(), want)
	}
	if !slices.Equal(ctl.nodes, want) {
		t.Errorf("Kamailio %+v, want %+v", ctl.nodes, want)
	}
	checkAck(t, api, 4, "Matched")
	ctl.calls = nil
	if err := e.Apply(t.Context(), 7); err != nil || len(ctl.writes()) != 0 {
		t.Errorf("Apply again: %v, writes %q; want none", err, ctl.writes())
	}
}

// TestApplyReloads checks that a Kamailio that does not hold the set
// database is reloaded once, and again only after a write.
func TestApplyReloads(t *testing.T) {
	e, ctl, _ := applier(t)
	reloads := func() int {
		return len(slices.DeleteFunc(ctl.writes(), func(w string) bool { return w != "rtpengine.reload" }))
	}
	// Kamailio loaded another member of set 7, as from a database that
	// changed since.
	ctl.nodes = []Row{{SetID: 7, URL: "udp:10.0.0.9:2223", Disabled: true}}
	if err := e.Apply(t.Context(), 7); err != nil || reloads() != 1 {
		t.Fatalf("Apply: %v after %d reloads, want 1", err, reloads())
	}
	// Kamailio is not reloaded again for a row that does not load.
	ctl.nodes, ctl.calls = nil, nil
	if err := e.Apply(t.Context(), 7); !errors.Is(err, errRefused) || reloads() != 0 {
		t.Errorf("Apply: %v after %d reloads; want a refusal and none", err, reloads())
	}
	// A write whose reload failed is reloaded at the next apply.
	ctl.db.rows = nil
	ctl.fail["rtpengine.reload"] = &binrpc.Fault{Code: 500, Message: "Too short reload interval - try later"}
	if err := e.Apply(t.Context(), 7); err == nil || errors.Is(err, errRefused) {
		t.Errorf("Apply with a failed reload: %v, want an error that is no refusal", err)
	}
	delete(ctl.fail, "rtpengine.reload")
	ctl.calls = nil
	if err := e.Apply(t.Context(), 7); err != nil || reloads() != 1 {
		t.Errorf("Apply after a failed reload: %v after %d reloads, want 1", err, reloads())
	}
}

// TestApplyUnconnected checks that a set whose member the host cannot
// connect to is refused until it can, and that the sets added beside and
// after it are loaded.
func TestApplyUnconnected(t *testing.T) {
	e, ctl, api := applier(t)
	inventory := func(id int32) {
		name := fmt.Sprintf("set-%d", id)
		api.sets[name] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: v1alpha1.SetAuthoritySpec{SetID: id, Member: fmt.Sprintf("udp:10.0.0.%d:2223", id), Revision: 1}}
	}
	inventory(8)
	inventory(9)
	ctl.cut = map[string]bool{"udp:10.0.0.8:2223": true}
	if err := e.Apply(t.Context(), 8); !errors.Is(err, errRefused) || !errors.Is(err, unix.ENETUNREACH) || len(ctl.writes()) != 0 {
		t.Errorf("Apply of set 8: %v, writes %q; want a refusal with the cause, and no write", err, ctl.writes())
	}
	for _, id := range []int32{9, 10} {
		inventory(id)
		if err := errors.Join(e.Apply(t.Context(), id), e.Reenable(t.Context(), sets(t, api))); err != nil {
			t.Errorf("set %d: %v", id, err)
		}
	}
	if len(ctl.nodes) != 3 || api.sets["set-8"].Status.ReadBack == "Matched" {
		t.Errorf("Kamailio %+v, set 8's status %+v; want sets 7, 9 and 10", ctl.nodes, api.sets["set-8"].Status)
	}
	// The row of a set that Kamailio holds is written back all the same.
	ctl.cut["udp:10.0.0.9:2223"] = true
	ctl.db.rows = slices.DeleteFunc(ctl.db.rows, func(r Row) bool { return r.SetID == 9 })
	if err := e.Reenable(t.Context(), sets(t, api)); err != nil || len(ctl.db.rows) != 3 {
		t.Errorf("Reenable: %v, set database %+v; want the rows of sets 7, 9 and 10", err, ctl.db.rows)
	}
	ctl.cut = nil
	if err := e.Apply(t.Context(), 8); err != nil || len(ctl.nodes) != 4 {
		t.Errorf("Apply once connect succeeds: %v, Kamailio %+v; want sets 7 to 10", err, ctl.nodes)
	}
}

func TestConnectUDP(t *testing.T) {
	for member, ok := range map[string]bool{"udp:127.0.0.1:2223": true, "udp:255.255.255.255:2223": false, "udp:300.0.0.1:2223": false,
		"udp:127.0.0.1": false, "udp:[::1]:2223": false, "127.0.0.1:2223": false} {
		if err := connectUDP(member); (err == nil) != ok {
			t.Errorf("connectUDP(%q): %v, want success %t", member, err, ok)
		}
	}
}

// TestApplyAvailableFenced checks that an older leader's spec changes no
// member: neither its own, nor others' after a reload.
func TestApplyAvailableFenced(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Term, api.set.Spec.Available = 2, false
	if err := e.Apply(t.Context(), 7); !errors.Is(err, errRefused) || len(ctl.writes()) != 0 {
		t.Errorf("Apply at term 2: %v, writes %q; want a refusal and no write", err, ctl.writes())
	}
	// Set 8 is available at term 3, and an older leader's spec says not.
	r, _ := e.Load()
	r.Sets = map[int32]Applied{8: {Term: 3, Revision: 1, Content: `{"setID":8,"member":"udp:10.0.0.8:2223","available":true}`}}
	store(t, e, r)
	api.sets["set-8"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-8"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 8, Member: "udp:10.0.0.8:2223", Revision: 2, Term: 2}}
	api.set.Spec.Term, api.set.Spec.Available = 3, true
	ctl.db.rows, ctl.nodes = nil, nil
	if err := e.Apply(t.Context(), 7); err != nil || !slices.Contains(ctl.nodes, Row{SetID: 8, URL: "udp:10.0.0.8:2223"}) {
		t.Errorf("Apply after a reload: %v, nodes %+v; want set 8's member enabled", err, ctl.nodes)
	}
}

// TestApplyRowNotWritten checks that Kamailio is reloaded only once every
// row is written.
func TestApplyRowNotWritten(t *testing.T) {
	for _, url := range []string{"udp:10.0.0.7:2223", "udp:10.0.0.8:2223", "udp:10.0.0.9:2223"} {
		t.Run(url, func(t *testing.T) {
			e, ctl, api := applier(t)
			api.set.Spec.Member = "udp:10.0.0.7:2223"
			ctl.db.rows = nil
			for _, id := range []int32{8, 9} {
				name, url := fmt.Sprintf("set-%d", id), fmt.Sprintf("udp:10.0.0.%d:2223", id)
				api.sets[name] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: name},
					Spec: v1alpha1.SetAuthoritySpec{SetID: id, Member: url, Revision: 1}}
				ctl.db.rows = append(ctl.db.rows, Row{SetID: id, URL: url})
			}
			ctl.nodes = slices.Clone(ctl.db.rows)
			ctl.db.fail = url
			for range 2 {
				if err := e.Apply(t.Context(), 7); err == nil || len(ctl.writes()) != 0 {
					t.Fatalf("Apply: %v, writes %q; want an error and no reload", err, ctl.writes())
				}
			}
			ctl.db.fail = ""
			if err := e.Apply(t.Context(), 7); err != nil {
				t.Fatal(err)
			}
			if w := ctl.writes(); w[0] != "rtpengine.reload" {
				t.Errorf("writes %q, want a reload first", w)
			}
		})
	}
}

func TestApplySharedMember(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Revision, api.set.Spec.Available = 5, false
	ctl.nodes = append(ctl.nodes, Row{SetID: 8, URL: "udp:10.0.0.1:2223"})
	if err := e.Apply(t.Context(), 7); err == nil || errors.Is(err, errRefused) || len(ctl.writes()) != 0 {
		t.Errorf("Apply: %v, writes %q; want an error that is no refusal, and no write", err, ctl.writes())
	}
	// The reloads disable it in both sets.
	api.sets["set-8"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-8"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 8, Member: "udp:10.0.0.1:2223", Revision: 1}}
	ctl.db.rows, ctl.nodes, ctl.calls = nil, nil, nil
	want := []Row{{SetID: 7, URL: "udp:10.0.0.1:2223", Disabled: true}, {SetID: 8, URL: "udp:10.0.0.1:2223", Disabled: true}}
	if err := errors.Join(e.Apply(t.Context(), 7), e.Apply(t.Context(), 8)); err != nil || !slices.Equal(ctl.nodes, want) {
		t.Errorf("Apply after the reloads: %v, nodes %+v; want %+v", err, ctl.nodes, want)
	}
}

func TestApplyAvailable(t *testing.T) {
	e, ctl, api := applier(t)
	for _, c := range []struct {
		available bool
		write     string
	}{{false, disable7}, {true, enable7}} {
		api.set.Spec.Revision++
		api.set.Spec.Available = c.available
		ctl.calls = nil
		if err := e.Apply(t.Context(), 7); err != nil {
			t.Fatal(err)
		}
		if w := ctl.writes(); len(w) == 0 || w[0] != c.write || slices.Contains(w, "rtpengine.reload") {
			t.Errorf("available %t: writes %q, want %q first and no reload", c.available, w, c.write)
		}
	}
}

// A member that Kamailio does not show enabled or disabled as the spec has
// it is not acknowledged.
func TestApplyMemberUnchanged(t *testing.T) {
	inventory := v1alpha1.SetAuthoritySpec{SetID: 7, Member: member7, Revision: 1}
	errCall := errors.New("ctl: i/o timeout")
	for _, c := range []struct {
		name string
		set  func(*fakeCtl, *fakeAPI)
	}{
		{"enable", func(ctl *fakeCtl, _ *fakeAPI) { ctl.nodes[0].Disabled = true }},
		{"disable", func(_ *fakeCtl, api *fakeAPI) { api.set.Spec.Available = false }},
		{"disable a new set", func(_ *fakeCtl, api *fakeAPI) { api.set.Spec = inventory }},
	} {
		for name, f := range map[string]struct {
			fail func(*fakeCtl)
			want error
		}{
			"refused":       {func(ctl *fakeCtl) { ctl.fail["rtpengine.enable"] = errCall }, errCall},
			"no change":     {func(ctl *fakeCtl) { ctl.reply["rtpengine.enable"] = nil }, errRefused},
			"not read back": {func(ctl *fakeCtl) { onCall(ctl, "rtpengine.enable", func() { ctl.fail["rtpengine.show"] = errCall }) }, errCall},
		} {
			e, ctl, api := applier(t)
			c.set(ctl, api)
			f.fail(ctl)
			if err := e.Apply(t.Context(), 7); !errors.Is(err, f.want) || api.set.Status.ReadBack == "Matched" {
				t.Errorf("%s, %s: %v, status %+v; want %v and no Matched", c.name, name, err, api.set.Status, f.want)
			}
		}
	}
}

func TestApplyInventoryOnly(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec = v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:10.0.0.1:2223", Revision: 1}
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	// A new set has no relay, so its member is disabled.
	if st, w := api.set.Status, ctl.writes(); st.Term != 0 || st.Revision != 1 || st.Incarnation != "tok-1" || st.ReadBack != "Matched" ||
		!slices.Equal(w, []string{disable7}) {
		t.Errorf("status %+v, writes %q; want revision 1 of term 0 acknowledged, the member disabled and no key", st, w)
	}
	// A field of voip-controller's needs its term.
	api.set.Spec.Revision, api.set.Spec.Candidate = 2, true
	if err := e.Apply(t.Context(), 7); !errors.Is(err, errRefused) {
		t.Errorf("candidate of term 0: %v, want a refusal", err)
	}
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
		// The member is enabled, the counters come next, those the
		// registration needs first, then the key, then the list.
		{true, []string{enable7, "htable.seti evt 7:claim-1:" + epoch + ":b 0", "htable.seti evt 7:claim-1:" + epoch + ":r 0",
			"htable.seti evo 7:claim-1:" + epoch + " 0", "htable.seti admb 7 0", "htable.seti adme 7 0", key(5, "1"), "htable.sets cand sets 7"}},
		// The list goes first, then the key.
		{false, []string{"htable.sets cand sets", key(6, "0")}},
		// Counters are created once in an incarnation.
		{true, []string{enable7, key(7, "1"), "htable.sets cand sets 7"}},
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

func TestApplyCandidateEnabled(t *testing.T) {
	const url = "udp:10.0.0.1:2223"
	for _, c := range []struct {
		name   string
		change func(*fakeCtl, *fakeAPI)
	}{
		{"no answer to the ping", func(ctl *fakeCtl, _ *fakeAPI) { ctl.down = map[string]bool{url: true} }},
		{"member of set 8 too", func(ctl *fakeCtl, _ *fakeAPI) { ctl.nodes = append(ctl.nodes, Row{SetID: 8, URL: url}) }},
		{"not available", func(_ *fakeCtl, api *fakeAPI) { api.set.Spec.Available = false }},
		{"retired", func(ctl *fakeCtl, api *fakeAPI) {
			api.set.Spec.Disabled, ctl.db.rows[0].Disabled, ctl.nodes[0].Disabled = true, true, true
		}},
	} {
		e, ctl, api := applier(t)
		api.set.Spec.Candidate = true
		c.change(ctl, api)
		if err := e.Apply(t.Context(), 7); !errors.Is(err, errRefused) || ctl.tables["cand"]["7"] != "" {
			t.Errorf("%s: %v, cand 7 %q; want a refusal and no key", c.name, err, ctl.tables["cand"]["7"])
		}
		if c.name == "retired" && slices.Contains(ctl.writes(), enable7) {
			t.Errorf("retired: writes %q; want its member left disabled", ctl.writes())
		}
	}
}

func TestApplyKeepsCounters(t *testing.T) {
	for _, c := range []struct {
		name   string
		tables map[string]string
		writes []string
	}{
		{"both", map[string]string{"admb": "5", "adme": "4"}, []string{enable7}},
		{"admb alone", map[string]string{"admb": "0"}, []string{enable7, "htable.seti admb 7 0", "htable.seti adme 7 0"}},
	} {
		e, ctl, api := applier(t)
		api.set.Spec.Candidate = true
		evidence(ctl, "7:claim-1:"+epoch, 0)
		for table, v := range c.tables {
			ctl.tables[table]["7"] = v
		}
		if err := e.Apply(t.Context(), 7); err != nil {
			t.Fatal(err)
		}
		r, _ := e.Load()
		if w := ctl.writes(); !slices.Equal(w[:len(w)-2], c.writes) || !slices.Equal(r.Counted, []int32{7}) {
			t.Errorf("%s: writes %q, counted %v; want %q before the key and the list, and set 7 counted", c.name, w, r.Counted, c.writes)
		}
		if len(c.writes) == 1 && (ctl.tables["admb"]["7"] != "5" || ctl.tables["adme"]["7"] != "4") {
			t.Errorf("%s: counters %s and %s, want 5 and 4 kept", c.name, ctl.tables["admb"]["7"], ctl.tables["adme"]["7"])
		}
	}
}

// A counter that cannot be read is not taken for a missing one, which
// Apply would create at 0.
func TestApplyCountersUnread(t *testing.T) {
	k := "7:claim-1:" + epoch
	for _, c := range [][2]string{{"admb", "7"}, {"adme", "7"}, {"evt", k + ":b"}, {"evt", k + ":r"}, {"evo", k}} {
		e, ctl, api := applier(t)
		api.set.Spec.Candidate = true
		ctl.tables["admb"]["7"], ctl.tables["adme"]["7"] = "5", "4"
		evidence(ctl, k, 3)
		errRead := errors.New("ctl: i/o timeout")
		failOn(ctl, "htable.get "+c[0]+" "+c[1], errRead)
		if err := e.Apply(t.Context(), 7); !errors.Is(err, errRead) {
			t.Errorf("%s %s not read: %v, want %v", c[0], c[1], err, errRead)
		}
		if w := ctl.writes(); !slices.Equal(w, []string{enable7}) {
			t.Errorf("%s %s not read: writes %q, want the member enabled alone", c[0], c[1], w)
		}
	}
}

func TestApplyCountersFail(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Candidate, api.epochs[0].Status.Kamailio.Registered = true, true
	ctl.fail["htable.seti"] = errors.New("ctl: i/o timeout")
	if err := e.Apply(t.Context(), 7); err == nil {
		t.Fatal("a set without counters became a candidate")
	}
	if w := ctl.writes(); len(w) != 2 || ctl.tables["cand"]["7"] != "" {
		t.Errorf("writes %q, cand 7 %q; want the member enabled and the failed counter", w, ctl.tables["cand"]["7"])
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
	set8.Name, set8.Spec.SetID, set8.Spec.ClaimUID, set8.Spec.Member = "set-8", 8, "claim-8", "udp:10.0.0.8:2223"
	api.sets["set-8"] = set8
	re8 := api.epochs[0]
	re8.Spec.Block, re8.Spec.SetID, re8.Spec.ClaimUID = "ep-8", 8, "claim-8"
	api.epochs = append(api.epochs, re8)
	ctl.nodes = append(ctl.nodes, Row{SetID: 8, URL: set8.Spec.Member})
	if err := e.Apply(t.Context(), 8); err != nil {
		t.Fatal(err)
	}
	// Set 7's write failed, so Kamailio may not hold its key.
	if got := ctl.tables["cand"]["sets"]; got != "8" {
		t.Errorf("cand sets %q after set 7 failed and set 8 applied, want 8", got)
	}
	// Set 8 stays in the list when set 7 is written.
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if got := ctl.tables["cand"]["sets"]; got != "7:8" {
		t.Errorf("cand sets %q after set 7 applied too, want 7:8", got)
	}
}

func TestApplyCandidateNotRegistrable(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*fakeAPI)
	}{
		{"Serving", func(a *fakeAPI) { a.epochs[0].Status.Node.Phase = "Serving" }},
		{"Draining", func(a *fakeAPI) { a.epochs[0].Status.Node.Phase = "Draining" }},
		{"evidence request", func(a *fakeAPI) { a.epochs[0].Status.Node.EvidenceRequest = "nonce-1" }},
		{"another epoch", func(a *fakeAPI) { a.epochs[0].Spec.Epoch = "f" + epoch[1:] }},
		{"two RelayEpochs", func(a *fakeAPI) { a.epochs = append(a.epochs, a.epochs[0]) }},
		{"another node's block", func(a *fakeAPI) { a.epochs[0].Spec.Node = "worker-b" }},
		{"another set's block", func(a *fakeAPI) { a.epochs[0].Spec.Block, a.epochs[0].Spec.SetID = "ep-8", 8 }},
		{"list of the records fails", func(a *fakeAPI) { a.eosErr = errors.New("etcdserver: request timed out") }},
		{"no record of the block", func(a *fakeAPI) { a.eos = nil }},
		{"list fails", func(a *fakeAPI) { a.listErr = errors.New("etcdserver: request timed out") }},
	} {
		e, ctl, api := applier(t)
		api.set.Spec.Candidate = true
		c.change(api)
		if err := e.Apply(t.Context(), 7); !errors.Is(err, errRefused) {
			t.Errorf("%s: %v, want a refusal", c.name, err)
		}
		if len(ctl.writes()) != 0 || api.set.Status != (v1alpha1.SetAuthorityStatus{}) {
			t.Errorf("%s: writes %q, status %+v; want none", c.name, ctl.writes(), api.set.Status)
		}
	}
}

// Only a RelayEpoch on the node that owns the block counts.
func TestApplyCandidateOwnedEpoch(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Candidate = true
	other := api.epochs[0]
	other.Name, other.Spec.Node, other.Status.Node.Phase = "re-0", "worker-b", "Ended"
	api.epochs = []v1alpha1.RelayEpoch{other, api.epochs[0]}
	if err := e.Apply(t.Context(), 7); err != nil || ctl.tables["cand"]["sets"] != "7" {
		t.Errorf("Apply = %v, cand sets %q; want set 7 a candidate", err, ctl.tables["cand"]["sets"])
	}
}

func TestApplyCandidateReadsEpoch(t *testing.T) {
	e, ctl, api := applier(t)
	for _, c := range []struct {
		name  string
		lists int
		spec  func(*v1alpha1.SetAuthoritySpec)
	}{
		{"becomes a candidate", 1, func(s *v1alpha1.SetAuthoritySpec) { s.Candidate = true }},
		{"stays one", 0, func(s *v1alpha1.SetAuthoritySpec) { s.Registered = true }},
		{"another Claim UID", 1, func(s *v1alpha1.SetAuthoritySpec) { s.ClaimUID = "claim-2" }},
		{"another epoch", 1, func(s *v1alpha1.SetAuthoritySpec) { s.Epoch = "f" + epoch[1:] }},
	} {
		api.set.Spec.Revision++
		c.spec(&api.set.Spec)
		api.epochs[0].Spec.ClaimUID, api.epochs[0].Spec.Epoch = api.set.Spec.ClaimUID, api.set.Spec.Epoch
		api.lists = 0
		if err := e.Apply(t.Context(), 7); err != nil || api.lists != c.lists {
			t.Errorf("%s: %v after %d lists of RelayEpochs, want %d", c.name, err, api.lists, c.lists)
		}
	}
	// An intent that failed is checked again before it is written again.
	api.set.Spec.Revision++
	ctl.fail["htable.sets"] = errors.New("ctl: i/o timeout")
	_ = e.Apply(t.Context(), 7)
	delete(ctl.fail, "htable.sets")
	api.epochs[0].Status.Node.Phase = "Draining"
	if err := e.Apply(t.Context(), 7); err == nil {
		t.Error("a pending candidate of a Draining epoch was written again")
	}
}

func TestApplyWithdrawnWhenRefused(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Candidate = true
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	// Claim 2 has no RelayEpoch yet.
	api.set.Spec.Revision, api.set.Spec.ClaimUID = 5, "claim-2"
	if err := e.Apply(t.Context(), 7); err == nil {
		t.Fatal("claim 2 became the candidate")
	}
	if k, l := ctl.tables["cand"]["7"], ctl.tables["cand"]["sets"]; k != "4:0:claim-1:"+epoch || l != "" {
		t.Errorf("cand 7 %q, sets %q; want claim 1 at revision 4 out of the candidates", k, l)
	}
	if r, _ := e.Load(); r.Sets[7].Candidate || r.Sets[7].Pending || r.Sets[7].Revision != 4 {
		t.Errorf("record of set 7: %+v, want revision 4, no candidate", r.Sets[7])
	}
}

// A spec that names an epoch being cleaned, or one before the epoch that
// has the block now, makes no candidate, with the same ControlTerm and
// with another one. The witness shows the set closed, and the block's
// record keeps its spec.
func TestApplyEarlierEpoch(t *testing.T) {
	for _, uid := range []types.UID{"uid-1", "uid-2"} {
		e, ctl, api := applier(t)
		eo := record("eo-a", 7)
		eo.Spec.Blocks[0].Name, eo.Spec.Owners = "ep-7", api.eos[0].Spec.Owners
		api.eos = []v1alpha1.EndpointOwnership{*eo.DeepCopy()}
		if err := errors.Join(e.Fence(t.Context()), e.Apply(t.Context(), 7)); err != nil {
			t.Fatal(err)
		}
		api.epochs[0].Status.Node.EvidenceRequest = nonce
		if uid != api.term.UID {
			api.term.UID, api.term.Status = uid, v1alpha1.ControlTermStatus{}
			_ = e.Fence(t.Context())
		}
		earlier := func(revision int64) {
			t.Helper()
			api.set.Spec.Revision, api.set.Spec.ClaimUID, api.set.Spec.Candidate = revision, "claim-1", true
			err := e.Apply(t.Context(), 7)
			if c := ctl.tables["cand"]; err == nil || c["sets"] != "" || strings.Contains(c["7"], ":1:") {
				t.Errorf("%s: revision %d of claim 1: %v, cand %q; want a refusal and no candidate", uid, revision, err, c)
			}
		}
		earlier(5)
		if err := e.Witness(t.Context(), "eo-a"); err != nil {
			t.Error(err)
		}
		if w := api.eos[0].Status.Witness; !slices.Equal(w.ClosedSetIDs, []int32{7}) || !reflect.DeepEqual(api.eos[0].Spec, eo.Spec) {
			t.Errorf("%s: witness %+v, spec %+v; want set 7 closed and the spec %+v", uid, w, api.eos[0].Spec, eo.Spec)
		}

		next := api.epochs[0]
		next.Name, next.Spec.ClaimUID, next.Status.Node.EvidenceRequest = "re-2", "claim-2", ""
		api.epochs = append(api.epochs, next)
		api.set.Spec.Revision, api.set.Spec.ClaimUID = 6, "claim-2"
		if err := e.Apply(t.Context(), 7); (err == nil) != (uid == "uid-1") {
			t.Errorf("%s: the next epoch: %v", uid, err)
		}
		earlier(7)
	}
}

// Apply repeats a withdrawal until its write succeeds, and then no more,
// also when it refuses the applied revision itself. That revision becomes a
// candidate once nothing speaks against it.
func TestApplyRepeatsWithdrawal(t *testing.T) {
	for _, same := range []bool{false, true} {
		e, ctl, api := applier(t)
		api.set.Spec.Candidate = true
		if same {
			// The list is written but not read back, so revision 4 is pending.
			onCall(ctl, "htable.sets cand sets", func() { ctl.fail["htable.get"] = errors.New("ctl: i/o timeout") })
		}
		if err := e.Apply(t.Context(), 7); (err != nil) != same {
			t.Fatal(err)
		}
		ctl.hook = nil
		delete(ctl.fail, "htable.get")
		if same {
			api.epochs[0].Status.Node.EvidenceRequest = nonce
		} else {
			// Claim 2 has no RelayEpoch yet.
			api.set.Spec.Revision, api.set.Spec.ClaimUID = 5, "claim-2"
		}
		ctl.fail["htable.sets"] = errors.New("ctl: i/o timeout")
		if err := e.Apply(t.Context(), 7); err == nil || errors.Is(err, errRefused) {
			t.Errorf("same %t: Apply that cannot withdraw: %v, want another error than a refusal", same, err)
		}
		delete(ctl.fail, "htable.sets")
		if err := e.Apply(t.Context(), 7); !errors.Is(err, errRefused) {
			t.Errorf("same %t: Apply: %v, want a refusal", same, err)
		}
		if k, l := ctl.tables["cand"]["7"], ctl.tables["cand"]["sets"]; k != "4:0:claim-1:"+epoch || l != "" {
			t.Errorf("same %t: cand 7 %q, sets %q; want claim 1 at revision 4 out of the candidates", same, k, l)
		}
		ctl.calls = nil
		if err := e.Apply(t.Context(), 7); !errors.Is(err, errRefused) || len(ctl.writes()) != 0 {
			t.Errorf("same %t: the next Apply: %v, writes %q; want a refusal and no write", same, err, ctl.writes())
		}
		if !same {
			continue
		}
		api.epochs[0].Status.Node.EvidenceRequest = ""
		if err := e.Apply(t.Context(), 7); err != nil || ctl.tables["cand"]["7"] != "4:1:claim-1:"+epoch || ctl.tables["cand"]["sets"] != "7" {
			t.Errorf("Apply once the epoch may register: %v, cand %q; want set 7 a candidate at revision 4", err, ctl.tables["cand"])
		}
	}
}

// A set that is pending while Kamailio is open, as a candidate or as one to
// withdraw, is no candidate once Apply refuses it before the withdrawal. It
// stays pending, so that Apply applies it once nothing speaks against it.
func TestApplyRefusedPending(t *testing.T) {
	for name, c := range map[string]struct {
		refuse, allow func(*fakeCtl, *fakeAPI)
	}{
		"not shown": {func(ctl *fakeCtl, _ *fakeAPI) { ctl.reply["rtpengine.show"] = nil },
			func(ctl *fakeCtl, _ *fakeAPI) { delete(ctl.reply, "rtpengine.show") }},
		"another term": {func(_ *fakeCtl, api *fakeAPI) { api.term.Spec.Term++ },
			func(_ *fakeCtl, api *fakeAPI) { api.set.Spec.Term++; api.set.Spec.Revision++ }},
		"older revision": {func(_ *fakeCtl, api *fakeAPI) { api.set.Spec.Revision -= 2 },
			func(_ *fakeCtl, api *fakeAPI) { api.set.Spec.Revision += 2 }},
	} {
		for _, withdraw := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, withdraw %t", name, withdraw), func(t *testing.T) {
				e, ctl, api := applier(t)
				s := &api.set.Spec
				s.Candidate = true
				if withdraw {
					if err := e.Apply(t.Context(), 7); err != nil {
						t.Fatal(err)
					}
					s.Revision, s.Candidate = 5, false
					ctl.fail["htable.sets"] = errors.New("ctl: i/o timeout")
				} else {
					onCall(ctl, "htable.sets cand sets", func() { ctl.fail["htable.get"] = errors.New("ctl: i/o timeout") })
				}
				_ = e.Apply(t.Context(), 7)
				ctl.hook = nil
				delete(ctl.fail, "htable.sets")
				delete(ctl.fail, "htable.get")
				cand := ctl.tables["cand"]
				if r, _ := e.Load(); r.Closed || !r.Sets[7].Pending || cand["sets"] != "7" {
					t.Fatalf("record %+v, cand %q; want it open, set 7 pending and a candidate", r, cand)
				}

				c.refuse(ctl, api)
				if err := e.Fence(t.Context()); err != nil {
					t.Fatal(err)
				}
				ctl.fail["htable.sets"] = errors.New("ctl: i/o timeout")
				if err := e.Apply(t.Context(), 7); !errors.Is(err, ctl.fail["htable.sets"]) {
					t.Errorf("Apply that cannot withdraw: %v, want %v", err, ctl.fail["htable.sets"])
				}
				delete(ctl.fail, "htable.sets")
				if err := e.Apply(t.Context(), 7); !errors.Is(err, errRefused) {
					t.Errorf("Apply: %v, want a refusal", err)
				}
				if r, _ := e.Load(); !r.Sets[7].Pending || cand["sets"] != "" || strings.Contains(cand["7"], ":1:") {
					t.Errorf("record of set 7 %+v, cand %q; want it pending and no candidate", r.Sets[7], cand)
				}
				ctl.calls = nil
				if err := e.Apply(t.Context(), 7); !errors.Is(err, errRefused) || strings.Contains(strings.Join(ctl.writes(), "\n"), " cand ") {
					t.Errorf("the next Apply: %v, writes %q; want a refusal and no write of cand", err, ctl.writes())
				}

				c.allow(ctl, api)
				want := map[bool]string{false: "7", true: ""}[withdraw]
				if err := e.Apply(t.Context(), 7); err != nil || cand["sets"] != want {
					t.Errorf("Apply once allowed: %v, cand %q; want sets %q", err, cand, want)
				}
			})
		}
	}
}

// While the record cannot be saved, Fence writes no fenceAck and Apply
// changes no key of Kamailio's cand.
func TestRecordSavedFirst(t *testing.T) {
	apply := func(e *Executor) error { return e.Apply(t.Context(), 7) }
	for _, c := range []struct {
		name string
		prep func(*Executor, *fakeCtl, *fakeAPI)
		step func(*Executor) error
	}{
		{"fence", func(_ *Executor, _ *fakeCtl, api *fakeAPI) { api.term.Spec.Term = 4 }, func(e *Executor) error { return e.Fence(t.Context()) }},
		{"set", func(*Executor, *fakeCtl, *fakeAPI) {}, apply},
		{"withdrawal", func(e *Executor, _ *fakeCtl, api *fakeAPI) {
			api.set.Spec.Candidate = true
			if err := apply(e); err != nil {
				t.Fatal(err)
			}
			// Claim 2 has no RelayEpoch.
			api.set.Spec.Revision, api.set.Spec.ClaimUID = 5, "claim-2"
		}, apply},
		{"pending set refused", func(e *Executor, ctl *fakeCtl, api *fakeAPI) {
			api.set.Spec.Candidate = true
			onCall(ctl, "htable.sets cand sets", func() { ctl.fail["htable.get"] = errors.New("ctl: i/o timeout") })
			_ = apply(e)
			ctl.hook = nil
			delete(ctl.fail, "htable.get")
			api.set.Spec.Revision--
		}, apply},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl, api := applier(t)
			c.prep(e, ctl, api)
			before, cand := api.term.Status.FenceAck, maps.Clone(ctl.tables["cand"])
			if err := os.Chmod(e.dir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(e.dir, 0o700) })
			if err := c.step(e); !errors.Is(err, os.ErrPermission) {
				t.Errorf("%v, want the error of the save", err)
			}
			if api.term.Status.FenceAck != before || !maps.Equal(ctl.tables["cand"], cand) {
				t.Errorf("fenceAck %+v, cand %q; want %+v and %q as before", api.term.Status.FenceAck, ctl.tables["cand"], before, cand)
			}
		})
	}
}

// The evidence counters of a candidate's tuple are created at 0 before its
// key, b and r first, and kept when Kamailio has them.
func TestApplyEvidence(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Candidate = true
	t1 := "7:claim-1:" + epoch
	ctl.tables["evo"][t1], ctl.tables["evt"][t1+":b"] = "3", "1765560000"
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if evo, b, r := ctl.tables["evo"][t1], ctl.tables["evt"][t1+":b"], ctl.tables["evt"][t1+":r"]; evo != "3" || b != "1765560000" || r != "0" {
		t.Errorf("evo %q, b %q, r %q; want 3 and the time kept, r 0", evo, b, r)
	}

	// A new tuple of the set gets its own, and the old ones stay.
	api.set.Spec.Revision, api.set.Spec.ClaimUID = 5, "claim-2"
	api.epochs[0].Spec.ClaimUID = "claim-2"
	ctl.calls = nil
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	t2 := "7:claim-2:" + epoch
	want := []string{enable7, "htable.seti evt " + t2 + ":b 0", "htable.seti evt " + t2 + ":r 0", "htable.seti evo " + t2 + " 0",
		"htable.sets cand 7 5:1:claim-2:" + epoch, "htable.sets cand sets 7"}
	if w := ctl.writes(); !slices.Equal(w, want) || ctl.tables["evo"][t1] != "3" {
		t.Errorf("writes %q, old evo %q; want %q and 3 kept", w, ctl.tables["evo"][t1], want)
	}
}

// The evidence counters of a new tuple replace those of the set's tuples
// that owe none, whose marks of an end of calls go too. A tuple that owes
// evidence and another set's keep theirs.
func TestApplyDropsEndedEvidence(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Candidate = true
	ended, owes, other := "7:claim-0:"+epoch, "7:claim-9:"+epoch, "77:claim-0:"+epoch
	evidence(ctl, ended, 0)
	evidence(ctl, owes, 1)
	evidence(ctl, other, 0)
	for _, k := range []string{ended, owes, other} {
		ctl.tables["endc"][k] = "1"
	}
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if got, want := slices.Sorted(maps.Keys(ctl.tables["endc"])), []string{other, owes}; !slices.Equal(got, want) {
		t.Errorf("endc has %q, want %q", got, want)
	}
	t1 := "7:claim-1:" + epoch
	want := []string{owes, other, t1}
	slices.Sort(want)
	if got := slices.Sorted(maps.Keys(ctl.tables["evo"])); !slices.Equal(got, want) {
		t.Errorf("evo has %q, want %q", got, want)
	}
	var times []string
	for _, k := range want {
		times = append(times, k+":b", k+":r")
	}
	slices.Sort(times)
	if got := slices.Sorted(maps.Keys(ctl.tables["evt"])); !slices.Equal(got, times) {
		t.Errorf("evt has %q, want %q", got, times)
	}

	// A failed removal keeps the set out of the candidates.
	api.set.Spec.Revision, api.set.Spec.ClaimUID = 5, "claim-2"
	api.epochs[0].Spec.ClaimUID = "claim-2"
	ctl.fail["htable.delete"] = errors.New("ctl: i/o timeout")
	if err := e.Apply(t.Context(), 7); err == nil || strings.Contains(ctl.tables["cand"]["7"], "claim-2") {
		t.Errorf("Apply: %v, cand 7 %q; want an error and the key of before", err, ctl.tables["cand"]["7"])
	}
	delete(ctl.fail, "htable.delete")
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if v, ok := ctl.tables["evo"][t1]; ok {
		t.Errorf("evo still has %s = %s after the retry", t1, v)
	}

	// If only the removal of the mark fails, the retry removes it.
	t2 := "7:claim-2:" + epoch
	ctl.tables["endc"][t2] = "1"
	api.set.Spec.Revision, api.set.Spec.ClaimUID = 6, "claim-3"
	api.epochs[0].Spec.ClaimUID = "claim-3"
	ctl.hook = func() {
		delete(ctl.fail, "htable.delete")
		if ctl.calls[len(ctl.calls)-1] == "htable.delete endc "+t2 {
			ctl.fail["htable.delete"] = errors.New("ctl: i/o timeout")
		}
	}
	if err := e.Apply(t.Context(), 7); err == nil {
		t.Error("Apply: no error, want the failed removal of the mark")
	}
	ctl.hook = nil
	delete(ctl.fail, "htable.delete")
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if v, ok := ctl.tables["endc"][t2]; ok {
		t.Errorf("endc still has %s = %s after the retry", t2, v)
	}
}

// A tuple whose count cannot be created at 0 does not become a candidate.
func TestApplyEvidenceFails(t *testing.T) {
	one := []binrpc.Value{{Kind: binrpc.Struct, Members: []binrpc.Value{{Kind: binrpc.Struct, Name: "item",
		Members: []binrpc.Value{{Kind: binrpc.Str, Name: "name", Str: "7:claim-1:" + epoch}, {Kind: binrpc.Int, Name: "value", Int: 1}}}}}}
	for name, c := range map[string]struct {
		hook     func(*fakeCtl)
		readBack string
	}{
		"write fails": {func(c *fakeCtl) { c.fail["htable.seti"] = errors.New("ctl: i/o timeout") }, "Unknown"},
		"reads 1":     {func(c *fakeCtl) { c.reply["htable.get"] = one }, "Mismatched"},
	} {
		e, ctl, api := applier(t)
		api.set.Spec.Candidate, api.epochs[0].Status.Kamailio.Registered = true, true
		onCall(ctl, "htable.seti evo", func() { c.hook(ctl) })
		if err := e.Apply(t.Context(), 7); err == nil || ctl.tables["cand"]["7"] != "" {
			t.Errorf("%s: Apply: %v, cand 7 %q; want an error and no key", name, err, ctl.tables["cand"]["7"])
		}
		checkAck(t, api, 4, c.readBack)
	}
}

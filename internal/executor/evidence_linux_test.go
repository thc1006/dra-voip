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
	"strconv"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// asker is an applier whose RelayEpoch of set 7 was registered under
// tok-1 and asks for evidence, with set 7 closed, its member disabled,
// Kamailio's clock at 1000 s and no BYE or answer of its calls yet.
func asker(t *testing.T) (*Executor, *fakeCtl, *fakeAPI) {
	e, ctl, api := applier(t)
	api.epochs[0].Status.Node.EvidenceRequest = nonce
	api.epochs[0].Status.Kamailio.Token = "tok-1"
	k := "7:claim-1:" + epoch
	evidence(ctl, k, 0)
	ctl.tables["evt"][k+":r"] = "0"
	ctl.tables["evt"]["now"] = "1000000000000:1765560000"
	api.set.Spec.Available = false
	ctl.nodes[0].Disabled, ctl.db.rows[0].Disabled = true, true
	return e, ctl, api
}

func TestEvidence(t *testing.T) {
	k := "7:claim-1:" + epoch
	at := func(key string, s int) func(*fakeCtl, *fakeAPI) {
		return func(c *fakeCtl, _ *fakeAPI) { c.tables["evt"][k+key] = strconv.Itoa(s) }
	}
	ok := v1alpha1.CleaningEvidence{Nonce: nonce, FirstToken: "tok-1", TokenStable: true, OutOfCandidates: true}
	wait := func(ms int64) v1alpha1.CleaningEvidence { ev := ok; ev.RemainingWaitMillis = ms; return ev }
	for _, c := range []struct {
		name string
		edit func(*fakeCtl, *fakeAPI)
		want v1alpha1.CleaningEvidence
	}{
		{"no call", func(*fakeCtl, *fakeAPI) {}, ok},
		// 32 s / 0.891 + 5 s; each second passed counts as 1/1.01 s.
		{"BYE now", at(":b", 1000), wait(40915)},
		{"BYE 10 s ago", at(":b", 990), wait(31014)},
		{"BYE 42 s ago", at(":b", 958), ok},
		{"answer now", at(":r", 1000), wait(5000)},
		{"answer 6 s ago", at(":r", 994), ok},
		// evt's now can be a second old, so an answer can be later.
		{"answer after now", at(":r", 1001), wait(6000)},
		{"later one counts", func(c *fakeCtl, a *fakeAPI) { at(":b", 970)(c, a); at(":r", 999)(c, a) }, wait(11212)},
		{"a live call", func(c *fakeCtl, _ *fakeAPI) {
			c.reply["dlg.list"] = []binrpc.Value{dialog(4, "dra", call(7)), dialog(4, "dra", call(8))}
		}, func() v1alpha1.CleaningEvidence { ev := ok; ev.Profiles = 1; return ev }()},
		{"a call without its tuple", func(c *fakeCtl, _ *fakeAPI) { c.reply["dlg.list"] = []binrpc.Value{dialog(4)} },
			func() v1alpha1.CleaningEvidence { ev := ok; ev.Profiles = 1; return ev }()},
		{"an end unproven", func(c *fakeCtl, _ *fakeAPI) { c.tables["evo"][k] = "2" },
			func() v1alpha1.CleaningEvidence { ev := ok; ev.Unterminated = 2; return ev }()},
		{"a candidate", func(c *fakeCtl, _ *fakeAPI) { c.tables["cand"]["7"] = "4:1:claim-1:" + epoch },
			func() v1alpha1.CleaningEvidence { ev := ok; ev.OutOfCandidates = false; return ev }()},
		{"admission fault", func(c *fakeCtl, _ *fakeAPI) { c.shv["admfault"] = 1 },
			func() v1alpha1.CleaningEvidence { ev := ok; ev.OutOfCandidates = false; return ev }()},
		// A restart also empties evt.
		{"restarted", func(c *fakeCtl, a *fakeAPI) {
			a.epochs[0].Status.Kamailio.Token = "tok-0"
			clear(c.tables["evo"])
			clear(c.tables["evt"])
		}, v1alpha1.CleaningEvidence{Nonce: nonce, FirstToken: "tok-0", Untrusted: true}},
		{"no first token", func(_ *fakeCtl, a *fakeAPI) { a.epochs[0].Status.Kamailio.Token = "" },
			v1alpha1.CleaningEvidence{Nonce: nonce, Untrusted: true}},
	} {
		e, ctl, api := asker(t)
		c.edit(ctl, api)
		if err := e.Evidence(t.Context()); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		st := api.epochs[0].Status
		read := st.Kamailio.Evidence.ReadTime
		st.Kamailio.Evidence.ReadTime = ""
		if st.Kamailio.Evidence != c.want || read == "" || st.Node.Phase != "Registrable" {
			t.Errorf("%s: evidence %+v read at %q, want %+v", c.name, st.Kamailio.Evidence, read, c.want)
		}
	}
}

// A tick answers a request once, and without one does not read Kamailio.
func TestEvidenceOnce(t *testing.T) {
	e, ctl, api := asker(t)
	for range 2 {
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	api.epochs[0].Status.Node.EvidenceRequest = ""
	ctl.calls = nil
	if err := e.Evidence(t.Context()); err != nil || len(ctl.calls) != 0 || api.answers != 1 {
		t.Errorf("without a request: %v after %q; %d answers in all, want 1", err, ctl.calls, api.answers)
	}
}

// The set of a relay that ended is not out of the candidates while its
// member is enabled, or would be after a reload. Once the executor has
// applied the unavailable set, a reload leaves the evidence as it is.
func TestEvidenceMemberEnabled(t *testing.T) {
	for name, edit := range map[string]func(*Executor, *fakeCtl){
		"in Kamailio":         func(_ *Executor, c *fakeCtl) { c.nodes[0].Disabled = false },
		"in the set database": func(_ *Executor, c *fakeCtl) { c.db.rows[0].Disabled = false },
		"in the record": func(e *Executor, _ *fakeCtl) {
			store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Sets: map[int32]Applied{
				7: {Term: 3, Revision: 4, Content: `{"setID":7,"member":"udp:10.0.0.1:2223","available":true}`}}})
		},
	} {
		e, ctl, api := asker(t)
		edit(e, ctl)
		if err := e.Evidence(t.Context()); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if ev := api.epochs[0].Status.Kamailio.Evidence; ev.Nonce != nonce || ev.OutOfCandidates {
			t.Errorf("enabled %s: evidence %+v, want an answer not out of the candidates", name, ev)
		}

		api.set.Spec.Revision++
		if err := e.reconcile(t.Context()); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := ctl.Call(t.Context(), "rtpengine.reload"); err != nil {
			t.Fatal(err)
		}
		api.epochs[0].Status.Node.EvidenceRequest = strings.Repeat("d", 32)
		if err := e.Evidence(t.Context()); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if ev := api.epochs[0].Status.Kamailio.Evidence; ev.Nonce != strings.Repeat("d", 32) || !ev.OutOfCandidates {
			t.Errorf("enabled %s, then disabled and reloaded: evidence %+v, want out of the candidates", name, ev)
		}
	}
}

// Without the rows of the set database or Kamailio's members there is no
// answer.
func TestEvidenceNoRows(t *testing.T) {
	errShow := errors.New("ctl: i/o timeout")
	for _, want := range []error{errDB, errShow} {
		e, ctl, api := asker(t)
		if want == errDB {
			ctl.db.down = true
		} else {
			ctl.fail["rtpengine.show"] = errShow
		}
		if err := e.Evidence(t.Context()); !errors.Is(err, want) || api.answers != 0 {
			t.Errorf("%v and %d answers, want %v and none", err, api.answers, want)
		}
	}
}

// One request without an answer does not keep the others from theirs, and
// the read covers the set of each.
func TestEvidenceManyRequests(t *testing.T) {
	e, ctl, api := asker(t)
	delete(ctl.tables["evo"], "7:claim-1:"+epoch)
	for _, set := range []int32{8, 9} {
		re := api.epochs[0]
		re.Name, re.Spec.SetID = fmt.Sprintf("re-%d", set), set
		api.epochs = append(api.epochs, re)
		evidence(ctl, fmt.Sprintf("%d:claim-1:%s", set, epoch), 0)
		ctl.tables["cand"][strconv.Itoa(int(set))] = "4:0:claim-1:" + epoch
	}
	if err := e.Evidence(t.Context()); err == nil || !strings.Contains(err.Error(), "RelayEpoch re-1") {
		t.Errorf("%v, want an error of re-1", err)
	}
	for i, re := range api.epochs {
		if ev := re.Status.Kamailio.Evidence; (ev.Nonce == nonce) != (i > 0) || ev.OutOfCandidates != (i > 0) {
			t.Errorf("%s: evidence %+v; want an answer out of candidates for all but re-1", re.Name, ev)
		}
	}
}

// A node that writes its status meanwhile gets the answer at the next
// tick, and that is no error.
func TestEvidenceConflict(t *testing.T) {
	e, _, api := asker(t)
	api.epochErr = apierrors.NewConflict(schema.GroupResource{Resource: "relayepochs"}, "re-1", nil)
	for answers := range 2 {
		if err := e.Evidence(t.Context()); err != nil || api.answers != answers {
			t.Errorf("%v and %d answers, want %d", err, api.answers, answers)
		}
		api.epochErr = nil
	}
}

// While the executor's record is lost there is no answer.
func TestEvidenceRecordLost(t *testing.T) {
	e, _, api := asker(t)
	lose(t, e)
	if err := e.Evidence(t.Context()); err == nil || api.answers != 0 {
		t.Errorf("%v and %d answers, want an error and none", err, api.answers)
	}
}

// A clock of the evidence that Kamailio stopped writing gets one Warning
// Event until it runs again.
func TestEvidenceClockLate(t *testing.T) {
	e, ctl, api := asker(t)
	for i, c := range []struct {
		old  time.Duration
		want []string
	}{
		{5 * time.Second, nil},
		{time.Minute, []string{"EvidenceClock"}},
		{time.Minute, []string{"EvidenceClock"}},
		{0, []string{"EvidenceClock"}},
		{time.Minute, []string{"EvidenceClock", "EvidenceClock"}},
	} {
		ctl.tables["evt"]["now"] = fmt.Sprintf("1000000000000:%d", time.Now().Add(-c.old).Unix())
		api.epochs[0].Status.Node.EvidenceRequest = fmt.Sprintf("%032d", i)
		if err := e.Evidence(t.Context()); err != nil || api.answers != i+1 || !slices.Equal(api.warnings, c.want) {
			t.Errorf("round %d, clock %v old: %v, %d answers, Warnings %q; want %d and %q", i, c.old, err, api.answers, api.warnings, i+1, c.want)
		}
	}
}

// Two tokens that are missing do not show one lifetime of Kamailio.
func TestEvidenceWithoutTokens(t *testing.T) {
	re := v1alpha1.RelayEpoch{Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{EvidenceRequest: nonce}}}
	if ev, err := (reading{}).evidence(&re); err != nil || !ev.Untrusted || ev.TokenStable {
		t.Errorf("evidence %+v, %v; want it untrusted", ev, err)
	}
}

// Without the read time, the tuple's count or one of its times there is no
// answer.
func TestEvidenceKeyMissing(t *testing.T) {
	k := "7:claim-1:" + epoch
	for _, key := range [][2]string{{"evt", "now"}, {"evo", k}, {"evt", k + ":b"}, {"evt", k + ":r"}} {
		e, ctl, api := asker(t)
		delete(ctl.tables[key[0]], key[1])
		if err := e.Evidence(t.Context()); err == nil || strings.Contains(err.Error(), "witness") || api.answers != 0 {
			t.Errorf("without %s %s: %v and %d answers, want an error that names no witness and none", key[0], key[1], err, api.answers)
		}
	}
}

// enabledSets has each set that the record, the database or Kamailio enables.
func TestEnabledSetsEach(t *testing.T) {
	e, ctl, _ := applier(t)
	r := Record{Sets: map[int32]Applied{}}
	for id := range int32(4) {
		r.Sets[id] = Applied{Content: fmt.Sprintf(`{"setID":%d,"member":"udp:10.0.1.%d:2223","available":true}`, id, id)}
	}
	ctl.db.rows = []Row{{SetID: 10, Disabled: true}, {SetID: 11}, {SetID: 12}}
	ctl.nodes = []Row{{SetID: 20, Disabled: true}, {SetID: 21}, {SetID: 22}}
	got, err := e.enabledSets(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int32{0, 1, 2, 3, 11, 12, 21, 22} {
		if !got[id] {
			t.Errorf("set %d is not enabled", id)
		}
	}
	if got[10] || got[20] {
		t.Errorf("sets %v, want 10 and 20 not enabled", got)
	}
}

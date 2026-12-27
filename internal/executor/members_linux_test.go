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
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// serving is the applied state of a set that is available on member.
func serving(member string) Applied {
	return Applied{Term: 3, Revision: 1, Content: fmt.Sprintf(`{"member":%q,"available":true}`, member)}
}

func TestReenable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := applier(t)
		// The record makes sets 7, 9 and 10 available. Set 8 is available
		// only in an older leader's spec, and set 9 is retired, so their
		// members stay as they are.
		store(t, e, Record{Term: 3, Incarnation: "tok-1", Sets: map[int32]Applied{7: serving("udp:10.0.0.1:2223"),
			9: serving("udp:10.0.0.9:2223"), 10: serving("udp:10.0.0.10:2223")}})
		ctl.down = map[string]bool{"udp:10.0.0.1:2223": true}
		for id, d := range map[int32]bool{8: false, 9: true} {
			name, url := fmt.Sprintf("set-%d", id), fmt.Sprintf("udp:10.0.0.%d:2223", id)
			api.sets[name] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: name},
				Spec: v1alpha1.SetAuthoritySpec{SetID: id, Member: url, Revision: 1, Available: true, Disabled: d}}
			ctl.nodes = append(ctl.nodes, Row{SetID: id, URL: url})
			ctl.down[url] = true
		}
		// Kamailio disabled each member for a while: none answered.
		ctl.idle = maps.Clone(ctl.down)
		// Set 10's member is disabled for good, which only Apply changes.
		api.sets["set-10"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-10"},
			Spec: v1alpha1.SetAuthoritySpec{SetID: 10, Member: "udp:10.0.0.10:2223", Revision: 1, Available: true}}
		ctl.nodes = append(ctl.nodes, Row{SetID: 10, URL: "udp:10.0.0.10:2223", Disabled: true})
		// tries returns the seconds from now on, up to end, at which
		// Reenable enabled the member of set 7.
		start := time.Now()
		tries := func(end time.Duration) []int {
			var at []int
			for time.Since(start) < end {
				ctl.calls = nil
				if err := e.Reenable(t.Context(), sets(t, api)); err != nil {
					t.Fatal(err)
				}
				if slices.ContainsFunc(ctl.writes(), func(w string) bool { return !strings.Contains(w, "10.0.0.1:") }) {
					t.Fatalf("writes %q enable the member of set 8, 9 or 10", ctl.writes())
				}
				if slices.Contains(ctl.writes(), enable7) {
					at = append(at, int(time.Since(start)/time.Second))
				}
				time.Sleep(time.Second)
			}
			return at
		}
		if at, want := tries(200*time.Second), []int{0, 5, 15, 35, 75, 135, 195}; !slices.Equal(at, want) {
			t.Errorf("a member down is enabled at %v s, want %v", at, want)
		}
		// Once it answers, the next try enables it for good.
		delete(ctl.down, "udp:10.0.0.1:2223")
		if at, want := tries(260*time.Second), []int{255}; !slices.Equal(at, want) {
			t.Errorf("a member up again is enabled at %v s, want %v", at, want)
		}
		// Disabled again, it is tried at once.
		ctl.down["udp:10.0.0.1:2223"], ctl.idle["udp:10.0.0.1:2223"] = true, true
		if at, want := tries(262*time.Second), []int{260}; !slices.Equal(at, want) {
			t.Errorf("a member down again is enabled at %v s, want %v", at, want)
		}
	})
}

func TestReenableRefused(t *testing.T) {
	e, ctl, api := applier(t)
	store(t, e, Record{Term: 3, Incarnation: "tok-1", Sets: map[int32]Applied{7: serving("udp:10.0.0.1:2223")}})
	ctl.idle = map[string]bool{"udp:10.0.0.1:2223": true}
	// Set 8 lists the same URL.
	ctl.nodes = append(ctl.nodes, Row{SetID: 8, URL: "udp:10.0.0.1:2223"})
	if err := e.Reenable(t.Context(), sets(t, api)); err == nil || len(ctl.writes()) != 0 {
		t.Errorf("Reenable of a shared member: %v, writes %q; want an error and no write", err, ctl.writes())
	}
	ctl.nodes, ctl.calls = ctl.nodes[:1], nil
	lose(t, e)
	if err := e.Reenable(t.Context(), sets(t, api)); !errors.Is(err, ErrRecordLost) || slices.Contains(ctl.writes(), enable7) {
		t.Errorf("Reenable without a record: %v, writes %q; want ErrRecordLost and no enable", err, ctl.writes())
	}
}

// unavailable returns applier's executor with set 7 applied at revision 5
// as change leaves it, which disables the member.
func unavailable(t *testing.T, change func(*v1alpha1.SetAuthoritySpec)) (*Executor, *fakeCtl, *fakeAPI) {
	t.Helper()
	e, ctl, api := applier(t)
	change(&api.set.Spec)
	api.set.Spec.Revision = 5
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkAck(t, api, 5, "Matched")
	if !ctl.nodes[0].Disabled || len(api.warnings) != 0 {
		t.Fatalf("nodes %+v, Events %q; want the member disabled and none", ctl.nodes, api.warnings)
	}
	return e, ctl, api
}

func off(s *v1alpha1.SetAuthoritySpec) { s.Available = false }

// The enabled member of a set that is not available is disabled, once and
// with one Event.
func TestReenableDisablesUnavailable(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*v1alpha1.SetAuthoritySpec)
		idle   bool
	}{
		"not available":                {off, false},
		"not available, not answering": {off, true},
		"retired":                      {func(s *v1alpha1.SetAuthoritySpec) { s.Disabled = true }, false},
	} {
		t.Run(name, func(t *testing.T) {
			e, ctl, api := unavailable(t, c.change)
			ctl.nodes[0].Disabled, ctl.calls = false, nil
			ctl.idle["udp:10.0.0.1:2223"] = c.idle
			for range 3 {
				if err := e.reconcile(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if w := ctl.writes(); !slices.Equal(w, []string{disable7}) || !slices.Equal(api.warnings, []string{"MemberEnabled"}) {
				t.Errorf("writes %q, Events %q; want %q and MemberEnabled, once each", w, api.warnings, disable7)
			}
		})
	}
}

// A spec that Apply refuses does not keep the member enabled.
func TestReenableDisablesRefused(t *testing.T) {
	for _, c := range []struct {
		name                   string
		control                int64 // the ControlTerm's term
		specTerm, specRevision int64
	}{
		{"older term", 4, 3, 6},
		{"older revision", 3, 3, 4},
		{"applied revision, other content", 3, 3, 5},
		{"ControlTerm behind", 2, 3, 6},
		{"ControlTerm and spec behind", 2, 2, 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl, api := unavailable(t, off)
			api.term.Spec.Term = c.control
			api.set.Spec.Available, api.set.Spec.Term, api.set.Spec.Revision = true, c.specTerm, c.specRevision
			api.set.Status = v1alpha1.SetAuthorityStatus{}
			_ = e.reconcile(t.Context())
			if !ctl.nodes[0].Disabled {
				t.Fatal("Apply enabled the member")
			}
			ctl.nodes[0].Disabled, ctl.calls = false, nil
			for range 3 {
				_ = e.reconcile(t.Context())
			}
			if n := count(ctl.writes(), disable7); n != 1 || !ctl.nodes[0].Disabled || count(api.warnings, "MemberEnabled") != 1 {
				t.Errorf("writes %q, nodes %+v, Events %q; want the member disabled once with one MemberEnabled", ctl.writes(), ctl.nodes, api.warnings)
			}
		})
	}
}

func count(l []string, s string) int {
	n := 0
	for _, v := range l {
		if v == s {
			n++
		}
	}
	return n
}

// A set in service keeps its member across a new term, a record started
// anew and a retired set that names the same member.
func TestReenableKeepsServing(t *testing.T) {
	for name, change := range map[string]func(*Executor, *fakeAPI){
		"new term": func(_ *Executor, api *fakeAPI) { api.term.Spec.Term = 4 },
		"new record": func(e *Executor, api *fakeAPI) {
			api.term.Spec.Term = 4
			store(t, e, Record{Term: 4, TermUID: "uid-1", Incarnation: "tok-1", Closed: true})
		},
		"retired set": func(_ *Executor, api *fakeAPI) {
			api.sets["set-6"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-6"},
				Spec:   v1alpha1.SetAuthoritySpec{SetID: 6, Member: "udp:10.0.0.1:2223", Revision: 1, Disabled: true},
				Status: v1alpha1.SetAuthorityStatus{Revision: 1, Incarnation: "tok-1", ReadBack: "Matched"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, ctl, api := applier(t)
			if err := e.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			change(e, api)
			for range 3 {
				_ = e.reconcile(t.Context())
			}
			if ctl.nodes[0].Disabled || slices.Contains(ctl.writes(), disable7) {
				t.Errorf("nodes %+v, writes %q; want the member left enabled", ctl.nodes, ctl.writes())
			}
		})
	}
}

// The member of an unavailable set is disabled, also when Kamailio's state
// changes within a step.
func TestReenableDisablesChanged(t *testing.T) {
	for _, at := range []string{"rtpengine.show all", disable7} {
		t.Run(at, func(t *testing.T) {
			e, ctl, _ := unavailable(t, off)
			ctl.nodes[0].Disabled = false
			first := true
			onCall(ctl, at, func() {
				if first {
					first, ctl.nodes[0].Disabled = false, false
				}
			})
			for range 2 {
				if err := e.reconcile(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if !ctl.nodes[0].Disabled {
				t.Error("the member stays enabled")
			}
		})
	}
}

// A disable that fails is reported without an Event and tried at the next step.
func TestReenableDisableFails(t *testing.T) {
	e, ctl, api := unavailable(t, off)
	ctl.nodes[0].Disabled = false
	failed := errors.New("ctl: i/o timeout")
	ctl.fail["rtpengine.enable"] = failed
	if err := e.reconcile(t.Context()); !errors.Is(err, failed) || len(api.warnings) != 0 {
		t.Errorf("a failed disable: %v, Events %q; want its error alone", err, api.warnings)
	}
	delete(ctl.fail, "rtpengine.enable")
	if err := e.reconcile(t.Context()); err != nil || !ctl.nodes[0].Disabled {
		t.Errorf("the next step: %v, nodes %+v; want the member disabled", err, ctl.nodes)
	}
}

// Apply enables the member before the record has the set, which stays so
// while the candidate is refused.
func TestReenableKeepsApplied(t *testing.T) {
	e, ctl, api := applier(t)
	ctl.nodes[0].Disabled = true
	api.set.Spec.Available = false
	before := sets(t, api)
	api.set.Spec.Available, api.set.Spec.Candidate, api.set.Spec.Revision = true, true, 5
	api.epochs = nil
	if err := e.Apply(t.Context(), 7); !errors.Is(err, errRefused) || ctl.nodes[0].Disabled {
		t.Fatalf("Apply: %v, nodes %+v; want a refusal and the member enabled", err, ctl.nodes)
	}
	for name, list := range map[string][]v1alpha1.SetAuthority{"now": sets(t, api), "before the change": before} {
		if err := e.Reenable(t.Context(), list); err != nil || slices.Contains(ctl.writes(), disable7) || len(api.warnings) != 0 {
			t.Errorf("sets listed %s: %v, writes %q, Events %q; want the member left enabled", name, err, ctl.writes(), api.warnings)
		}
	}
}

func TestReenableDisablesShared(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Available = false
	ctl.nodes = append(ctl.nodes, Row{SetID: 8, URL: "udp:10.0.0.1:2223"})
	if err := e.Reenable(t.Context(), sets(t, api)); err == nil || len(ctl.writes()) != 0 || len(api.warnings) != 0 {
		t.Errorf("Reenable: %v, writes %q, Events %q; want an error alone", err, ctl.writes(), api.warnings)
	}
}

func TestReenableDisablesClosed(t *testing.T) {
	e, ctl, api := applier(t)
	store(t, e, Record{Term: 3, Incarnation: "tok-1", Closed: true})
	api.set.Spec.Available = false
	if err := e.Reenable(t.Context(), sets(t, api)); err != nil || !slices.Equal(ctl.writes(), []string{disable7}) || len(api.warnings) != 0 {
		t.Errorf("Reenable while closed: %v, writes %q, Events %q; want %q alone", err, ctl.writes(), api.warnings, disable7)
	}
}

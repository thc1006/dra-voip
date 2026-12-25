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

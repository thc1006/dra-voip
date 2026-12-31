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

package sip

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestNG15Restart(t *testing.T) {
	t.Parallel()
	r, queries, relay := m19Run(t)
	call, reinvite := r.offers()
	if call.IsZero() || !call.Before(reinvite) {
		t.Fatalf("offers of the call at %v and of its first re-INVITE at %v", call, reinvite)
	}
	pod := func(uid string, ready corev1.ConditionStatus) (p corev1.Pod) {
		p.UID, p.Status.Conditions = types.UID(uid), []corev1.PodCondition{{Type: corev1.PodReady, Status: ready}}
		return p
	}
	between := call.Add(reinvite.Sub(call) / 2)
	for _, tc := range []struct {
		name, after string
		ready       corev1.ConditionStatus
		deleted     time.Time
		unread      bool
		want        string
	}{
		{"between", "new", corev1.ConditionTrue, between, false, "holds"},
		{"the same Pod", "old", corev1.ConditionTrue, between, false, "void"},
		{"not Ready", "new", corev1.ConditionFalse, between, false, "void"},
		{"before the call", "new", corev1.ConditionTrue, call.Add(-time.Millisecond), false, "void"},
		{"after the re-INVITE", "new", corev1.ConditionTrue, reinvite.Add(time.Millisecond), false, "void"},
		{"a file missing", "new", corev1.ConditionTrue, between, true, "void"},
	} {
		run := r
		run.Unread = map[string]string{}
		if tc.unread {
			run.Unread[restartFiles[0]] = "missing or empty"
		}
		obs, _ := NG15Restart(run, queries, relay, Restart{pod("old", corev1.ConditionTrue), pod(tc.after, tc.ready), tc.deleted, replaced})
		last := obs[len(obs)-1]
		if last.Kind != "ng15-restart" || string(last.Result) != tc.want {
			t.Errorf("%s: %+v, want ng15-restart %s", tc.name, last, tc.want)
		}
		for _, o := range obs[:len(obs)-1] {
			if o.Result != "holds" {
				t.Errorf("%s: %s, want M19's rows to hold", tc.name, kinds(obs))
				break
			}
		}
	}
	// A rollback that failed fails beside it.
	relay.Log = m19Log(queries[0].CallID, "0", "1")
	if obs, _ := NG15Restart(r, queries, relay, Restart{pod("old", corev1.ConditionTrue), pod("new", corev1.ConditionTrue), between, replaced}); obs[5].Kind != "ng15-gate" || obs[5].Result != "fail" {
		t.Errorf("rolled-back 0: %s, want ng15-gate to fail", kinds(obs))
	}
}

// The relay's Pod drains, and Kamailio's container restarts in its Pod.
func TestRestartInPlace(t *testing.T) {
	t.Parallel()
	r, queries, notDrained := m19Run(t)
	const drainLine = "time=2026-12-12T12:55:01.000Z level=INFO msg=\"drain requested\" epoch=ep-1\n"
	relay, late := notDrained, notDrained
	relay.Log, late.Log = strings.Replace(relay.Log, "\n", "\n"+drainLine, 1), late.Log+drainLine
	call, reinvite := r.offers()
	between := call.Add(reinvite.Sub(call) / 2)
	pod := func(name string, restarts int32) (p corev1.Pod) {
		p.UID, p.Status.Conditions = "u1", []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: name, RestartCount: restarts,
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(between)}}}}
		return p
	}
	deleted := pod("relay", 0)
	deleted.DeletionTimestamp = new(metav1.NewTime(between))
	drain, again := Restart{pod("relay", 0), deleted, between, draining}, Restart{pod("kamailio", 1), pod("kamailio", 2), between, restarted}
	for _, tc := range []struct {
		name string
		from Restart
		edit func(*Restart)
		want string
	}{
		{"the relay drains", drain, func(*Restart) {}, "holds"},
		{"another relay", drain, func(s *Restart) { s.After.UID = "u2" }, "void"},
		{"a relay not deleted", drain, func(s *Restart) { s.After.DeletionTimestamp = nil }, "void"},
		{"a relay deleted before", drain, func(s *Restart) { s.Before = s.After }, "void"},
		{"a relay that ended", drain, func(s *Restart) { s.After.Status.ContainerStatuses[0].State = corev1.ContainerState{} }, "void"},
		{"Kamailio restarted", again, func(*Restart) {}, "holds"},
		{"another Kamailio", again, func(s *Restart) { s.After.UID = "u2" }, "void"},
		{"no restart", again, func(s *Restart) { s.After.Status.ContainerStatuses[0].RestartCount = 1 }, "void"},
		{"two restarts", again, func(s *Restart) { s.After.Status.ContainerStatuses[0].RestartCount = 3 }, "void"},
		{"not Ready", again, func(s *Restart) { s.After.Status.Conditions = nil }, "void"},
		{"not running", again, func(s *Restart) { s.After.Status.ContainerStatuses[0].State = corev1.ContainerState{} }, "void"},
		{"no container", again, func(s *Restart) { s.After.Status.ContainerStatuses = nil }, "void"},
		{"started after the re-INVITE", again, func(s *Restart) {
			s.After.Status.ContainerStatuses[0].State.Running.StartedAt = metav1.NewTime(reinvite.Add(time.Second))
		}, "void"},
	} {
		s := tc.from
		s.After = *s.After.DeepCopy()
		tc.edit(&s)
		obs, _ := NG15Restart(r, queries, relay, s)
		if got, want := resultsOf(obs), strings.Repeat("holds ", 7)+tc.want; got != want {
			t.Errorf("%s: %s, want %s: %+v", tc.name, got, want, obs[len(obs)-1])
		}
	}
	for _, l := range []RelayLog{notDrained, late} {
		if obs, _ := NG15Restart(r, queries, l, drain); obs[len(obs)-1].Result != "void" {
			t.Errorf("no drain before the first rollback: %+v, want it void", obs[len(obs)-1])
		}
	}
}

func TestReadRestart(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "restart"), 0o755); err != nil {
		t.Fatal(err)
	}
	read := func(before, after, at string) (Restart, map[string]string) {
		for i, s := range []string{before, after, at} {
			if err := os.WriteFile(filepath.Join(dir, restartFiles[i]), []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		unread := map[string]string{}
		return readRestart(dir, unread), unread
	}
	const one, two = `{"items": [{"metadata": {"uid": "u1"}}]}`, `{"items": [{}, {}]}`
	s, unread := read(one, one, "1798300800.250000000\n")
	if len(unread) != 0 || s.Before.UID != "u1" || s.After.UID != "u1" || !s.Deleted.Equal(time.UnixMilli(1798300800250)) {
		t.Errorf("readRestart = %+v, unread %v", s, unread)
	}
	if _, unread := read(two, "", ""); len(unread) != 3 {
		t.Errorf("two Pods and two empty files: unread %v, want all three", fmt.Sprint(unread))
	}
	if unread := map[string]string{}; readRestart(t.TempDir(), unread).Before.UID != "" || len(unread) != 3 {
		t.Errorf("no files: unread %v, want all three", unread)
	}
}

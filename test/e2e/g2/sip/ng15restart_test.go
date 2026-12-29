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
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestNG15Restart(t *testing.T) {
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
		obs, _ := NG15Restart(run, queries, relay, Restart{pod("old", corev1.ConditionTrue), pod(tc.after, tc.ready), tc.deleted})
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
	if obs, _ := NG15Restart(r, queries, relay, Restart{pod("old", corev1.ConditionTrue), pod("new", corev1.ConditionTrue), between}); obs[5].Kind != "ng15-gate" || obs[5].Result != "fail" {
		t.Errorf("rolled-back 0: %s, want ng15-gate to fail", kinds(obs))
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

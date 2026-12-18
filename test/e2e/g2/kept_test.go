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

package g2

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func TestKept(t *testing.T) {
	a := epochOf("re-1", "u1", "e1", "Ended")
	draining := epochOf("re-1", "u1", "e1", "Draining")
	other := epochOf("re-2", "u2", "e2", "Registrable")
	other.Spec.Block = "b2"
	for _, tc := range []struct {
		name   string
		before v1alpha1.RelayEpoch
		during []v1alpha1.RelayEpoch
		want   string // in the error; "" for none
	}{
		{name: "passes", before: epochOf("re-1", "u1", "e1", "Registrable"), during: []v1alpha1.RelayEpoch{draining, other}},
		{name: "new epoch", before: epochOf("re-1", "u1", "e0", "Registrable"), during: []v1alpha1.RelayEpoch{draining},
			want: "before the drain, RelayEpoch re-1 had Claim UID u1 and epoch e0; at the end u1 and e1"},
		{name: "not draining", before: a, during: []v1alpha1.RelayEpoch{epochOf("re-1", "u1", "e1", "Registrable")},
			want: `during the drain, RelayEpoch re-1 was "Registrable", want Draining`},
		{name: "block shared", before: a, during: []v1alpha1.RelayEpoch{draining, epochOf("re-3", "u3", "e3", "Starting")},
			want: "during the drain, RelayEpoch re-3 also had block b0"},
		{name: "gone", before: a, during: []v1alpha1.RelayEpoch{other}, want: "during the drain, no RelayEpoch re-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Kept(tc.before, tc.during, a)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Kept() = %v, want %q in it", err, tc.want)
			}
		})
	}
}

func TestOnly(t *testing.T) {
	rs := []journal.Record{{Kind: journal.Request, CallID: "c1"}, {Kind: journal.Seal, ID: "e1"}}
	if err := Only(rs, "c1"); err != nil {
		t.Errorf("Only() = %v, want nil", err)
	}
	rs = append(rs, journal.Record{Kind: journal.Request, CallID: "c2"}, journal.Record{Kind: journal.Reply, CallID: "c2"})
	if err := Only(rs, "c1"); err == nil || err.Error() != `the drained relay's journal has calls ["c2"] besides c1` {
		t.Errorf("Only() = %v, want c2 named once", err)
	}
}

func TestWaiting(t *testing.T) {
	cond := func(reason, msg string) []corev1.PodCondition {
		return []corev1.PodCondition{{Type: corev1.PodScheduled, Reason: reason, Message: msg}}
	}
	for _, tc := range []struct {
		name string
		pod  corev1.Pod
		want string // in the error; "" for none
	}{
		{name: "waits", pod: pod("relay-4", "", cond(corev1.PodReasonUnschedulable, "0/3 nodes are available: 1 cannot allocate all claims."))},
		{name: "scheduled", pod: pod("relay-4", "w1", nil), want: `relay-4 was on node "w1"`},
		{name: "waits for something else", pod: pod("relay-4", "", cond(corev1.PodReasonUnschedulable, "0/3 nodes are available: 3 Insufficient cpu.")), want: "not waiting for a block"},
		{name: "missing", pod: pod("relay-3", "", nil), want: "no Pod relay-4 while call A ran"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := waiting([]corev1.Pod{tc.pod}, "relay-4")
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("waiting() = %v, want %q in it", err, tc.want)
			}
		})
	}
}

// pod is Pod name on node with conds.
func pod(name, node string, conds []corev1.PodCondition) corev1.Pod {
	p := corev1.Pod{Spec: corev1.PodSpec{NodeName: node}, Status: corev1.PodStatus{Conditions: conds}}
	p.Name = name
	return p
}

func TestSameBoot(t *testing.T) {
	for _, tc := range []struct {
		boots string
		ok    bool
	}{
		{"b-1\nb-1\nb-1\n", true},
		{"b-1\nb-2\nb-1\n", false},
		{"b-1\nb-1\n", false},
		{"", false},
	} {
		if err := sameBoot([]byte(tc.boots)); (err == nil) != tc.ok {
			t.Errorf("sameBoot(%q) = %v, want ok %t", tc.boots, err, tc.ok)
		}
	}
}

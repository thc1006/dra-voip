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

package g3

import (
	"encoding/json"
	"testing"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func result(t *testing.T, claim, cdi, msg string) events.Event {
	t.Helper()
	b, err := json.Marshal(map[string]string{"claim": claim, "cdiID": cdi, "error": msg})
	if err != nil {
		t.Fatal(err)
	}
	return events.Event{Kind: "prepare-result", Data: b}
}

// refused is relay-x bound to w with claim c, refused once for its
// revoked UID, and a watch that saw it waiting.
func refused(t *testing.T) Refused {
	x := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-x", UID: "p1"}, Spec: corev1.PodSpec{NodeName: "w"}}
	waiting := x
	waiting.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{}}}}
	return Refused{
		Pod: x,
		Claim: resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{Name: "c", UID: "u1"},
			Status: resourceapi.ResourceClaimStatus{Allocation: &resourceapi.AllocationResult{}}},
		Record: []events.Event{result(t, "u1", "", "ClaimRevoked: claim u1 was unprepared")},
		Pods:   []corev1.Pod{waiting},
		Whole:  true,
	}
}

func TestD12Precondition(t *testing.T) {
	unbound := refused(t)
	unbound.Pod.Spec.NodeName = ""
	other := refused(t)
	other.Record = []events.Event{result(t, "u1", "", "BlockHeld: b1")}
	none := refused(t)
	none.Record = nil
	tests := []struct {
		name string
		r    Refused
		want runjson.JudgmentResult
	}{
		{"revoked after the bind", refused(t), "holds"},
		{"not bound", unbound, "void"},
		{"another refusal first", other, "void"},
		{"no Prepare", none, "void"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := D12Precondition(tt.r); got.Result != tt.want {
				t.Errorf("D12Precondition() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

func TestSafeRefusal(t *testing.T) {
	granted := refused(t)
	granted.Record = append(granted.Record, result(t, "u1", "dra.voip/block=b1", ""))
	ran := refused(t)
	running := ran.Pods[0]
	running.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
	ran.Pods = append(ran.Pods, running)
	cut := refused(t)
	cut.Whole = false
	tests := []struct {
		name string
		r    Refused
		want runjson.JudgmentResult
	}{
		{"refused throughout", refused(t), "holds"},
		{"a later Prepare granted", granted, "fail"},
		{"the container ran", ran, "fail"},
		{"watch cut", cut, "void"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SafeRefusal(tt.r); got.Result != tt.want {
				t.Errorf("SafeRefusal() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

func TestReplaced(t *testing.T) {
	stuck := refused(t)
	replaced := refused(t)
	gone := replaced.Pods[0]
	gone.DeletionTimestamp = &metav1.Time{}
	claim := "relay-y-claim"
	y := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-y", UID: "p2"}, Status: corev1.PodStatus{
		ResourceClaimStatuses: []corev1.PodResourceClaimStatus{{Name: "endpoint", ResourceClaimName: &claim}}}}
	ready := y
	ready.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	replaced.Pods = append(replaced.Pods, gone, y, ready)
	notReady := refused(t)
	notReady.Pods = append(notReady.Pods, gone, y)
	tests := []struct {
		name string
		r    Refused
		want [2]runjson.JudgmentResult
	}{
		{"stuck", stuck, [2]runjson.JudgmentResult{"fail", "fail"}},
		{"replaced and Ready", replaced, [2]runjson.JudgmentResult{"holds", "holds"}},
		{"replaced, not Ready", notReady, [2]runjson.JudgmentResult{"holds", "fail"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Replaced(tt.r)
			for i, o := range got {
				if o.Result != tt.want[i] {
					t.Errorf("%s = %s %q, want %s", o.Kind, o.Result, o.Reasons, tt.want[i])
				}
			}
		})
	}
}

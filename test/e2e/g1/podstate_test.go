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

package g1

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestOtherCauses(t *testing.T) {
	node := func(name string, conds ...corev1.NodeCondition) corev1.Node {
		return corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.NodeStatus{Conditions: conds}}
	}
	ready := node("w", corev1.NodeCondition{Type: corev1.NodeReady, Status: corev1.ConditionTrue})
	unknown := node("w2", corev1.NodeCondition{Type: corev1.NodeReady, Status: corev1.ConditionUnknown})
	pod := func(reason, image string) corev1.Pod {
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p"}, Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
			{Image: image, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: "not found"}}}}}}
	}
	initPod := pod("", "")
	initPod.Status.InitContainerStatuses, initPod.Status.ContainerStatuses = pod("ErrImageNeverPull", "a").Status.ContainerStatuses, nil
	for _, tc := range []struct {
		name string
		pod  corev1.Pod
		node corev1.Node
		want []string
	}{
		{"a crashing Pod on a Ready node", pod("CrashLoopBackOff", "a"), ready, nil},
		{"a node that stopped reporting", pod("CrashLoopBackOff", "a"), unknown, []string{"node w2 is not Ready"}},
		{"a node without the condition", pod("CrashLoopBackOff", "a"), node("w3"), []string{"node w3 is not Ready"}},
		{"a loaded image", pod("ImagePullBackOff", "a"), ready, []string{"p: ImagePullBackOff of the loaded image a: not found"}},
		{"an init container's loaded image", initPod, ready, []string{"p: ErrImageNeverPull of the loaded image a: not found"}},
		{"an image that was not loaded", pod("ImagePullBackOff", "b"), ready, nil},
	} {
		if got := OtherCauses([]corev1.Pod{tc.pod}, []corev1.Node{tc.node}, []string{"a"}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: OtherCauses() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestPodState(t *testing.T) {
	exited := func(code int32) corev1.ContainerState {
		return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code}}
	}
	for _, tc := range []struct {
		name   string
		status corev1.PodStatus
		want   string
	}{
		{"running", corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "c", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}}, "Pod p Running"},
		{"unschedulable", corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/3 nodes"}}},
			"Pod p Pending, not PodScheduled: Unschedulable 0/3 nodes"},
		{"crashing", corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{
			{Name: "c", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}, LastTerminationState: exited(82)}}},
			"Pod p Running, c waits: CrashLoopBackOff, c exited 82"},
		{"a failed init container", corev1.PodStatus{Phase: corev1.PodFailed,
			InitContainerStatuses: []corev1.ContainerStatus{{Name: "i", State: exited(1)}}}, "Pod p Failed, i exited 1"},
	} {
		if got := PodState(corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p"}, Status: tc.status}); got != tc.want {
			t.Errorf("%s: PodState() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

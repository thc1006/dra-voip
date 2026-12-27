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
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestLostLogs(t *testing.T) {
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	waiting := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	for _, tc := range []struct {
		name            string
		state           corev1.ContainerState
		log             string
		restarts, ended int32
		lost            bool
	}{
		{"no restart", running, "l", 0, 0, false},
		{"no log of a container that runs", running, "", 0, 0, true},
		{"never started", waiting, "", 0, 0, false},
		{"a restart and both logs", running, "l", 1, 1, false},
		{"a restart after the read", running, "l", 1, 0, true},
		{"more restarts than kubelet keeps logs", running, "l", 2, 1, true},
		{"the second container ended too", waiting, "l", 1, 1, true},
	} {
		var pod corev1.Pod
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "node", RestartCount: tc.restarts, State: tc.state}}
		if why := LostLogs(pod, []byte(tc.log), tc.ended); (why != "") != tc.lost {
			t.Errorf("%s: LostLogs: %q, want lost %t", tc.name, why, tc.lost)
		}
	}
}

// A Pod that the case did not replace itself, or that no Pod replaced,
// took its log with it.
func TestFirstPodsLost(t *testing.T) {
	pod := func(node, generation, uid string) corev1.Pod {
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: types.UID(uid), Labels: map[string]string{"pod-template-generation": generation}},
			Spec: corev1.PodSpec{NodeName: node}}
	}
	ds := appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{appsv1.DeprecatedTemplateGeneration: "2"}}}
	for _, tc := range []struct {
		name string
		seen []corev1.Pod
		now  []corev1.Pod
		lost int
	}{
		{"the same Pods", []corev1.Pod{pod("a", "2", "u1"), pod("b", "2", "u2")}, []corev1.Pod{pod("a", "2", "u1"), pod("b", "2", "u2")}, 0},
		{"another Pod", []corev1.Pod{pod("a", "2", "u1")}, []corev1.Pod{pod("a", "2", "u3")}, 1},
		{"another Pod, seen since", []corev1.Pod{pod("a", "2", "u1"), pod("a", "2", "u3")}, []corev1.Pod{pod("a", "2", "u3")}, 1},
		{"no Pod", []corev1.Pod{pod("a", "2", "u1"), pod("b", "2", "u2")}, nil, 2},
		{"replaced for a new template", []corev1.Pod{pod("a", "1", "u1"), pod("a", "2", "u3")}, []corev1.Pod{pod("a", "2", "u3")}, 0},
		{"seen before it had a node", []corev1.Pod{pod("", "2", "u1")}, nil, 0},
	} {
		var first firstPods
		first.see(tc.seen...)
		if why := first.lost(ds, tc.now); len(why) != tc.lost {
			t.Errorf("%s: lost %q, want %d", tc.name, why, tc.lost)
		}
	}
}

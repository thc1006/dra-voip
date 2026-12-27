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

	corev1 "k8s.io/api/core/v1"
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

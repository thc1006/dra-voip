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
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// answered are the scrapes of a cluster whose workers w and w2 run
// dra-voip-node, and w voip-controller, when each Pod answered.
func answered() Scrapes {
	s := Scrapes{Texts: map[string][]byte{}, Loaded: []string{"node@sha256:a"}}
	for _, p := range [][2]string{{"dra-voip-node", "w"}, {"dra-voip-node", "w2"}, {"voip-controller", "w"}} {
		s.Texts[p[0]+"-"+p[1]] = []byte("up 1\n")
		s.Pods = append(s.Pods, corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: p[0] + "-" + p[1], Labels: map[string]string{"app.kubernetes.io/name": p[0]}},
			Spec: corev1.PodSpec{NodeName: p[1]}, Status: corev1.PodStatus{Phase: corev1.PodRunning}})
	}
	for _, n := range []string{"w", "w2"} {
		s.Nodes = append(s.Nodes, corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: n},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}})
	}
	return s
}

func TestMetricsServed(t *testing.T) {
	// silent is answered without the scrape of dra-voip-node on w2, whose
	// container is in state st.
	silent := func(st corev1.ContainerStatus) Scrapes {
		s := answered()
		delete(s.Texts, "dra-voip-node-w2")
		st.Name = "node"
		s.Pods[1].Status.ContainerStatuses = []corev1.ContainerStatus{st}
		return s
	}
	waits := func(reason, image string) corev1.ContainerStatus {
		return corev1.ContainerStatus{Image: image, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}}
	}
	running := corev1.ContainerStatus{State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}
	crashing := waits("CrashLoopBackOff", "node@sha256:a")
	crashing.LastTerminationState.Terminated = &corev1.ContainerStateTerminated{ExitCode: 82}
	empty := silent(running)
	empty.Texts["dra-voip-node-w2"] = nil
	down := silent(running)
	down.Nodes[1].Status.Conditions[0].Status = corev1.ConditionUnknown
	otherDown := silent(running)
	otherDown.Nodes[0].Status.Conditions[0].Status = corev1.ConditionUnknown
	leaving := silent(running)
	leaving.Pods[1].DeletionTimestamp = &metav1.Time{Time: time.Unix(1, 0)}
	unlisted := silent(running)
	unlisted.Pods = nil
	noNodes := silent(running)
	noNodes.Nodes = nil
	controller := answered()
	delete(controller.Texts, "voip-controller-w")
	evicted := answered()
	evicted.Pods = slices.Insert(evicted.Pods, 0, evicted.Pods[2])
	evicted.Pods[0].Spec.NodeName, evicted.Pods[0].Status.Phase = "w2", corev1.PodFailed
	noController := answered()
	noController.Pods = noController.Pods[:2]
	for _, tc := range []struct {
		name string
		s    Scrapes
		want runjson.JudgmentResult
		why  string
	}{
		{"each Pod answered", answered(), "holds", ""},
		{"a running Pod did not answer", silent(running), "fail", "dra-voip-node-w2 Running"},
		{"a running Pod answered nothing", empty, "fail", "dra-voip-node-w2 Running"},
		{"a Pod crashes", silent(crashing), "fail", "node exited 82"},
		{"a Pod asks for an image that was not loaded", silent(waits("ErrImagePull", "node@sha256:b")), "fail", "node waits: ErrImagePull"},
		{"kubelet lacks the loaded image", silent(waits("ErrImagePull", "node@sha256:a")), "void", "ErrImagePull of the loaded image"},
		{"the Pod's node is not Ready", down, "void", "node w2 is not Ready"},
		{"another node is not Ready", otherDown, "fail", "dra-voip-node-w2 Running"},
		{"the Pod is being deleted", leaving, "void", "no dra-voip-node Pod was listed on w2"},
		{"the Pods were not listed", unlisted, "void", "no dra-voip-node Pod was listed on w2"},
		{"the nodes were not listed", noNodes, "void", "was not listed"},
		{"voip-controller did not answer", controller, "fail", "voip-controller-w Running"},
		{"an evicted voip-controller is listed first", evicted, "holds", ""},
		{"no voip-controller was listed", noController, "void", "no voip-controller Pod"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := MetricsServed(tc.s, []string{"w", "w2"})
			if got.Result != tc.want || !strings.Contains(fmt.Sprint(got.Reasons), tc.why) {
				t.Errorf("MetricsServed() = %s %q, want %s for %q", got.Result, got.Reasons, tc.want, tc.why)
			}
		})
	}
}

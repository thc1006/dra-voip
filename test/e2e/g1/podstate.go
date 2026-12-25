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

	corev1 "k8s.io/api/core/v1"
)

// NodeReady reports whether n's Ready condition is True.
func NodeReady(n corev1.Node) bool {
	return slices.ContainsFunc(n.Status.Conditions, func(c corev1.NodeCondition) bool {
		return c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue
	})
}

// OtherCauses says what in the cluster, not in the build under test, can
// keep pods from running: a node of nodes that is not Ready, or an image of
// loaded, which the test loaded, that kubelet lacks.
func OtherCauses(pods []corev1.Pod, nodes []corev1.Node, loaded []string) []string {
	var why []string
	for _, n := range nodes {
		if !NodeReady(n) {
			why = append(why, "node "+n.Name+" is not Ready")
		}
	}
	for _, p := range pods {
		for _, cs := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
			if w := cs.State.Waiting; w != nil && strings.Contains(w.Reason, "Image") && slices.Contains(loaded, cs.Image) {
				why = append(why, fmt.Sprintf("%s: %s of the loaded image %s: %s", p.Name, w.Reason, cs.Image, w.Message))
			}
		}
	}
	return why
}

// PodState describes p by its phase, the conditions that are not True and
// the containers that wait or ended.
func PodState(p corev1.Pod) string {
	s := fmt.Sprintf("Pod %s %s", p.Name, p.Status.Phase)
	for _, c := range p.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			s += fmt.Sprintf(", not %s: %s %s", c.Type, c.Reason, c.Message)
		}
	}
	for _, cs := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		if w := cs.State.Waiting; w != nil {
			s += fmt.Sprintf(", %s waits: %s", cs.Name, w.Reason)
		}
		for _, t := range []*corev1.ContainerStateTerminated{cs.State.Terminated, cs.LastTerminationState.Terminated} {
			if t != nil {
				s += fmt.Sprintf(", %s exited %d", cs.Name, t.ExitCode)
			}
		}
	}
	return s
}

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

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
)

// podKey is a node and a generation of the template of dra-voip-node's
// DaemonSet.
type podKey struct{ node, generation string }

// firstPods are the first Pods of dra-voip-node that a run saw. A case that
// replaces them changes the template, or forgets the Pod. Any other new Pod
// means that the log of the one before is gone.
type firstPods map[podKey]types.UID

func (f *firstPods) see(pods ...corev1.Pod) {
	if *f == nil {
		*f = firstPods{}
	}
	for _, p := range pods {
		key := podKey{p.Spec.NodeName, p.Labels["pod-template-generation"]}
		if _, ok := (*f)[key]; !ok && key.node != "" {
			(*f)[key] = p.UID
		}
	}
}

// lost returns why logs are missing from pods, the Pods that ds has now.
func (f firstPods) lost(ds appsv1.DaemonSet, pods []corev1.Pod) []string {
	var why []string
	for key, uid := range f {
		if key.generation == ds.Annotations[appsv1.DeprecatedTemplateGeneration] &&
			!slices.ContainsFunc(pods, func(p corev1.Pod) bool { return p.UID == uid }) {
			why = append(why, fmt.Sprintf("the Pod %s of dra-voip-node on %s is gone, and its log with it", uid, key.node))
		}
	}
	slices.Sort(why)
	return why
}

// LostLogs returns why the logs read of a Pod lack a container: pod is the
// Pod read after them, log what kubectl logs gave without --previous, and
// ended how many ended containers' logs were read.
func LostLogs(pod corev1.Pod, log []byte, ended int32) string {
	for _, c := range pod.Status.ContainerStatuses {
		if len(log) == 0 && (c.RestartCount > 0 || c.State.Running != nil || c.State.Terminated != nil) {
			return fmt.Sprintf("no log of container %s of Pod %s was read", c.Name, pod.Name)
		}
		if c.RestartCount != ended {
			return fmt.Sprintf("container %s of Pod %s restarted %d times, and %d logs of ended containers were read",
				c.Name, pod.Name, c.RestartCount, ended)
		}
		// kubectl logs then gives the last ended container's log with and
		// without --previous.
		if ended > 0 && c.State.Waiting != nil {
			return fmt.Sprintf("container %s of Pod %s waits to start again, so the log of the container before its last was not read", c.Name, pod.Name)
		}
	}
	return ""
}

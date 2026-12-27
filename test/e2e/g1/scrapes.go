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
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// Scrapes are the metrics that dra-voip-node and voip-controller served, by
// app name and node, the chart's Pods and the nodes as listed after that,
// and the images that the test loaded.
type Scrapes struct {
	Texts  map[string][]byte
	Pods   []corev1.Pod
	Nodes  []corev1.Node
	Loaded []string
}

// MetricsServed judges metrics-served: the dra-voip-node of each of workers
// and voip-controller served their metrics.
func MetricsServed(s Scrapes, workers []string) Observation {
	o := check{kind: metricsServed}
	for _, w := range workers {
		s.served(&o, "dra-voip-node", w)
	}
	i := slices.IndexFunc(s.Pods, func(p corev1.Pod) bool { return runs(p, "voip-controller") })
	if i < 0 {
		o.voidf("observation-requirement", "no voip-controller Pod was listed")
	} else {
		s.served(&o, "voip-controller", s.Pods[i].Spec.NodeName)
	}
	return o.done()
}

// served adds to o why the Pod of app on node served no metrics, if it did
// not. That fails o, unless the Pod or its node was not listed or one of
// OtherCauses kept the Pod from running.
func (s Scrapes) served(o *check, app, node string) {
	if len(s.Texts[app+"-"+node]) > 0 {
		return
	}
	i := slices.IndexFunc(s.Pods, func(p corev1.Pod) bool { return runs(p, app) && p.Spec.NodeName == node })
	if i < 0 {
		o.voidf("observation-requirement", "no %s Pod was listed on %s", app, node)
		return
	}
	// A Pod without a node can wait for any of them.
	var nodes []corev1.Node
	for _, n := range s.Nodes {
		if node == "" || n.Name == node {
			nodes = append(nodes, n)
		}
	}
	if len(nodes) == 0 {
		o.voidf("observation-requirement", "the node %q of %s was not listed", node, s.Pods[i].Name)
		return
	}
	if why := OtherCauses(s.Pods[i:i+1], nodes, s.Loaded); len(why) > 0 {
		o.voidf("observation-requirement", "%s served no metrics: %s", s.Pods[i].Name, strings.Join(why, "; "))
		return
	}
	o.fail("no metrics on %q from %s", node, PodState(s.Pods[i]))
}

// runs reports whether p is a Pod of the chart's app that has not ended, as
// an evicted one has, and is not being deleted.
func runs(p corev1.Pod, app string) bool {
	return p.Labels["app.kubernetes.io/name"] == app && p.DeletionTimestamp == nil &&
		p.Status.Phase != corev1.PodFailed && p.Status.Phase != corev1.PodSucceeded
}

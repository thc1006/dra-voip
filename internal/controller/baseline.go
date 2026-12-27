//go:build dravoip_baseline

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

package controller

import (
	"cmp"
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// blockAnnotation names the block that the baseline build of
// voip-controller chose for a relay Pod.
const blockAnnotation = "dra.voip/block"

// A nodeBlock is a block of the inventory and the node that owns it.
type nodeBlock struct{ node, block string }

// freeBlock returns the first block, by node and name, that the baseline
// build grants, that is on one of nodes if any, and that no Pod of pods
// holds. A Pod holds its block until it has ended. The controller does not
// see a block that cools down or is held for another reason: the node
// refuses it, and only the node grants.
func freeBlock(records []v1alpha1.EndpointOwnership, pods []*corev1.Pod, nodes []string) (nodeBlock, bool) {
	held := map[string]bool{}
	for _, p := range pods {
		if p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
			held[p.Annotations[blockAnnotation]] = true
		}
	}
	var free []nodeBlock
	for _, eo := range records {
		if eo.Spec.Retired || len(eo.Spec.Owners) == 0 {
			continue
		}
		node := eo.Spec.Owners[len(eo.Spec.Owners)-1].NodeName
		if len(nodes) > 0 && !slices.Contains(nodes, node) {
			continue
		}
		for _, b := range eo.Spec.Blocks {
			if b.Authority == string(endpoint.BuildAuthority) && !b.Retired && !held[b.Name] {
				free = append(free, nodeBlock{node, b.Name})
			}
		}
	}
	if len(free) == 0 {
		return nodeBlock{}, false
	}
	return slices.MinFunc(free, func(a, b nodeBlock) int {
		return cmp.Or(cmp.Compare(a.node, b.node), cmp.Compare(a.block, b.block))
	}), true
}

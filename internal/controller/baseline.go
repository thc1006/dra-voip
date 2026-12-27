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
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// What the baseline build of voip-controller writes into a relay Pod in
// place of a claim: the block it chose, the UUID of the grant it asks the
// node for, the node, and the gate that the node removes once it has
// granted the block.
const (
	blockAnnotation = "dra.voip/block"
	grantAnnotation = "dra.voip/grant"
	nodeLabel       = "dra.voip/baseline-node"
	grantGate       = "dra.voip/baseline-grant"
)

// The directories of a grant on the node, and where the relay reads its
// configuration: files.ClaimsDir, JournalDir and MountDir, which would link
// CDI in here.
const (
	claimsDir  = "/var/lib/dra-voip/claims"
	journalDir = "/var/lib/dra-voip/journal"
	configDir  = "/etc/dra-voip"
)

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

// place chooses a block for a relay of ns on one of nodes if any. The
// function it returns makes a relay Pod ask for that block.
func (r *Relays) place(ctx context.Context, ns string, nodes []string) (func(*corev1.Pod), error) {
	records, err := r.Records.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	// Start's informers may not have seen the last Pod created yet.
	var pods []*corev1.Pod
	namespaces := map[string]bool{ns: true}
	for n := range r.pods {
		namespaces[n] = true
	}
	for n := range namespaces {
		l, err := r.client.CoreV1().Pods(n).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		for i := range l.Items {
			pods = append(pods, &l.Items[i])
		}
	}
	for _, p := range r.admitted {
		pods = append(pods, p)
	}
	b, ok := freeBlock(records.Items, pods, nodes)
	if !ok {
		return nil, errors.New("no block is free on its nodes")
	}
	grant := uuid.NewString()
	return func(pod *corev1.Pod) { ask(pod, b, grant) }, nil
}

// ask makes pod ask b's node for grant of b's block instead of a claim. The
// Pod waits at the gate until the node has made the grant's directories.
func ask(pod *corev1.Pod, b nodeBlock, grant string) {
	pod.Annotations[blockAnnotation], pod.Annotations[grantAnnotation] = b.block, grant
	pod.Labels = map[string]string{nodeLabel: b.node}
	pod.Spec.SchedulingGates = []corev1.PodSchedulingGate{{Name: grantGate}}
	pod.Spec.Affinity = nodeAffinity([]string{b.node})
	pod.Spec.ResourceClaims = nil
	relay := &pod.Spec.Containers[0]
	relay.Resources.Claims = nil
	dir := func(name, host, mount string, readOnly bool) {
		pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{
			HostPath: &corev1.HostPathVolumeSource{Path: host + "/" + grant, Type: new(corev1.HostPathDirectory)}}})
		relay.VolumeMounts = append(relay.VolumeMounts, corev1.VolumeMount{Name: name, MountPath: mount, ReadOnly: readOnly})
	}
	dir("config", claimsDir, configDir, true)
	dir("journal", journalDir, journalDir, false)
}

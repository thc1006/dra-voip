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
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// record is the EndpointOwnership of an IP that was old's and is node's.
func record(node string, blocks ...v1alpha1.BlockEntry) v1alpha1.EndpointOwnership {
	return v1alpha1.EndpointOwnership{Spec: v1alpha1.EndpointOwnershipSpec{Blocks: blocks, Owners: []v1alpha1.Owner{{NodeName: "old"}, {NodeName: node}}}}
}

func TestBaselineFreeBlock(t *testing.T) {
	block := func(name string) v1alpha1.BlockEntry { return v1alpha1.BlockEntry{Name: name, Authority: "baseline"} }
	retired, gone := block("a0"), record("worker-a", block("a0"))
	retired.Retired, gone.Spec.Retired = true, true
	records := []v1alpha1.EndpointOwnership{record("worker-b", block("b1")), gone, {Spec: v1alpha1.EndpointOwnershipSpec{Blocks: []v1alpha1.BlockEntry{block("a0")}}},
		record("worker-a", block("a2"), retired, v1alpha1.BlockEntry{Name: "a0", Authority: "dra"}, block("a1"))}
	pod := func(block string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{blockAnnotation: block}}, Status: corev1.PodStatus{Phase: phase}}
	}
	for _, tc := range []struct {
		name  string
		pods  []*corev1.Pod
		nodes []string
		want  nodeBlock // none when zero
	}{
		{"any node", nil, nil, nodeBlock{"worker-a", "a1"}},
		{"one node", nil, []string{"worker-b"}, nodeBlock{"worker-b", "b1"}},
		{"two nodes", nil, []string{"worker-b", "worker-a"}, nodeBlock{"worker-a", "a1"}},
		{"a node that lost its record", nil, []string{"old"}, nodeBlock{}},
		{"a Pod waits with a1", []*corev1.Pod{pod("a1", corev1.PodPending)}, nil, nodeBlock{"worker-a", "a2"}},
		{"a Pod not reported yet has a1", []*corev1.Pod{pod("a1", "")}, nil, nodeBlock{"worker-a", "a2"}},
		{"a1's Pods ended", []*corev1.Pod{pod("a1", corev1.PodFailed), pod("a1", corev1.PodSucceeded)}, nil, nodeBlock{"worker-a", "a1"}},
		{"a1's node lost, the Pod unknown", []*corev1.Pod{pod("a1", "Unknown")}, nil, nodeBlock{"worker-a", "a2"}},
		{"none left on the node", []*corev1.Pod{pod("b1", corev1.PodRunning)}, []string{"worker-b"}, nodeBlock{}},
	} {
		if got, ok := freeBlock(records, tc.pods, tc.nodes); got != tc.want || ok != (tc.want != nodeBlock{}) {
			t.Errorf("%s: freeBlock = %v, %v, want %v", tc.name, got, ok, tc.want)
		}
	}
}

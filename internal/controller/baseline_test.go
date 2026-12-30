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
	"context"
	"maps"
	"path"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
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
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{endpoint.BlockAnnotation: block}}, Status: corev1.PodStatus{Phase: phase}}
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

// inventory is an Ownerships of fixed records.
type inventory []v1alpha1.EndpointOwnership

func (i inventory) List(context.Context, metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error) {
	return &v1alpha1.EndpointOwnershipList{Items: i}, nil
}

// The baseline controller gives each relay a block of its own, across the
// managed namespaces, and admits none without a block.
func TestBaselineRelays(t *testing.T) {
	block := func(name string) v1alpha1.BlockEntry { return v1alpha1.BlockEntry{Name: name, Authority: "baseline"} }
	other := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-9", Namespace: "voip-ns2", Annotations: map[string]string{endpoint.BlockAnnotation: "a1"}}}
	c := cluster(ledger(nil), other)
	withRequests := images
	withRequests.Resources.Requests = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")}
	r := NewRelays(c, relaysOf(map[string]string{"relay-1": "worker-a", "relay-2": "worker-a,worker-b", "relay-3": "worker-a"}), withRequests, new(events).warn, quiet)
	r.Records = inventory{record("worker-a", block("a1"), block("a2")), record("worker-b", block("b1"))}
	r.pods = map[string]cache.Store{"voip-ns2": nil} // the other managed namespace
	err := r.sync(t.Context(), "voip-ns1")
	if err == nil || !strings.Contains(err.Error(), "relay relay-3: no block is free") {
		t.Errorf("sync = %v, want no block for relay-3", err)
	}
	if l := ledgerData(t, c); len(l) != 3 {
		t.Errorf("ledger %q, want the marker, relay-1 and relay-2", l)
	}
	grants := map[string]bool{}
	for name, want := range map[string]nodeBlock{"relay-1": {"worker-a", "a2"}, "relay-2": {"worker-b", "b1"}} {
		p, err := c.CoreV1().Pods("voip-ns1").Get(t.Context(), name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		grant := p.Annotations[endpoint.GrantAnnotation]
		if got := (nodeBlock{p.Labels[endpoint.NodeLabel], p.Annotations[endpoint.BlockAnnotation]}); got != want || files.ValidUID(grant) != nil || grants[grant] {
			t.Errorf("%s has %v and grant %q, want %v and a UUID of its own", name, got, grant, want)
		}
		grants[grant] = true
		if got := nodesOf(t, p); !reflect.DeepEqual(got, []string{want.node}) {
			t.Errorf("%s may run on %q, want %s", name, got, want.node)
		}
		relay := p.Spec.Containers[0]
		if g := p.Spec.SchedulingGates; len(g) != 1 || g[0].Name != endpoint.GrantGate || p.Spec.ResourceClaims != nil || relay.Resources.Claims != nil {
			t.Errorf("%s has gates %v and claims %v, %v, want one gate and no claim", name, g, p.Spec.ResourceClaims, relay.Resources.Claims)
		}
		if got, want := relay.Resources.Requests, withRequests.Resources.Requests; !maps.Equal(got, want) {
			t.Errorf("%s requests %v, want %v", name, got, want)
		}
		// The relay gets the two directories that a claim's CDI spec mounts.
		got := map[string]string{}
		for _, m := range relay.VolumeMounts {
			for _, v := range p.Spec.Volumes {
				if v.Name == m.Name && v.HostPath != nil && *v.HostPath.Type == corev1.HostPathDirectory {
					got[v.HostPath.Path] = m.MountPath
					if m.ReadOnly != (m.MountPath == files.MountDir) {
						t.Errorf("%s mounts %s read-only: %v", name, m.MountPath, m.ReadOnly)
					}
				}
			}
		}
		if want := map[string]string{path.Join(files.ClaimsDir, grant): files.MountDir, path.Join(files.JournalDir, grant): files.JournalDir}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s mounts %v, want %v", name, got, want)
		}
	}
}

// A relay whose Pod the API server refused keeps the block it was given.
func TestBaselineRefusedPodKeepsBlock(t *testing.T) {
	c := cluster(ledger(nil))
	c.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		p := a.(k8stesting.CreateAction).GetObject().(*corev1.Pod)
		return p.Name == "relay-1", nil, apierrors.NewForbidden(corev1.Resource("pods"), p.Name, nil)
	})
	r := NewRelays(c, relaysOf(map[string]string{"relay-1": "worker-a", "relay-2": "worker-a"}), images, new(events).warn, quiet)
	block := func(name string) v1alpha1.BlockEntry { return v1alpha1.BlockEntry{Name: name, Authority: "baseline"} }
	r.Records = inventory{record("worker-a", block("a1"), block("a2"))}
	for range 2 {
		if err := r.sync(t.Context(), "voip-ns1"); err == nil {
			t.Error("sync: no error, want relay-1's Create refused")
		}
	}
	p, err := c.CoreV1().Pods("voip-ns1").Get(t.Context(), "relay-2", metav1.GetOptions{})
	if err != nil || p.Annotations[endpoint.BlockAnnotation] != "a2" {
		t.Errorf("relay-2 has block %q, %v, want a2", p.Annotations[endpoint.BlockAnnotation], err)
	}
}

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

package g3

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func TestExpansion(t *testing.T) {
	at := func(s int) time.Time {
		return time.Unix(1797480000, 0).Add(time.Duration(s) * 100 * time.Millisecond).UTC()
	}
	relay := func(s int, name string) Seen[v1alpha1.Relay] {
		return Seen[v1alpha1.Relay]{At: at(s), Type: "ADDED", Object: v1alpha1.Relay{ObjectMeta: metav1.ObjectMeta{Name: name}}}
	}
	pod := func(s int, typ, name string, uid types.UID, ready corev1.ConditionStatus) Seen[corev1.Pod] {
		p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, UID: uid}}
		if ready != "" {
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
				{Type: corev1.PodReady, Status: ready}}
		}
		return Seen[corev1.Pod]{At: at(s), Type: typ, Object: p}
	}
	claim := func(s int, owner types.UID, allocated bool) Seen[resourceapi.ResourceClaim] {
		c := resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{OwnerReferences: []metav1.OwnerReference{{Kind: "Pod", UID: owner}}}}
		if allocated {
			c.Status.Allocation = &resourceapi.AllocationResult{}
		}
		return Seen[resourceapi.ResourceClaim]{At: at(s), Type: "MODIFIED", Object: c}
	}
	modified := relay(4, "relay-3")
	modified.Type = "MODIFIED"
	relays := []Seen[v1alpha1.Relay]{relay(1, "relay-1"), relay(3, "relay-3"), modified}
	for _, tc := range []struct {
		name   string
		relays []Seen[v1alpha1.Relay] // relays when nil
		pods   []Seen[corev1.Pod]
		claims []Seen[resourceapi.ResourceClaim]
		want   Expansion
	}{{
		name: "every step",
		pods: []Seen[corev1.Pod]{pod(2, "MODIFIED", "relay-1", "p1", corev1.ConditionTrue), pod(5, "ADDED", "relay-3", "p3", ""),
			pod(7, "MODIFIED", "relay-3", "p3", corev1.ConditionFalse), pod(8, "MODIFIED", "relay-3", "p3", corev1.ConditionUnknown),
			pod(9, "MODIFIED", "relay-3", "p3", corev1.ConditionTrue), pod(10, "MODIFIED", "relay-3", "p3", corev1.ConditionTrue)},
		claims: []Seen[resourceapi.ResourceClaim]{claim(2, "p1", true), claim(5, "p3", false), claim(6, "p3", true), claim(8, "p3", true)},
		want:   Expansion{Accepted: at(3), Allocated: at(6), Ready: at(9)},
	}, {
		name:   "not allocated",
		pods:   []Seen[corev1.Pod]{pod(5, "ADDED", "relay-3", "p3", "")},
		claims: []Seen[resourceapi.ResourceClaim]{claim(5, "p3", false)},
		want:   Expansion{Accepted: at(3)},
	}, {
		name:   "deleted while Ready",
		pods:   []Seen[corev1.Pod]{pod(5, "ADDED", "relay-3", "p3", ""), pod(9, "DELETED", "relay-3", "p3", corev1.ConditionTrue)},
		claims: []Seen[resourceapi.ResourceClaim]{claim(6, "p3", true)},
		want:   Expansion{Accepted: at(3), Allocated: at(6)},
	}, {
		name:   "a later Pod of the same name",
		pods:   []Seen[corev1.Pod]{pod(5, "ADDED", "relay-3", "p3", ""), pod(9, "ADDED", "relay-3", "p4", corev1.ConditionTrue)},
		claims: []Seen[resourceapi.ResourceClaim]{claim(9, "p4", true)},
		want:   Expansion{Accepted: at(3)},
	}, {
		name: "no Pod",
		want: Expansion{Accepted: at(3)},
	}, {
		name:   "the first Relay seen",
		relays: []Seen[v1alpha1.Relay]{relay(3, "relay-3")},
		want:   Expansion{Accepted: at(3)},
	}, {
		name:   "no Relay",
		relays: []Seen[v1alpha1.Relay]{relay(1, "relay-1")},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			r := relays
			if tc.relays != nil {
				r = tc.relays
			}
			if got := expansion(r, tc.pods, tc.claims, "relay-3"); got != tc.want {
				t.Errorf("expansion = %+v, want %+v", got, tc.want)
			}
		})
	}
}

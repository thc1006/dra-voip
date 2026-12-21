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
	"path/filepath"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Expansion is when a run's watches got each step of adding one relay:
// its Relay, its Pod's claim allocated, and its Pod Ready. A step not
// seen is the zero time.
type Expansion struct {
	Accepted  time.Time `json:"accepted,omitzero"`
	Allocated time.Time `json:"allocated,omitzero"`
	Ready     time.Time `json:"ready,omitzero"`
}

// ReadExpansion returns the Expansion of Relay name from the watch files
// relays-watch.json, pods-watch.json and claims-watch.json in dir.
func ReadExpansion(dir, name string) (Expansion, error) {
	relays, err := seen[v1alpha1.Relay](filepath.Join(dir, "relays-watch.json"))
	if err != nil {
		return Expansion{}, err
	}
	pods, err := seen[corev1.Pod](filepath.Join(dir, "pods-watch.json"))
	if err != nil {
		return Expansion{}, err
	}
	claims, err := seen[resourceapi.ResourceClaim](filepath.Join(dir, "claims-watch.json"))
	if err != nil {
		return Expansion{}, err
	}
	return expansion(relays, pods, claims, name), nil
}

// expansion returns the Expansion of Relay name under DRA, whose first
// Pod has its name and owns its claim.
func expansion(relays []Seen[v1alpha1.Relay], pods []Seen[corev1.Pod], claims []Seen[resourceapi.ResourceClaim], name string) Expansion {
	var e Expansion
	if i := slices.IndexFunc(relays, func(r Seen[v1alpha1.Relay]) bool { return r.Object.Name == name }); i >= 0 {
		e.Accepted = relays[i].At
	}
	i := slices.IndexFunc(pods, func(p Seen[corev1.Pod]) bool { return p.Object.Name == name })
	if i < 0 {
		return e
	}
	uid := pods[i].Object.UID
	for _, p := range pods[i:] {
		if p.Object.UID == uid && p.Type != "DELETED" && slices.ContainsFunc(p.Object.Status.Conditions, func(c corev1.PodCondition) bool {
			return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
		}) {
			e.Ready = p.At
			break
		}
	}
	for _, c := range claims {
		if c.Object.Status.Allocation != nil && slices.ContainsFunc(c.Object.OwnerReferences, func(o metav1.OwnerReference) bool { return o.UID == uid }) {
			e.Allocated = c.At
			break
		}
	}
	return e
}

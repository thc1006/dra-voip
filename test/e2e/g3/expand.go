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
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Expansion is when a run's watches got each step of adding one relay:
// the request, its ports given, its Service serving it (KubeVoIP only)
// and its Pod Ready, and when the UAs first heard each other in a probe
// call: any call begun after the request, and the first through the new
// relay. A step not seen is the zero time.
type Expansion struct {
	Accepted  time.Time `json:"accepted,omitzero"`
	Allocated time.Time `json:"allocated,omitzero"`
	Serving   time.Time `json:"serving,omitzero"`
	Ready     time.Time `json:"ready,omitzero"`
	Probe     time.Time `json:"probe,omitzero"`
	First     time.Time `json:"first,omitzero"`
}

// ReadExpansion returns the Expansion of Relay name from the watch files
// relays-watch.json, pods-watch.json and claims-watch.json in dir. With an
// error for a file that is cut or empty, it has the steps that the rest
// shows.
func ReadExpansion(dir, name string) (Expansion, error) {
	relays, rerr := watched[v1alpha1.Relay](dir, "relays-watch.json")
	pods, perr := watched[corev1.Pod](dir, "pods-watch.json")
	claims, cerr := watched[resourceapi.ResourceClaim](dir, "claims-watch.json")
	return expansion(relays, pods, claims, name), errors.Join(rerr, perr, cerr)
}

// ReadBaselineExpansion is ReadExpansion for B01's baseline build, in which
// the Pod names the block that voip-controller gave it, without a claim.
func ReadBaselineExpansion(dir, name string) (Expansion, error) {
	relays, rerr := watched[v1alpha1.Relay](dir, "relays-watch.json")
	pods, perr := watched[corev1.Pod](dir, "pods-watch.json")
	e := expansion(relays, pods, nil, name)
	if i := slices.IndexFunc(pods, func(p Seen[corev1.Pod]) bool { return p.Object.Name == name }); i >= 0 && pods[i].Object.Annotations["dra.voip/block"] != "" {
		e.Allocated = pods[i].At
	}
	return e, errors.Join(rerr, perr)
}

// watched returns what the watch file in dir saw, which is not nothing.
func watched[T any](dir, file string) ([]Seen[T], error) {
	s, err := seen[T](filepath.Join(dir, file))
	if err == nil && len(s) == 0 {
		err = fmt.Errorf("%s is empty", file)
	}
	return s, err
}

// expansion returns the Expansion of Relay name under DRA, whose first
// Pod has its name and owns its claim.
func expansion(relays []Seen[v1alpha1.Relay], pods []Seen[corev1.Pod], claims []Seen[resourceapi.ResourceClaim], name string) Expansion {
	var e Expansion
	if i := slices.IndexFunc(relays, func(r Seen[v1alpha1.Relay]) bool { return r.Object.Name == name }); i >= 0 {
		e.Accepted = relays[i].At
	}
	uid, ready := firstReady(pods, func(p corev1.Pod) bool { return p.Name == name })
	if uid == "" {
		return e
	}
	e.Ready = ready
	for _, c := range claims {
		if c.Object.Status.Allocation != nil && slices.ContainsFunc(c.Object.OwnerReferences, func(o metav1.OwnerReference) bool { return o.UID == uid }) {
			e.Allocated = c.At
			break
		}
	}
	return e
}

// firstReady returns the UID of the first Pod that match accepts and
// when that Pod was first Ready.
func firstReady(pods []Seen[corev1.Pod], match func(corev1.Pod) bool) (types.UID, time.Time) {
	i := slices.IndexFunc(pods, func(p Seen[corev1.Pod]) bool { return match(p.Object) })
	if i < 0 {
		return "", time.Time{}
	}
	uid := pods[i].Object.UID
	for _, p := range pods[i:] {
		if p.Object.UID == uid && p.Type != "DELETED" && slices.ContainsFunc(p.Object.Status.Conditions, func(c corev1.PodCondition) bool {
			return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
		}) {
			return uid, p.At
		}
	}
	return uid, time.Time{}
}

// mediaRelay is the part of a KubeVoIP MediaRelay that B02 reads.
type mediaRelay struct {
	Metadata metav1.ObjectMeta `json:"metadata"`
	Spec     struct {
		Replicas int `json:"replicas"`
	} `json:"spec"`
}

// ReadKubeVoIPExpansion returns the Expansion of replica i of KubeVoIP's
// MediaRelay name from the watch files mediarelays-watch.json,
// deployments-watch.json, endpointslices-watch.json and pods-watch.json
// in dir.
func ReadKubeVoIPExpansion(dir, name string, i int) (Expansion, error) {
	relays, err := seen[mediaRelay](filepath.Join(dir, "mediarelays-watch.json"))
	if err != nil {
		return Expansion{}, err
	}
	deployments, err := seen[appsv1.Deployment](filepath.Join(dir, "deployments-watch.json"))
	if err != nil {
		return Expansion{}, err
	}
	endpoints, err := seen[discoveryv1.EndpointSlice](filepath.Join(dir, "endpointslices-watch.json"))
	if err != nil {
		return Expansion{}, err
	}
	pods, err := seen[corev1.Pod](filepath.Join(dir, "pods-watch.json"))
	if err != nil {
		return Expansion{}, err
	}
	return kubevoipExpansion(relays, deployments, endpoints, pods, name, i), nil
}

// kubevoipExpansion returns the Expansion of replica i of MediaRelay name:
// accepted when the MediaRelay first asks for it after a version that did
// not, its ports given when its Deployment, whose arguments carry them,
// first appears, serving when its Service's EndpointSlice first has a
// ready endpoint.
func kubevoipExpansion(relays []Seen[mediaRelay], deployments []Seen[appsv1.Deployment], endpoints []Seen[discoveryv1.EndpointSlice], pods []Seen[corev1.Pod], name string, i int) Expansion {
	var e Expansion
	fewer := false
	for _, r := range relays {
		if r.Object.Metadata.Name != name {
			continue
		}
		if r.Object.Spec.Replicas <= i {
			fewer = true
		} else if fewer {
			e.Accepted = r.At
			break
		}
	}
	service := fmt.Sprintf("%s-rtpengine-%d", name, i)
	if j := slices.IndexFunc(deployments, func(d Seen[appsv1.Deployment]) bool { return d.Object.Name == service }); j >= 0 {
		e.Allocated = deployments[j].At
	}
	for _, s := range endpoints {
		if s.Type != "DELETED" && s.Object.Labels[discoveryv1.LabelServiceName] == service && slices.ContainsFunc(s.Object.Endpoints, func(p discoveryv1.Endpoint) bool {
			return p.Conditions.Ready == nil || *p.Conditions.Ready // nil is ready, as the API says
		}) {
			e.Serving = s.At
			break
		}
	}
	instance := fmt.Sprintf("%s-%d", name, i)
	_, e.Ready = firstReady(pods, func(p corev1.Pod) bool { return p.Labels["app.kubernetes.io/instance"] == instance })
	return e
}

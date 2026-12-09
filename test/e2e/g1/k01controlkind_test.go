//go:build e2e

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
	"encoding/json"
	"fmt"
	"path/filepath"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// admissionOff deletes the chart's admission policy bindings, so that
// a control can make Pods and claims that no relay would have.
func (k *caseRun) admissionOff() {
	b, err := k.c.kubectl("delete", "validatingadmissionpolicybindings", "--all")
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("admission-off", "harness-log", "admission-off.txt", b)
}

// consumers creates, in voip-ns1, the claim name and a Pod of each of
// pods that takes it, on node if it is not empty. Their containers never
// start: Prepare refuses a claim not made from a template.
func (k *caseRun) consumers(name, node, image string, pods ...string) {
	claim := resourceapi.ResourceClaim{TypeMeta: metav1.TypeMeta{APIVersion: "resource.k8s.io/v1", Kind: "ResourceClaim"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "voip-ns1"},
		Spec: resourceapi.ResourceClaimSpec{Devices: resourceapi.DeviceClaim{Requests: []resourceapi.DeviceRequest{
			{Name: "endpoint", Exactly: &resourceapi.ExactDeviceRequest{DeviceClassName: "dra.voip"}}}}}}
	items := []any{claim}
	for _, p := range pods {
		pod := corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
			ObjectMeta: metav1.ObjectMeta{Name: p, Namespace: "voip-ns1"},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: image,
				Resources: corev1.ResourceRequirements{Claims: []corev1.ResourceClaim{{Name: "endpoint"}}}}},
				ResourceClaims: []corev1.PodResourceClaim{{Name: "endpoint", ResourceClaimName: &name}}}}
		if node != "" {
			pod.Spec.NodeSelector = map[string]string{corev1.LabelHostname: node}
		}
		items = append(items, pod)
	}
	b, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "List", "items": items})
	if err != nil {
		k.t.Fatal(err)
	}
	f := fmt.Sprintf("consumers-%s.json", name)
	k.save(runjson.ID("consumers-"+name), "api-snapshot", f, b)
	if _, err := k.c.kubectl("apply", "-f", filepath.Join(k.dir, f)); err != nil {
		k.t.Fatal(err)
	}
}

// trap runs K01's control-trap: three Pods share one named claim.
func (k *caseRun) trap(image string) []Observation {
	k.admissionOff()
	if _, err := k.c.kubectl("apply", "-f", k.c.manifests); err != nil {
		k.t.Fatal(err)
	}
	if _, ok := waitFor(120*time.Second, k.published); !ok {
		k.t.Fatal("the workers did not publish their devices in 120 s")
	}
	pods := []string{"trap-1", "trap-2", "trap-3"}
	k.consumers("shared", "", image, pods...)
	s := Setup{Want: map[string]string{}, Input: map[string]string{}}
	// Prepare refuses the claim, so only the scheduler's choice is waited for.
	waitFor(120*time.Second, func() bool {
		var relays []Relay
		for _, p := range pods {
			var r Relay
			if k.get(&r.Pod, "-n", "voip-ns1", "pod", p) != nil || k.get(&r.Claim, "-n", "voip-ns1", "resourceclaim", "shared") != nil ||
				r.Pod.Spec.NodeName == "" || r.Claim.Status.Allocation == nil {
				return false
			}
			relays = append(relays, r)
		}
		s.Relays = relays
		return true
	})
	k.snapshot("2-trap")
	k.state(&s)
	return []Observation{TrapControl(s)}
}

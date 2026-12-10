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
	"path"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// d02Variants are D02's variants.
var d02Variants = []string{"sequential", "forced-allocation"}

// d02 runs D02's sequential variant on the first worker: a relay Pod
// takes the claim ep, both are deleted, and ep is made again for a second
// relay Pod. The relay Pods have the spec of one that voip-controller
// runs on the other worker, and admission is off, since only the
// resource claim controller may make a claim of the class.
func (k *caseRun) d02(string) []Observation {
	node, other := k.c.workers[0], k.c.workers[1]
	if _, err := k.c.kubectl("apply", "-f", k.c.manifests); err != nil {
		k.t.Fatal(err)
	}
	if _, ok := waitFor(120*time.Second, k.published); !ok {
		k.t.Fatal("the workers did not publish their devices in 120 s")
	}
	var eos v1alpha1.EndpointOwnershipList
	if err := k.get(&eos, "endpointownerships"); err != nil {
		k.t.Fatal(err)
	}
	i := slices.IndexFunc(eos.Items, func(eo v1alpha1.EndpointOwnership) bool {
		o := eo.Spec.Owners
		return len(o) > 0 && o[len(o)-1].NodeName == node
	})
	if i < 0 {
		k.t.Fatalf("no record is owned by %s", node)
	}
	if _, err := k.c.kubectl("create", "configmap", "voip-relays", "-n", "voip-ns2"); err != nil {
		k.t.Fatal(err)
	}
	k.add("voip-ns2", "relay-x", other)
	var x Relay
	if _, ok := waitFor(300*time.Second, func() bool { x, _ = k.relay("voip-ns2", "relay-x"); return ready(x.Pod) }); !ok {
		k.t.Fatal("relay-x was not Ready in 300 s")
	}
	k.admissionOff()
	old := k.claimEP(node, x.Pod.Spec, "relay-ep-1")
	spec := path.Join(files.CDIDir, files.CDIFileName(string(old.Claim.UID)))
	if _, err := k.c.kubectl("delete", "-n", "voip-ns1", "pod/relay-ep-1", "resourceclaim/ep", "--wait=false"); err != nil {
		k.t.Fatal(err)
	}
	if _, ok := waitFor(300*time.Second, func() bool {
		_, err := k.c.exec(node, "test", "-e", spec)
		return err != nil && k.get(&resourceapi.ResourceClaim{}, "-n", "voip-ns1", "resourceclaim", "ep") != nil
	}); !ok {
		k.snapshot("2-not-deleted")
		k.t.Fatal("claim ep was not deleted and unprepared in 300 s")
	}
	k.snapshot("2-deleted")
	r := Renamed{Old: string(old.Claim.UID), New: string(k.claimEP(node, x.Pod.Spec, "relay-ep-2").Claim.UID)}
	r.After = k.measure(node, eos.Items[i].Name, "after", []string{r.Old, r.New})
	k.snapshot("3-made-again")
	r.Record = k.logs()[node]
	return []Observation{NoInherit(r)}
}

// claimEP makes, in voip-ns1, the claim ep as the resource claim
// controller makes a Pod's claim, and the relay Pod name on node, with
// spec but ep for its claim, and waits until the Pod is Ready.
func (k *caseRun) claimEP(node string, spec corev1.PodSpec, name string) Relay {
	spec.NodeName, spec.Affinity, spec.NodeSelector = "", nil, map[string]string{corev1.LabelHostname: node}
	spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "endpoint", ResourceClaimName: new("ep")}}
	claim := resourceapi.ResourceClaim{TypeMeta: metav1.TypeMeta{APIVersion: "resource.k8s.io/v1", Kind: "ResourceClaim"},
		ObjectMeta: metav1.ObjectMeta{Name: "ep", Namespace: "voip-ns1", Annotations: map[string]string{resourceapi.PodResourceClaimAnnotation: "endpoint"}},
		Spec:       resourceapi.ResourceClaimSpec{Devices: endpointRequest}}
	k.apply(name, claim, corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "voip-ns1"}, Spec: spec})
	var r Relay
	if _, ok := waitFor(300*time.Second, func() bool {
		return k.get(&r.Pod, "-n", "voip-ns1", "pod", name) == nil && ready(r.Pod) &&
			k.get(&r.Claim, "-n", "voip-ns1", "resourceclaim", "ep") == nil
	}); !ok {
		k.snapshot("not-ready-" + name)
		k.logs()
		k.t.Fatalf("%s was not Ready in 300 s", name)
	}
	return r
}

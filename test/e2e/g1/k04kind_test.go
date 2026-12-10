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
	"path/filepath"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// k04Variants are K04's variants.
var k04Variants = []string{"admission", "watch-negative", "adminaccess-prepare", "two-containers"}

// controllerSA is voip-controller's identity.
const controllerSA = "system:serviceaccount:dra-voip-system:voip-controller"

// k04 runs a variant of K04. Each starts from relay-1, listed in voip-ns1
// with an affinity to the first worker.
func (k *caseRun) k04(variant string) []Observation {
	k.inventory()
	if _, err := k.c.kubectl("create", "configmap", "voip-relays", "-n", "voip-ns1"); err != nil {
		k.t.Fatal(err)
	}
	k.add("voip-ns1", "relay-1", k.c.workers[0])
	var rl Relay
	if _, ok := waitFor(300*time.Second, func() bool { rl, _ = k.relay("voip-ns1", "relay-1"); return ready(rl.Pod) }); !ok {
		k.snapshot("1-not-ready")
		k.logs()
		k.t.Fatal("relay-1 was not Ready in 300 s")
	}
	k.snapshot("1-running")
	switch variant {
	case "admission":
		return k.admission(rl)
	}
	k.t.Fatalf("K04 has no variant %q", variant)
	return nil
}

// admission sends, in dry runs, what admission should deny around relay
// rl, and a copy of rl from voip-controller as the control. voip-ns1 is
// labeled for admin access first: without the label the API server
// refuses a template with admin access before admission sees it.
func (k *caseRun) admission(rl Relay) []Observation {
	const pods, templates = "relay-pods.dra.voip", "resourceclaimtemplates.dra.voip"
	if _, err := k.c.kubectl("label", "namespace", "voip-ns1", "resource.kubernetes.io/admin-access=true"); err != nil {
		k.t.Fatal(err)
	}
	second := copyPod(rl.Pod, "second")
	second.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "endpoint", ResourceClaimName: &rl.Claim.Name}}
	twice := copyPod(rl.Pod, "twice")
	again := *twice.Spec.Containers[0].DeepCopy()
	again.Name = "again"
	twice.Spec.Containers = append(twice.Spec.Containers, again)
	relay := copyPod(rl.Pod, "relay-copy")
	requests := []Request{
		k.send(Request{Name: "resource-claim-name", Policy: pods, Message: "a relay Pod gets its claim from a template, not by resourceClaimName"}, "", second),
		k.send(Request{Name: "second-container", Policy: pods, Message: "exactly one container of a relay Pod, init containers included, uses a claim"}, "", twice),
		k.send(Request{Name: "template-admin-access", Policy: templates, Message: "a request of the class dra.voip has no tolerations and no adminAccess"}, "",
			claimTemplate("voip-ns1", "admin-access", func(r *resourceapi.ExactDeviceRequest) { r.AdminAccess = new(true) })),
		k.send(Request{Name: "template-toleration", Policy: templates, Message: "a request of the class dra.voip has no tolerations and no adminAccess"}, "",
			claimTemplate("voip-ns1", "toleration", func(r *resourceapi.ExactDeviceRequest) {
				r.Tolerations = []resourceapi.DeviceToleration{{Operator: resourceapi.DeviceTolerationOpExists}}
			})),
		k.send(Request{Name: "template-other-namespace", Policy: templates, Message: "a claim template of the class dra.voip is only in a relay namespace"}, "",
			claimTemplate("default", "elsewhere", nil)),
		k.send(Request{Name: "controller-pod", Control: true}, controllerSA, relay),
		k.send(Request{Name: "admin-pod", Policy: pods, Message: "only voip-controller creates Pods in a relay namespace"}, "", relay),
	}
	k.snapshot("2-requests")
	return []Observation{Rejects(requests)}
}

// copyPod returns Pod name with the spec of p as a client sends it,
// without the node and the priority that the API server set.
func copyPod(p corev1.Pod, name string) corev1.Pod {
	q := corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: p.Namespace}, Spec: *p.Spec.DeepCopy()}
	q.Spec.NodeName, q.Spec.Priority, q.Spec.PreemptionPolicy = "", nil, nil
	return q
}

// claimTemplate returns template name in ns, which asks for one device of
// the chart's DeviceClass, as edit changes the request.
func claimTemplate(ns, name string, edit func(*resourceapi.ExactDeviceRequest)) resourceapi.ResourceClaimTemplate {
	t := resourceapi.ResourceClaimTemplate{TypeMeta: metav1.TypeMeta{APIVersion: "resource.k8s.io/v1", Kind: "ResourceClaimTemplate"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       resourceapi.ResourceClaimTemplateSpec{Spec: resourceapi.ResourceClaimSpec{Devices: *endpointRequest.DeepCopy()}}}
	if edit != nil {
		edit(t.Spec.Spec.Devices.Requests[0].Exactly)
	}
	return t
}

// send creates obj in a server dry run, as user unless it is empty, and
// returns r with the reply. Both are saved.
func (k *caseRun) send(r Request, user string, obj any) Request {
	b, err := json.Marshal(obj)
	if err != nil {
		k.t.Fatal(err)
	}
	f := "requests/" + r.Name + ".json"
	k.save(runjson.ID("request-"+r.Name), "api-snapshot", f, b)
	args := []string{"create", "--dry-run=server", "-o", "json", "-f", filepath.Join(k.dir, f)}
	if user != "" {
		args = append(args, "--as", user)
	}
	out, err := k.c.kubectl(args...)
	r.Allowed, r.Reply = err == nil, string(out)
	if err != nil {
		r.Reply = err.Error()
	}
	k.save(runjson.ID("reply-"+r.Name), "admission-responses", "replies/"+r.Name+".txt", []byte(r.Reply))
	return r
}

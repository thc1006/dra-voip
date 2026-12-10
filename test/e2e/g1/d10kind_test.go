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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// d10Variants are D10's variants.
var d10Variants = []string{"publish-denied", "overlap-entry", "kubelet-restart"}

// denyPolicy is the policy publish-denied installs.
const denyPolicy = "e2e-deny-dravoip-slices"

// d10 runs a variant of D10 on the first worker.
func (k *caseRun) d10(variant string) []Observation {
	switch variant {
	case "publish-denied":
		return k.denied()
	}
	k.t.Fatalf("D10 has no variant %s", variant)
	return nil
}

// denied runs publish-denied: a policy denies the writes of dra.voip's
// slices before relay-1 takes the first worker's block; relay-2 then
// waits for that block on the worker, relay-1 goes, and so does the
// policy.
func (k *caseRun) denied() []Observation {
	worker := k.c.workers[0]
	k.inventory()
	block := k.record(worker).Spec.Blocks[0].Name
	before := k.denials()
	rule := admissionv1.NamedRuleWithOperations{RuleWithOperations: admissionv1.RuleWithOperations{
		Operations: []admissionv1.OperationType{admissionv1.Create, admissionv1.Update},
		Rule:       admissionv1.Rule{APIGroups: []string{"resource.k8s.io"}, APIVersions: []string{"*"}, Resources: []string{"resourceslices"}}}}
	k.apply("deny-slices",
		admissionv1.ValidatingAdmissionPolicy{TypeMeta: metav1.TypeMeta{APIVersion: "admissionregistration.k8s.io/v1", Kind: "ValidatingAdmissionPolicy"},
			ObjectMeta: metav1.ObjectMeta{Name: denyPolicy}, Spec: admissionv1.ValidatingAdmissionPolicySpec{
				MatchConstraints: &admissionv1.MatchResources{ResourceRules: []admissionv1.NamedRuleWithOperations{rule}},
				Validations:      []admissionv1.Validation{{Expression: "object.spec.driver != 'dra.voip'", Message: "D10 denies dra.voip's slices"}}}},
		admissionv1.ValidatingAdmissionPolicyBinding{TypeMeta: metav1.TypeMeta{APIVersion: "admissionregistration.k8s.io/v1", Kind: "ValidatingAdmissionPolicyBinding"},
			ObjectMeta: metav1.ObjectMeta{Name: denyPolicy}, Spec: admissionv1.ValidatingAdmissionPolicyBindingSpec{
				PolicyName: denyPolicy, ValidationActions: []admissionv1.ValidationAction{admissionv1.Deny}}})
	k.relayOn(worker)
	since, d := time.Now(), Denied{}
	waitFor(60*time.Second, func() bool {
		if time.Since(since) > 10*time.Second && k.taint(worker, block) == "" {
			d.Stale = append(d.Stale, k.nodeReady(worker))
		}
		return slices.Contains(d.Stale, false) && slices.Contains(k.nodeReasons(worker), "ResourceSliceOutOfSync")
	})
	d.During = k.nodeReasons(worker)
	k.snapshot("2-denied")
	k.add("voip-ns1", "relay-2", worker)
	if _, err := k.c.kubectl("delete", "-n", "voip-ns1", "pod/relay-1", "--wait=false"); err != nil {
		k.t.Fatal(err)
	}
	var waiter Relay
	waitFor(180*time.Second, func() bool { waiter, _ = k.relay("voip-ns1", "relay-2"); return ready(waiter.Pod) })
	d.Denials = k.denials() - before
	k.snapshot("3-relay-2")
	if _, err := k.c.kubectl("delete", "validatingadmissionpolicybinding,validatingadmissionpolicy", denyPolicy); err != nil {
		k.t.Fatal(err)
	}
	waitFor(60*time.Second, func() bool {
		return k.taint(worker, block) != "" && k.nodeReady(worker) && slices.Contains(k.nodeReasons(worker), "ResourceSliceInSync")
	})
	d.After, d.ReadyAfter = k.nodeReasons(worker), k.nodeReady(worker)
	k.snapshot("4-allowed")
	records := k.logs()
	b, err := os.ReadFile(filepath.Join(k.dir, "logs", "dra-voip-node-"+worker+".log"))
	d.Logged = err == nil && strings.Contains(string(b), denyPolicy)
	return []Observation{Visible(d), Readiness(d), SecondLayer(records[worker], block, string(waiter.Claim.UID))}
}

// denials returns the denials of denyPolicy the apiserver counted.
func (k *caseRun) denials() int {
	b, err := k.c.kubectl("get", "--raw", "/metrics")
	if err != nil {
		k.t.Fatal(err)
	}
	return policyDenials(b, denyPolicy)
}

// taint returns the value of the dra.voip/state taint of device in
// node's slices, "" without one or when the device is not published.
func (k *caseRun) taint(node, device string) string {
	var list resourceapi.ResourceSliceList
	if err := k.get(&list, "resourceslices"); err != nil {
		k.t.Fatal(err)
	}
	for _, s := range list.Items {
		for _, d := range s.Spec.Devices {
			if s.Spec.NodeName != nil && *s.Spec.NodeName == node && d.Name == device && len(d.Taints) > 0 {
				return d.Taints[0].Value
			}
		}
	}
	return ""
}

// nodeReady reports whether the dra-voip-node Pod on node is Ready.
func (k *caseRun) nodeReady(node string) bool {
	pods := k.nodePods(node)
	return len(pods) == 1 && ready(pods[0])
}

// nodeReasons returns the reasons of the Events on node's Node object.
func (k *caseRun) nodeReasons(node string) []string {
	var evs corev1.EventList
	if err := k.get(&evs, "events", "-A", "--field-selector", "involvedObject.kind=Node,involvedObject.name="+node); err != nil {
		k.t.Fatal(err)
	}
	var out []string
	for _, e := range evs.Items {
		out = append(out, e.Reason)
	}
	return out
}

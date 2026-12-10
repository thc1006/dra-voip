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
	"errors"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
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
	case "watch-negative":
		return k.watchNegative(rl)
	case "adminaccess-prepare":
		return k.adminAccess(rl)
	case "two-containers":
		return k.twoContainers(rl)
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

// watchNegative deletes the binding of the policy that denies a Pod that
// names a claim, and makes a copy of relay-1 that names relay-1's claim
// under watches of voip-ns1. It waits until the copy is bound, up to 60 s
// more for a BlockQuarantine of relay-1's block, and then until the
// block's slice shows Quarantined, up to publishBound after the
// BlockQuarantine's time.
func (k *caseRun) watchNegative(rl Relay) []Observation {
	node := rl.Pod.Spec.NodeName
	s := Shared{Node: node, Before: rl.Claim}
	b, err := k.c.kubectl("delete", "validatingadmissionpolicybinding", "relay-pods.dra.voip")
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("binding-deleted", "harness-log", "binding-deleted.txt", b)
	_, err = k.c.kubectl("get", "validatingadmissionpolicybinding", "relay-pods.dra.voip")
	s.Unbound = err != nil && strings.Contains(err.Error(), "NotFound")
	ep, err := k.c.exec(node, "cat", path.Join(files.ClaimsDir, string(rl.Claim.UID), files.EndpointName))
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("relay-1-endpoint", "container-state", "containers/relay-1-endpoint.json", ep)
	e, err := files.DecodeEndpointJSON(ep)
	if err != nil {
		k.t.Fatal(err)
	}
	s.Gate = e.GateIngress
	s.Mark = k.lastEvent(node, "before-second")
	pw, cw := k.watchRelays("voip-ns1")
	second := copyPod(rl.Pod, "second")
	second.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "endpoint", ResourceClaimName: &rl.Claim.Name}}
	k.admit("second", "", second)
	waitFor(120*time.Second, func() bool {
		return k.get(&s.Second, "-n", "voip-ns1", "pod", "second") == nil && s.Second.Spec.NodeName != ""
	})
	_, block, _ := strings.Cut(device(rl.Claim), "/")
	var made v1alpha1.BlockQuarantineList
	waitFor(60*time.Second, func() bool {
		return k.get(&made, "blockquarantines") == nil && slices.ContainsFunc(made.Items, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Block == block })
	})
	at := quarantinedAt(made.Items, node, block)
	_, tainted := waitFor(time.Until(at.Add(publishBound)), func() bool {
		var sl resourceapi.ResourceSliceList
		if k.get(&sl, "resourceslices") != nil {
			return false
		}
		state, _ := stateTaint(sl.Items, node, block)
		return state == "Quarantined"
	})
	k.t.Logf("Quarantined taint seen %v, %s after the BlockQuarantine's time %s", tainted, time.Since(at).Round(time.Millisecond), at)
	s.End = time.Now()
	w := k.waited(pw, cw, "relay-1")
	s.Claims, s.Whole = w.Claims, w.Whole
	var published resourceapi.ResourceSliceList
	var bqs v1alpha1.BlockQuarantineList
	var evs corev1.EventList
	if err := errors.Join(k.get(&s.Second, "-n", "voip-ns1", "pod", "second"), k.get(&published, "resourceslices"), k.get(&bqs, "blockquarantines"), k.get(&evs, "-A", "events")); err != nil {
		k.t.Fatal(err)
	}
	s.Slices, s.Quarantines, s.Events = published.Items, bqs.Items, evs.Items
	journal, err := k.c.exec(node, "journalctl", "-u", "kubelet", "--no-pager", "-o", "short-iso-precise")
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("kubelet-journal", "component-log", "logs/kubelet-"+node+"-iso.log", journal)
	s.Journal = string(journal)
	k.snapshot("2-shared")
	s.Record = k.logs()[node]
	return []Observation{NoSecondPrepare(s), Quarantine(s)}
}

// adminAccess deletes the binding of the policy on claim templates,
// labels voip-ns1 for admin access and, as voip-controller, makes a copy
// of relay-1 on the other worker whose claim comes from a template that
// asks for admin access. It waits up to 120 s for kubelet to report that
// Prepare failed.
func (k *caseRun) adminAccess(rl Relay) []Observation {
	other := k.c.workers[1]
	var a Admin
	b, err := k.c.kubectl("delete", "validatingadmissionpolicybinding", "resourceclaimtemplates.dra.voip")
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("binding-deleted", "harness-log", "binding-deleted.txt", b)
	_, err = k.c.kubectl("get", "validatingadmissionpolicybinding", "resourceclaimtemplates.dra.voip")
	a.Unbound = err != nil && strings.Contains(err.Error(), "NotFound")
	if _, err := k.c.kubectl("label", "namespace", "voip-ns1", "resource.kubernetes.io/admin-access=true"); err != nil {
		k.t.Fatal(err)
	}
	var ns corev1.Namespace
	var rb rbacv1.RoleBinding
	if err := errors.Join(k.get(&ns, "namespace", "voip-ns1"), k.get(&rb, "-n", "voip-ns1", "rolebinding", "dra-voip-node-claims")); err != nil {
		k.t.Fatal(err)
	}
	a.Labeled = ns.Labels["resource.kubernetes.io/admin-access"] == "true"
	a.Bound = slices.ContainsFunc(rb.Subjects, func(s rbacv1.Subject) bool {
		return s.Kind == "ServiceAccount" && s.Namespace == "dra-voip-system" && s.Name == "dra-voip-node"
	})
	a.Mark = k.lastEvent(other, "before-admin")
	k.admit("admin-template", "", claimTemplate("voip-ns1", "admin", func(r *resourceapi.ExactDeviceRequest) { r.AdminAccess = new(true) }))
	p := copyPod(rl.Pod, "admin")
	p.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "endpoint", ResourceClaimTemplateName: new("admin")}}
	p.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions[0].Values = []string{other}
	k.admit("admin", controllerSA, p)
	waitFor(120*time.Second, func() bool {
		var evs corev1.EventList
		return k.get(&evs, "-n", "voip-ns1", "events", "--field-selector", "involvedObject.name=admin,reason=FailedPrepareDynamicResources") == nil && len(evs.Items) > 0
	})
	r, _ := k.relay("voip-ns1", "admin")
	a.Claim = r.Claim
	k.snapshot("2-admin")
	a.Record = k.logs()[other]
	return []Observation{AdminPrepare(a)}
}

// twoContainers deletes the binding of relay-pods.dra.voip and, as
// voip-controller, makes a copy of relay-1 on the other worker with a
// second relay container on the same template claim. It waits up to
// 180 s until both containers have started, one has ended and one is
// Ready.
func (k *caseRun) twoContainers(rl Relay) []Observation {
	other := k.c.workers[1]
	var w Twice
	b, err := k.c.kubectl("delete", "validatingadmissionpolicybinding", "relay-pods.dra.voip")
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("binding-deleted", "harness-log", "binding-deleted.txt", b)
	_, err = k.c.kubectl("get", "validatingadmissionpolicybinding", "relay-pods.dra.voip")
	w.Unbound = err != nil && strings.Contains(err.Error(), "NotFound")
	w.Mark = k.lastEvent(other, "before-twice")
	p := copyPod(rl.Pod, "twice")
	again := *p.Spec.Containers[0].DeepCopy()
	again.Name = "again"
	p.Spec.Containers = append(p.Spec.Containers, again)
	p.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions[0].Values = []string{other}
	k.admit("twice", controllerSA, p)
	waitFor(180*time.Second, func() bool {
		var q corev1.Pod
		if k.get(&q, "-n", "voip-ns1", "pod", "twice") != nil {
			return false
		}
		started, ended, ready := 0, false, false
		for _, s := range q.Status.ContainerStatuses {
			if s.ContainerID != "" {
				started++
			}
			ended = ended || s.State.Terminated != nil
			ready = ready || s.Ready
		}
		return started == 2 && ended && ready
	})
	r, ok := k.relay("voip-ns1", "twice")
	if !ok {
		k.t.Fatal("twice or its claim is missing")
	}
	w.Pod, w.Claim = r.Pod, r.Claim
	ep, err := k.c.exec(other, "cat", path.Join(files.ClaimsDir, string(w.Claim.UID), files.EndpointName))
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("twice-endpoint", "container-state", "containers/twice-endpoint.json", ep)
	e, err := files.DecodeEndpointJSON(ep)
	if err != nil {
		k.t.Fatal(err)
	}
	w.Gate = e.GateIngress
	var epochs v1alpha1.RelayEpochList
	var bqs v1alpha1.BlockQuarantineList
	if err := errors.Join(k.get(&epochs, "relayepochs"), k.get(&bqs, "blockquarantines")); err != nil {
		k.t.Fatal(err)
	}
	w.Epochs, w.Quarantines = epochs.Items, bqs.Items
	k.snapshot("2-twice")
	w.Record = k.logs()[other]
	return []Observation{TwoContainers(w)}
}

// admit saves obj as name.json and creates it as user unless it is
// empty, trying again for up to 30 s while admission denies it: the
// deletion of a binding takes a moment to reach admission.
func (k *caseRun) admit(name, user string, obj any) {
	b, err := json.Marshal(obj)
	if err != nil {
		k.t.Fatal(err)
	}
	k.save(runjson.ID(name), "api-snapshot", name+".json", b)
	args := []string{"create", "-f", filepath.Join(k.dir, name+".json")}
	if user != "" {
		args = append(args, "--as", user)
	}
	if _, ok := waitFor(30*time.Second, func() bool { _, err = k.c.kubectl(args...); return err == nil }); !ok {
		k.t.Fatal(err)
	}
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

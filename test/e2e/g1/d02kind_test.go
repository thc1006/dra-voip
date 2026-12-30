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
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/kind"
)

// d02Variants are D02's variants.
var d02Variants = []string{"sequential", "forced-allocation"}

// d02 runs a variant of D02 on the first worker. In sequential a relay
// Pod takes the claim ep, both are deleted, and ep is made again for a
// second relay Pod. The relay Pods have the spec of one that
// voip-controller runs on the other worker, and admission is off, since
// only the resource claim controller may make a claim of the class.
func (k *caseRun) d02(variant string) []Observation {
	node, other := k.c.Workers[0], k.c.Workers[1]
	if _, err := k.c.Kubectl("apply", "-f", k.c.Manifests); err != nil {
		k.t.Fatal(err)
	}
	if _, ok := kind.WaitFor(120*time.Second, k.published); !ok {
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
	if variant == "forced-allocation" {
		return []Observation{k.forced(node, eos.Items[i].Name)}
	}
	k.add("voip-ns2", "relay-x", other)
	var x Relay
	if _, ok := kind.WaitFor(300*time.Second, func() bool { x, _ = k.relay("voip-ns2", "relay-x"); return ready(x.Pod) }); !ok {
		k.t.Fatal("relay-x was not Ready in 300 s")
	}
	k.admissionOff()
	old, ok := k.claimEP(node, x.Pod.Spec, "relay-ep-1")
	if !ok {
		k.logs()
		k.t.Fatal("relay-ep-1 was not Ready in 300 s")
	}
	spec := path.Join(files.CDIDir, files.CDIFileName(string(old.Claim.UID)))
	if _, err := k.c.Kubectl("delete", "-n", "voip-ns1", "pod/relay-ep-1", "resourceclaim/ep", "--wait=false"); err != nil {
		k.t.Fatal(err)
	}
	var noSpec, noClaim bool
	var unseen error
	var last time.Time
	if _, ok := kind.WaitFor(300*time.Second, func() bool {
		last = time.Now()
		var err1, err2 error
		noSpec, err1 = k.absent(node, spec)
		noClaim, err2 = gone(k.get(&resourceapi.ResourceClaim{}, "-n", "voip-ns1", "resourceclaim", "ep"), "ep")
		unseen = errors.Join(err1, err2)
		return noSpec && noClaim
	}); !ok {
		k.snapshot("2-not-deleted")
		k.waitRecord(node, last)
		r := Renamed{Old: string(old.Claim.UID), Record: k.logs()[node], Last: last}
		// Again after the record, whose last Unprepare may have removed it.
		noSpec, err := k.absent(node, spec)
		r.Unseen = errors.Join(unseen, err)
		switch {
		case !noSpec:
			r.Left = spec
		case !noClaim:
			r.Left = "claim ep"
		default:
			r.Left = "the spec, gone since,"
		}
		return []Observation{NoInherit(r)}
	}
	k.snapshot("2-deleted")
	// The node's record is judged also when relay-ep-2 is never Ready.
	made, _ := k.claimEP(node, x.Pod.Spec, "relay-ep-2")
	r := Renamed{Old: string(old.Claim.UID), New: string(made.Claim.UID), Last: last}
	// Read first: the files of a Prepare in the record are then in After.
	r.Record = k.logs()[node]
	r.After = k.measure(node, eos.Items[i].Name, "after", []string{r.Old, r.New})
	k.snapshot("3-made-again")
	return []Observation{NoInherit(r)}
}

// claimEP makes, in voip-ns1, the claim ep as the resource claim
// controller makes a Pod's claim, and the relay Pod name on node, with
// spec but ep for its claim, and waits up to 300 s until the Pod is Ready;
// ok is false when it is not.
func (k *caseRun) claimEP(node string, spec corev1.PodSpec, name string) (r Relay, ok bool) {
	spec.NodeName, spec.Affinity, spec.NodeSelector = "", nil, map[string]string{corev1.LabelHostname: node}
	spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "endpoint", ResourceClaimName: new("ep")}}
	claim := resourceapi.ResourceClaim{TypeMeta: metav1.TypeMeta{APIVersion: "resource.k8s.io/v1", Kind: "ResourceClaim"},
		ObjectMeta: metav1.ObjectMeta{Name: "ep", Namespace: "voip-ns1", Annotations: map[string]string{resourceapi.PodResourceClaimAnnotation: "endpoint"}},
		Spec:       resourceapi.ResourceClaimSpec{Devices: endpointRequest}}
	k.apply(name, claim, corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "voip-ns1"}, Spec: spec})
	if _, ok = kind.WaitFor(300*time.Second, func() bool {
		return k.get(&r.Claim, "-n", "voip-ns1", "resourceclaim", "ep") == nil &&
			k.get(&r.Pod, "-n", "voip-ns1", "pod", name) == nil && ready(r.Pod)
	}); !ok {
		k.snapshot("not-ready-" + name)
	}
	return r, ok
}

// forced runs D02's forced-allocation variant on node, whose record is
// record: relay-1 runs there, and relay-new, with relay-1's spec and
// nodeName node, is made as voip-controller; the allocation writer gives
// its claim relay-1's device. Once kubelet reports a Prepare of it
// refused with BlockHeld, or after 90 s, relay-1's Pod is deleted with
// force. node is sampled every 10 s until relay-new is Ready, for at
// most 600 s.
func (k *caseRun) forced(node, record string) Observation {
	k.add("voip-ns1", "relay-1", node)
	var old, r Relay
	if _, ok := kind.WaitFor(300*time.Second, func() bool { old, _ = k.relay("voip-ns1", "relay-1"); return ready(old.Pod) }); !ok {
		k.t.Fatal("relay-1 was not Ready in 300 s")
	}
	writer := k.allocationWriter()
	k.snapshot("1-running")
	spec := old.Pod.Spec
	spec.NodeName = node
	b, err := json.Marshal(corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Name: "relay-new", Namespace: "voip-ns1"}, Spec: spec})
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("relay-new", "api-snapshot", "relay-new.json", b)
	if _, err := k.c.Kubectl("--as", "system:serviceaccount:dra-voip-system:voip-controller", "create", "-f", filepath.Join(k.dir, "relay-new.json")); err != nil {
		k.t.Fatal(err)
	}
	if _, ok := kind.WaitFor(60*time.Second, func() bool { _, ok := k.relay("voip-ns1", "relay-new"); return ok }); !ok {
		k.t.Fatal("relay-new got no claim in 60 s")
	}
	r, _ = k.relay("voip-ns1", "relay-new")
	patch, err := json.Marshal(map[string]any{"status": map[string]any{"allocation": old.Claim.Status.Allocation,
		"reservedFor": []resourceapi.ResourceClaimConsumerReference{{Resource: "pods", Name: r.Pod.Name, UID: r.Pod.UID}}}})
	if err != nil {
		k.t.Fatal(err)
	}
	if _, err := k.c.Kubectl("--as", writer, "patch", "-n", "voip-ns1", "resourceclaim", r.Claim.Name, "--subresource", "status", "--type", "merge", "-p", string(patch)); err != nil {
		k.t.Fatal(err)
	}
	f := Forced{Old: string(old.Claim.UID), New: string(r.Claim.UID), Block: old.Claim.Status.Allocation.Devices.Results[0].Device}
	if r, _ = k.relay("voip-ns1", "relay-new"); r.Claim.Status.Allocation != nil {
		f.Written = r.Claim.Status.Allocation.Devices.Results[0].Device
	}
	refused := func() []string {
		var events corev1.EventList
		if err := k.get(&events, "-n", "voip-ns1", "events", "--field-selector", "involvedObject.name=relay-new,reason=FailedPrepareDynamicResources"); err != nil {
			k.t.Fatal(err)
		}
		var out []string
		for _, e := range events.Items {
			out = append(out, e.Message)
		}
		return out
	}
	deleted := false
	for start := time.Now(); time.Since(start) < 600*time.Second && !ready(r.Pod); r, _ = k.relay("voip-ns1", "relay-new") {
		h := k.measure(node, record, fmt.Sprintf("wait-%03d", len(f.Samples)+1), []string{f.Old, f.New})
		f.Samples = append(f.Samples, Sample{At: time.Now().UnixNano(), Held: h})
		if !deleted && (slices.ContainsFunc(refused(), func(m string) bool { return strings.Contains(m, refusals[0]) }) || time.Since(start) > 90*time.Second) {
			if _, err := k.c.Kubectl("delete", "-n", "voip-ns1", "pod", "relay-1", "--grace-period=0", "--force"); err != nil {
				k.t.Fatal(err)
			}
			deleted = true
		}
		time.Sleep(10 * time.Second) //nolint:forbidigo // poll interval
	}
	f.Kubelet = refused()
	k.snapshot("2-forced")
	if n := len(f.Samples); n > 0 && !ready(r.Pod) {
		k.waitRecord(node, time.Unix(0, f.Samples[n-1].At))
	}
	f.Record = k.logs()[node]
	return RejectUntilAvailable(f)
}

// allocationWriter makes the test identity that writes a claim's
// allocation: a ServiceAccount bound to a ClusterRole that updates and
// patches the status and binding of resource claims, and gets the
// status, which kubectl patch reads first. It returns the user to
// impersonate; the cluster goes with the variant.
func (k *caseRun) allocationWriter() string {
	const name = "e2e-allocation-writer"
	k.apply(name,
		map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": map[string]any{"name": name, "namespace": "default"}},
		map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole", "metadata": map[string]any{"name": name},
			"rules": []map[string]any{
				{"apiGroups": []string{"resource.k8s.io"}, "resources": []string{"resourceclaims/status"}, "verbs": []string{"get", "update", "patch"}},
				{"apiGroups": []string{"resource.k8s.io"}, "resources": []string{"resourceclaims/binding"}, "verbs": []string{"update", "patch"}}}},
		map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding", "metadata": map[string]any{"name": name},
			"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": name},
			"subjects": []map[string]any{{"kind": "ServiceAccount", "name": name, "namespace": "default"}}})
	user := "system:serviceaccount:default:" + name
	k.untilAllowed(user, "patch", "resourceclaims.resource.k8s.io", "--subresource", "status")
	return user
}

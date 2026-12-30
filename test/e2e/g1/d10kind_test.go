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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/endpoint"
	"github.com/thc1006/dra-voip/test/e2e/kind"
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
	case "overlap-entry":
		return k.overlap()
	case "kubelet-restart":
		return []Observation{Republish(k.restart())}
	}
	k.t.Fatalf("D10 has no variant %s", variant)
	return nil
}

// denied runs publish-denied: once relay-1's block on the first worker
// is published Starting or Serving, a policy denies the writes of
// dra.voip's slices and relay-1 goes, so the block changes state while
// its slice keeps the old taint. relay-2 then asks for a block on the
// worker, the policy goes, and relay-2 waits for its block.
func (k *caseRun) denied() []Observation {
	worker := k.c.Workers[0]
	k.inventory()
	rl := k.relayOn(worker)
	block := rl.Claim.Status.Allocation.Devices.Results[0].Device
	// Decision 11 gives a new taint 10 s to reach the slice.
	var held string
	used := func() bool {
		held = k.taint(worker, block)
		return held == "Starting" || held == "Serving"
	}
	if _, ok := kind.WaitFor(15*time.Second, used); !ok {
		k.t.Fatalf("relay-1's block %s was published %q, not Starting or Serving, 15 s after relay-1 was Ready", block, held)
	}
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
	k.untilDenied(worker)
	// The slice may have changed until the policy denied its writes.
	if !used() {
		k.t.Fatalf("relay-1's block %s was published %q, not Starting or Serving, once the policy denied writes", block, held)
	}
	before := k.denials()
	if _, err := k.c.Kubectl("delete", "-n", "voip-ns1", "pod/relay-1", "--wait=false"); err != nil {
		k.t.Fatal(err)
	}
	since, d := time.Now(), Denied{}
	kind.WaitFor(90*time.Second, func() bool {
		if time.Since(since) > 10*time.Second && k.taint(worker, block) == held {
			d.Stale = append(d.Stale, k.nodeReady(worker))
		}
		return slices.Contains(d.Stale, false) && slices.Contains(k.nodeReasons(worker), "ResourceSliceOutOfSync")
	})
	d.During = k.nodeReasons(worker)
	k.snapshot("2-denied")
	k.add("voip-ns1", "relay-2", worker)
	d.Denials = k.denials() - before
	if _, err := k.c.Kubectl("delete", "validatingadmissionpolicybinding,validatingadmissionpolicy", denyPolicy); err != nil {
		k.t.Fatal(err)
	}
	kind.WaitFor(60*time.Second, func() bool {
		return k.nodeReady(worker) && slices.Contains(k.nodeReasons(worker), "ResourceSliceInSync")
	})
	d.After, d.ReadyAfter = k.nodeReasons(worker), k.nodeReady(worker)
	k.snapshot("3-allowed")
	var waiter Relay
	kind.WaitFor(180*time.Second, func() bool { waiter, _ = k.relay("voip-ns1", "relay-2"); return ready(waiter.Pod) })
	k.snapshot("4-relay-2")
	records := k.logs()
	b, err := os.ReadFile(filepath.Join(k.dir, "logs", "dra-voip-node-"+worker+".log"))
	d.Logged = err == nil && strings.Contains(string(b), denyPolicy)
	return []Observation{Visible(d), Readiness(d), SecondLayer(records[worker], block, string(waiter.Claim.UID))}
}

// untilDenied waits up to 30 s until denyPolicy denies a server-side dry
// run of an update of node's slice: a policy applies a moment after it is
// created. It counts the policy's denials instead of reading the message:
// the chart's own policy denies the update too, and the apiserver reports
// only one of the two denials, in no fixed order.
func (k *caseRun) untilDenied(node string) {
	var list resourceapi.ResourceSliceList
	if err := k.get(&list, "resourceslices", "--field-selector", "spec.nodeName="+node+",spec.driver="+endpoint.DriverName); err != nil || len(list.Items) == 0 {
		k.t.Fatalf("slices of %s: %d, %v", node, len(list.Items), err)
	}
	before := k.denials()
	var err error
	if _, ok := kind.WaitFor(30*time.Second, func() bool {
		_, err = k.c.Kubectl("label", "resourceslice", list.Items[0].Name, "dra.voip/d10-probe=1", "--dry-run=server")
		return err != nil && k.denials() > before
	}); !ok {
		k.t.Fatalf("a dry-run update of slice %s: %v, want a denial counted for %s within 30 s", list.Items[0].Name, err, denyPolicy)
	}
}

// overlap runs overlap-entry: with relay-1 on the first worker, an
// administrator adds to the worker's record an entry whose media ports
// overlap the half of its block, with ports and a set ID of its own.
func (k *caseRun) overlap() []Observation {
	worker := k.c.Workers[0]
	k.inventory()
	k.relayOn(worker)
	eo := k.record(worker)
	a := eo.Spec.Blocks[0]
	b := a
	b.MediaFirst, b.MediaLast = a.MediaFirst+(a.MediaLast+1-a.MediaFirst)/2, a.MediaLast+(a.MediaLast+1-a.MediaFirst)/2
	b.GateIngress.Port, b.RelayBackend.Port, b.KamailioSetID = a.GateIngress.Port+1, a.RelayBackend.Port+1, a.KamailioSetID+100
	blk, _ := endpoint.ParseBlockEntry(eo.Spec, b)
	b.Name = endpoint.DeviceName(blk)
	if _, err := endpoint.ParseBlockEntry(eo.Spec, b); err != nil {
		k.t.Fatal(err)
	}
	o := Overlap{A: a.Name, B: b.Name}
	// Decision 11 gives a new taint 10 s to reach the slice; waiting for it
	// keeps the watch from starting on a version from before relay-1.
	if _, ok := kind.WaitFor(15*time.Second, func() bool { return k.taint(worker, a.Name) != "" }); !ok {
		o.Setup = a.Name + " had no taint in the worker's slices 15 s after relay-1 was Ready"
	}
	file := filepath.Join(k.dir, "watches", "slices.json")
	sw, err := k.c.Watch(file, "resourceslices", "--field-selector", "spec.nodeName="+worker)
	if err != nil {
		k.t.Fatal(err)
	}
	k.snapshot("2-before")
	patch, err := json.Marshal([]map[string]any{{"op": "add", "path": "/spec/blocks/-", "value": b}})
	if err != nil {
		k.t.Fatal(err)
	}
	out, err := k.c.Kubectl("patch", "endpointownership", eo.Name, "--type", "json", "-p", string(patch))
	k.save("patch", "harness-log", "patch.txt", append(out, []byte(fmt.Sprint(err))...))
	o.Accepted = err == nil
	notPublished := func() bool {
		o.Messages = nil
		var evs corev1.EventList
		if err := k.get(&evs, "events", "-A", "--field-selector", "reason=BlockNotPublished,involvedObject.name="+worker); err != nil {
			k.t.Fatal(err)
		}
		for _, e := range evs.Items {
			o.Messages = append(o.Messages, e.Message)
		}
		return slices.ContainsFunc(o.Messages, func(m string) bool { return strings.Contains(m, b.Name) })
	}
	if o.Accepted {
		kind.WaitFor(60*time.Second, notPublished)
	}
	o.Whole = sw.Stop()
	if o.Slices, err = kind.Objects[resourceapi.ResourceSlice](file); err != nil {
		k.t.Fatal(err)
	}
	k.snapshot("3-after")
	k.saveLogs("")
	return NotPublished(o)
}

// restart runs kubelet-restart: with relay-1 on the first worker, it
// restarts kubelet there and polls the worker's slices every 500 ms
// for up to 90 s, until they are back after their deletion.
func (k *caseRun) restart() Restart {
	worker := k.c.Workers[0]
	k.inventory()
	rl := k.relayOn(worker)
	// Decision 11 gives a new taint 10 s to reach the slice, and a round
	// between relay-1's Prepare and AuthorizeStart publishes Prepared;
	// read then, Before would differ from the slices published again.
	block := rl.Claim.Status.Allocation.Devices.Results[0].Device
	kind.WaitFor(15*time.Second, func() bool { return k.taint(worker, block) == "Starting" })
	pid := func() string {
		out, err := k.c.Exec(worker, "systemctl", "show", "-p", "MainPID", "--value", "kubelet")
		if err != nil {
			k.t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	poll := func(since time.Duration) Poll {
		p := Poll{Since: since, Devices: map[string]string{}, Ready: k.nodeReady(worker)}
		var list resourceapi.ResourceSliceList
		if err := k.get(&list, "resourceslices", "--field-selector", "spec.nodeName="+worker); err != nil {
			k.t.Fatal(err)
		}
		for _, s := range list.Items {
			p.UIDs = append(p.UIDs, string(s.UID))
			for _, d := range s.Spec.Devices {
				p.Devices[d.Name] = DeviceState(d)
			}
		}
		return p
	}
	r := Restart{Block: block, PIDs: [2]string{pid()}, Before: poll(0)}
	k.snapshot("2-before")
	start := time.Now()
	if _, err := k.c.Exec(worker, "systemctl", "restart", "kubelet"); err != nil {
		k.t.Fatal(err)
	}
	for gone := false; time.Since(start) < 90*time.Second; time.Sleep(500 * time.Millisecond) { //nolint:forbidigo // poll interval
		p := poll(time.Since(start))
		r.Polls = append(r.Polls, p)
		if gone && len(p.UIDs) > 0 {
			break
		}
		gone = gone || !slices.ContainsFunc(p.UIDs, func(u string) bool { return slices.Contains(r.Before.UIDs, u) })
	}
	r.PIDs[1], r.Reasons = pid(), k.nodeReasons(worker)
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("polls", "timeline", "polls.json", b)
	k.snapshot("3-after")
	k.saveLogs("")
	return r
}

// denials returns the denials of denyPolicy the apiserver counted.
func (k *caseRun) denials() int {
	b, err := k.c.Kubectl("get", "--raw", "/metrics")
	if err != nil {
		k.t.Fatal(err)
	}
	return policyDenials(b, denyPolicy)
}

// taint returns the value of the NoSchedule dra.voip/state taint of
// device in node's slices, "" without one or when the device is not
// published.
func (k *caseRun) taint(node, device string) string {
	var list resourceapi.ResourceSliceList
	if err := k.get(&list, "resourceslices"); err != nil {
		k.t.Fatal(err)
	}
	state, _ := stateTaint(list.Items, node, device)
	return state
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

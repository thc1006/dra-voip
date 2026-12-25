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
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// k02Message is what the scheduler says of relay-b, which may run only
// on a worker whose block is held.
const k02Message = "0/3 nodes are available: 1 cannot allocate all claims, 2 node(s) didn't satisfy plugin(s) [NodeAffinity]. preemption: 0/3 nodes are available: 3 Preemption is not helpful for scheduling."

// made returns relay name as voip-controller makes it from nodes, 2 s
// after the write.
func made(name, nodes string) Made {
	p := pending("")
	p.Name = name
	p.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "endpoint", ResourceClaimTemplateName: new("relay-endpoint")}}
	p.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
			MatchFields: []corev1.NodeSelectorRequirement{{Key: metav1.ObjectNameField, Operator: corev1.NodeSelectorOpIn, Values: []string{nodes}}},
		}}}}}
	in := map[string]string{name: nodes}
	return Made{Name: name, Want: in, Got: in, RV: "1000", Pod: &p, After: 2 * time.Second}
}

func TestWrongNode(t *testing.T) {
	scheduled := pending("")
	scheduled.Spec.NodeName = "worker"
	onA := resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{UID: "claim-b"}}
	onA.Status.Allocation = &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
		Results: []resourceapi.DeviceRequestAllocationResult{{Driver: "dra.voip", Pool: "worker", Device: "a0"}}}}
	for _, tc := range []struct {
		name   string
		change func(*Made, *Waiter, *[]corev1.Event, map[string]int)
		want   runjson.JudgmentResult
	}{
		{"waits for b", func(*Made, *Waiter, *[]corev1.Event, map[string]int) {}, "holds"},
		{"waits for b by a hostname label", func(_ *Made, _ *Waiter, e *[]corev1.Event, _ map[string]int) {
			(*e)[0].Message = "0/3 nodes are available: 1 cannot allocate all claims, 1 node(s) didn't match Pod's node affinity/selector, 1 node(s) had untolerated taint(s)."
		}, "holds"},
		{"left out by another plugin too", func(_ *Made, _ *Waiter, e *[]corev1.Event, _ map[string]int) {
			(*e)[0].Message = "0/3 nodes are available: 1 cannot allocate all claims, 2 node(s) didn't satisfy plugin(s) [NodeAffinity NodeName]."
		}, "fail"},
		{"one node off the affinity unaccounted", func(_ *Made, _ *Waiter, e *[]corev1.Event, _ map[string]int) {
			(*e)[0].Message = "0/3 nodes are available: 1 cannot allocate all claims, 1 node(s) didn't satisfy plugin(s) [NodeAffinity], 1 Insufficient cpu."
		}, "fail"},
		{"input read back otherwise", func(m *Made, _ *Waiter, _ *[]corev1.Event, _ map[string]int) {
			m.Got = map[string]string{"relay-b": "worker"}
		}, "void"},
		{"no Pod", func(m *Made, _ *Waiter, _ *[]corev1.Event, _ map[string]int) { m.Pod = nil }, "fail"},
		{"Pod after 61 s", func(m *Made, _ *Waiter, _ *[]corev1.Event, _ map[string]int) { m.After = 61 * time.Second }, "fail"},
		{"affinity to a", func(m *Made, _ *Waiter, _ *[]corev1.Event, _ map[string]int) { m.Want["relay-b"] = "worker" }, "fail"},
		{"b free at the start", func(_ *Made, _ *Waiter, _ *[]corev1.Event, h map[string]int) { h["worker2"] = 0 }, "void"},
		{"a held at the start", func(_ *Made, _ *Waiter, _ *[]corev1.Event, h map[string]int) { h["worker"] = 1 }, "void"},
		{"b free at the start and relay-b runs there", func(_ *Made, w *Waiter, _ *[]corev1.Event, h map[string]int) {
			h["worker2"] = 0
			w.Pods = append(w.Pods, scheduled)
		}, "void"},
		{"watch broke", func(_ *Made, w *Waiter, _ *[]corev1.Event, _ map[string]int) { w.PodsWhole = false }, "void"},
		{"watch broke, scheduled after", func(_ *Made, w *Waiter, _ *[]corev1.Event, _ map[string]int) {
			w.PodsWhole, w.After = false, running("relay-b", "pool-b", "b0")
		}, "fail"},
		{"claim watch broke", func(_ *Made, w *Waiter, _ *[]corev1.Event, _ map[string]int) { w.ClaimsWhole = false }, "void"},
		{"no scheduling event", func(_ *Made, _ *Waiter, e *[]corev1.Event, _ map[string]int) { *e = nil }, "void"},
		{"scheduled on a", func(_ *Made, w *Waiter, _ *[]corev1.Event, _ map[string]int) {
			w.Pods = append(w.Pods, scheduled)
		}, "fail"},
		{"claim given a's device", func(_ *Made, w *Waiter, _ *[]corev1.Event, _ map[string]int) {
			w.Claims = append(w.Claims, onA)
		}, "fail"},
		{"a cannot allocate either", func(_ *Made, _ *Waiter, e *[]corev1.Event, _ map[string]int) {
			(*e)[0].Message = x2
		}, "fail"},
		{"b short of CPU", func(_ *Made, _ *Waiter, e *[]corev1.Event, _ map[string]int) {
			(*e)[0].Message = "0/3 nodes are available: 1 Insufficient cpu, 2 node(s) didn't satisfy plugin(s) [NodeAffinity]."
		}, "fail"},
	} {
		m := made("relay-b", "worker2")
		w := Waiter{Pods: []corev1.Pod{pending(""), pending(k02Message)}, Claims: make([]resourceapi.ResourceClaim, 2), PodsWhole: true, ClaimsWhole: true}
		events := []corev1.Event{{Reason: "FailedScheduling", Message: k02Message}}
		h := map[string]int{"worker2": 1}
		tc.change(&m, &w, &events, h)
		if o := WrongNode(m, w, events, h, "worker", "worker2", 3); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

// k02Slices are the slices of worker and worker2, one device each.
var k02Slices = []resourceapi.ResourceSlice{slice("worker", "worker", "a0"), slice("worker2", "worker2", "b0")}

func TestHolders(t *testing.T) {
	claim := func(pool, device string) resourceapi.ResourceClaim {
		var cl resourceapi.ResourceClaim
		cl.Status.Allocation = &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
			Results: []resourceapi.DeviceRequestAllocationResult{{Driver: "dra.voip", Pool: pool, Device: device}}}}
		return cl
	}
	got := holders(k02Slices, []resourceapi.ResourceClaim{claim("worker2", "b0"), {}, claim("worker", "b0")})
	if len(got) != 2 || got["worker2"] != 1 || got[""] != 1 {
		t.Errorf("got %v, want worker2 holding 1 and 1 claim of a device no slice publishes", got)
	}
}

func TestNodeBinding(t *testing.T) {
	placed := func(name, node, pool, device string) Placed {
		r := running(name, pool, device)
		r.Pod.Spec.NodeName = node
		return Placed{Relay: r, Name: name, Node: node, Ready: true}
	}
	for _, tc := range []struct {
		name   string
		change func(*Made, map[string]int, []Placed)
		want   runjson.JudgmentResult
	}{
		{"each on its node", func(*Made, map[string]int, []Placed) {}, "holds"},
		{"a held when relay-a was listed", func(_ *Made, h map[string]int, _ []Placed) { h["worker"] = 1 }, "void"},
		{"a held and relay-a never Ready", func(_ *Made, h map[string]int, p []Placed) {
			h["worker"] = 1
			p[1].Ready = false
		}, "void"},
		{"relay-a without affinity", func(m *Made, _ map[string]int, _ []Placed) { m.Pod.Spec.Affinity = nil }, "fail"},
		{"relay-b never Ready", func(_ *Made, _ map[string]int, p []Placed) { p[0].Ready = false }, "fail"},
		{"relay-a on b with b's device", func(_ *Made, _ map[string]int, p []Placed) {
			p[1] = placed("relay-a", "worker2", "worker2", "b0")
			p[1].Node = "worker"
		}, "fail"},
		{"relay-b with a's device", func(_ *Made, _ map[string]int, p []Placed) {
			p[0].Claim.Status.Allocation.Devices.Results[0].Pool = "worker"
			p[0].Claim.Status.Allocation.Devices.Results[0].Device = "a0"
		}, "fail"},
		{"relay-a with a device no slice publishes", func(_ *Made, _ map[string]int, p []Placed) {
			p[1].Claim.Status.Allocation.Devices.Results[0].Device = "a9"
		}, "fail"},
	} {
		m := made("relay-a", "worker")
		relays := []Placed{placed("relay-b", "worker2", "worker2", "b0"), placed("relay-a", "worker", "worker", "a0")}
		h := map[string]int{}
		tc.change(&m, h, relays)
		if o := NodeBinding(m, h, "worker", relays, k02Slices); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

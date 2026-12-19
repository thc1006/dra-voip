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

package g2

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/equality"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Process is a process on a node, by its PID and its start time in clock
// ticks after boot, which tell a new process from one with a reused PID.
type Process struct {
	PID   int    `json:"pid"`
	Ticks uint64 `json:"startTicks"`
	Comm  string `json:"comm"`
}

// SecondStart is what a run left in which kubelet starts a relay's
// container again in the same Pod after its RTPengine, Killed, was
// killed. Claim is the relay's claim, Record the record of dra-voip-node
// on its node from Mark, its last event before the kill, and Samples
// every process the relay container ran from before the kill until
// SampledUntil; the run watched until WindowEnd. Epochs, Quarantines and
// Slices are what the API held, the slices as a watch saw them, without
// a break if Whole.
type SecondStart struct {
	Claim                   resourceapi.ResourceClaim
	Killed                  Process
	Samples                 []Process
	SampledUntil, WindowEnd time.Time
	Record                  []events.Event
	Mark                    events.Event
	Epochs                  []v1alpha1.RelayEpoch
	Quarantines             []v1alpha1.BlockQuarantine
	Slices                  []resourceapi.ResourceSlice
	Whole                   bool
}

// SecondStartAs judges kind, such as k06-second-start: from Mark on,
// AuthorizeStart of the claim is refused with AlreadyAuthorized and
// answers nothing else; the claim keeps one RelayEpoch; its block goes to
// Quarantined, with a BlockQuarantine for UnplannedEnd, and no later
// event moves it; no RTPengine starts after the killed one; and once a
// slice version taints the block's device Quarantined, every later one
// does. No refusal, or a record with a gap, voids it.
func SecondStartAs(kind string, s SecondStart) g1.Observation {
	var fails, voids []string
	uid := string(s.Claim.UID)
	pool, block := allocated(s.Claim)
	after, ok := g1.Since(s.Record, s.Mark)
	if !ok {
		return g1.NewObservation(kind, nil, []string{fmt.Sprintf("dra-voip-node's record has a gap or is not the one of event %d", s.Mark.Seq)})
	}
	refused := 0
	for _, e := range after {
		var d struct{ Claim, Result string }
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "authorize-result" && d.Claim == uid && d.Result == "AlreadyAuthorized":
			refused++
		case e.Kind == "authorize-result" && d.Claim == uid:
			fails = append(fails, fmt.Sprintf("AuthorizeStart of claim %s answered %s in event %d", uid, d.Result, e.Seq))
		}
	}
	quarantined, moved := stayedQuarantined(after, block)
	fails = append(fails, moved...)
	if refused == 0 {
		voids = append(voids, fmt.Sprintf("no AuthorizeStart of claim %s was refused with AlreadyAuthorized", uid))
	}
	if !quarantined {
		fails = append(fails, fmt.Sprintf("dra-voip-node did not move %s to Quarantined", block))
	}
	if !slices.ContainsFunc(s.Quarantines, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Block == block && q.Spec.Reason == "UnplannedEnd" }) {
		fails = append(fails, fmt.Sprintf("no BlockQuarantine names %s for UnplannedEnd", block))
	}
	if n := len(slices.DeleteFunc(slices.Clone(s.Epochs), func(e v1alpha1.RelayEpoch) bool { return e.Spec.ClaimUID != uid })); n != 1 {
		fails = append(fails, fmt.Sprintf("claim %s has %d RelayEpochs, not 1", uid, n))
	}
	for _, p := range s.Samples {
		if p.Comm == "rtpengine" && p.Ticks > s.Killed.Ticks {
			fails = append(fails, fmt.Sprintf("rtpengine %d started at tick %d, after the killed one", p.PID, p.Ticks))
			break
		}
	}
	if s.SampledUntil.Before(s.WindowEnd) {
		voids = append(voids, fmt.Sprintf("the samples end at %s, before the window ends at %s", s.SampledUntil, s.WindowEnd))
	}
	tainted := false
	for _, sl := range s.Slices {
		i := slices.IndexFunc(sl.Spec.Devices, func(d resourceapi.Device) bool { return d.Name == block })
		switch {
		case sl.Spec.Pool.Name != pool || i < 0:
		case g1.DeviceState(sl.Spec.Devices[i]) == "Quarantined":
			tainted = true
		case tainted:
			fails = append(fails, fmt.Sprintf("slice %s at resourceVersion %s publishes %s without its Quarantined taint", sl.Name, sl.ResourceVersion, block))
		}
	}
	switch {
	case !s.Whole:
		voids = append(voids, "the watch of the slices broke before the end")
	case !tainted:
		fails = append(fails, fmt.Sprintf("no slice version taints %s Quarantined", block))
	}
	return g1.NewObservation(kind, fails, voids)
}

// Setup is how a second start was set up: the binding of relay-pods
// before, narrowed to voip-ns1 and restored, the replies to the markers
// (marker-ns2 and marker-ns1 while narrowed, marker-ns2-restored after),
// relay-2 and the relay Pod scratch-1 with its sandbox before the kill
// and at the end, whether the killed process was alive, and how long
// the run watched after the first refusal.
type Setup struct {
	Before, Narrowed, Restored admissionv1.ValidatingAdmissionPolicyBinding
	Markers                    map[string]string
	Relay2, Scratch            [2]corev1.Pod
	Sandbox                    [2]string
	Alive                      bool
	Window                     time.Duration
}

// minWindow is CoolingTime, one periodic round and a 30 s margin: a block
// that would leave Quarantined does so within it.
const minWindow = 65 * time.Second

// Restarted returns why the second start in s did not happen as set up,
// each a reason to void kind: the binding narrowed and restored,
// marker-ns2 admitted as a Pod while narrowed, marker-ns1 and
// marker-ns2-restored denied by relay-pods, relay-2 unchanged, scratch-1 Ready
// before the kill of a live RTPengine, then started again in the same
// Pod and sandbox, with no Prepare of its claim after the mark, past its
// gateIngress bind, and watched for minWindow.
func Restarted(kind string, setup Setup, s SecondStart) g1.Observation {
	var voids []string
	if sel := setup.Narrowed.Spec.MatchResources; sel == nil || sel.NamespaceSelector == nil ||
		len(sel.NamespaceSelector.MatchExpressions) != 1 || !slices.Equal(sel.NamespaceSelector.MatchExpressions[0].Values, []string{"voip-ns1"}) {
		voids = append(voids, "the binding of relay-pods was not narrowed to voip-ns1")
	}
	if !equality.Semantic.DeepEqual(setup.Before.Spec, setup.Restored.Spec) {
		voids = append(voids, "the binding of relay-pods was not restored")
	}
	for _, name := range []string{"marker-ns1", "marker-ns2-restored"} {
		if r := setup.Markers[name]; !strings.Contains(r, "ValidatingAdmissionPolicy '"+relayPods+"'") {
			voids = append(voids, fmt.Sprintf("%s was not denied by %s: %s", name, relayPods, r))
		}
	}
	var admitted struct{ Kind string }
	if r := setup.Markers["marker-ns2"]; json.Unmarshal([]byte(r), &admitted) != nil || admitted.Kind != "Pod" {
		voids = append(voids, "marker-ns2 was not admitted: "+r)
	}
	if b, a := setup.Relay2[0], setup.Relay2[1]; b.Generation != a.Generation || !equality.Semantic.DeepEqual(b.Spec, a.Spec) {
		voids = append(voids, "relay-2 changed during the run")
	}
	before, after := setup.Scratch[0], setup.Scratch[1]
	if !podReady(before) || !setup.Alive || s.Killed.Comm != "rtpengine" {
		voids = append(voids, fmt.Sprintf("scratch-1 Ready %v before the kill of a live rtpengine: alive %v, %q", podReady(before), setup.Alive, s.Killed.Comm))
	}
	b, a := relayStatus(before), relayStatus(after)
	if b.RestartCount != 0 || a.RestartCount < 1 || before.UID != after.UID || setup.Sandbox[0] == "" || setup.Sandbox[0] != setup.Sandbox[1] {
		voids = append(voids, fmt.Sprintf("the relay container did not start again in the same Pod and sandbox: restarts %d to %d, Pod %s to %s, sandbox %q to %q",
			b.RestartCount, a.RestartCount, before.UID, after.UID, setup.Sandbox[0], setup.Sandbox[1]))
	}
	if t := a.LastTerminationState.Terminated; t != nil && strings.Contains(t.Message, "address already in use") {
		voids = append(voids, "the relay container ended at its gateIngress bind, before AuthorizeStart: "+t.Message)
	}
	if setup.Window < minWindow {
		voids = append(voids, fmt.Sprintf("the run watched %s after the first refusal, less than %s", setup.Window, minWindow))
	}
	seen, _ := g1.Since(s.Record, s.Mark)
	for _, e := range seen {
		var d struct{ Claims []string }
		if e.Kind == "prepare" && json.Unmarshal(e.Data, &d) == nil && slices.Contains(d.Claims, string(s.Claim.UID)) {
			voids = append(voids, fmt.Sprintf("dra-voip-node got a Prepare of claim %s in event %d", s.Claim.UID, e.Seq))
		}
	}
	return g1.NewObservation(kind, nil, voids)
}

// allocated returns the pool and device of a claim's one allocated
// device, or "".
func allocated(cl resourceapi.ResourceClaim) (pool, device string) {
	if a := cl.Status.Allocation; a != nil && len(a.Devices.Results) == 1 {
		return a.Devices.Results[0].Pool, a.Devices.Results[0].Device
	}
	return "", ""
}

// stayedQuarantined reports whether seen moved block to Quarantined,
// and why each later event of the block fails: it moved it out again.
func stayedQuarantined(seen []events.Event, block string) (bool, []string) {
	var moved []string
	quarantined := false
	for _, e := range seen {
		var d struct{ Block, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != block {
			continue
		}
		if quarantined {
			moved = append(moved, fmt.Sprintf("event %d moved %s out of Quarantined to %s", e.Seq, block, d.To))
		}
		quarantined = quarantined || d.To == "Quarantined"
	}
	return quarantined, moved
}

// relayStatus returns the status of p's relay container.
func relayStatus(p corev1.Pod) corev1.ContainerStatus {
	i := slices.IndexFunc(p.Status.ContainerStatuses, func(c corev1.ContainerStatus) bool { return c.Name == "relay" })
	if i < 0 {
		return corev1.ContainerStatus{}
	}
	return p.Status.ContainerStatuses[i]
}

func podReady(p corev1.Pod) bool {
	return slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
}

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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// t0 is when the control's freeze began; the cut runs from 10 to 20
// minutes after it.
var t0 = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

// got is o as a watch got it at d after t0.
func got[T any](d time.Duration, o T) Seen[T] {
	return Seen[T]{At: t0.Add(d), Type: "MODIFIED", Object: o}
}

// holding is claim uid with block b1 of worker-a allocated.
func holding(uid types.UID) resourceapi.ResourceClaim {
	return resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{UID: uid}, Status: resourceapi.ResourceClaimStatus{
		Allocation: &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
			Results: []resourceapi.DeviceRequestAllocationResult{{Pool: "worker-a", Device: "b1"}}}}}}
}

// nodeReady is worker-a seen at d with its Ready condition status since d.
func nodeReady(status corev1.ConditionStatus, d time.Duration) Seen[corev1.Node] {
	return got(d, corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-a", UID: "n1"}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
		{Type: corev1.NodeReady, Status: status, LastTransitionTime: metav1.NewTime(t0.Add(d))}}}})
}

// published is worker-a's slice with b1, seen at d.
func published(d time.Duration, taints ...resourceapi.DeviceTaint) Seen[resourceapi.ResourceSlice] {
	return got(d, resourceapi.ResourceSlice{ObjectMeta: metav1.ObjectMeta{Name: "s1", UID: "s1"}, Spec: resourceapi.ResourceSliceSpec{
		Pool: resourceapi.ResourcePool{Name: "worker-a"}, Devices: []resourceapi.Device{{Name: "b1", Taints: taints}}}})
}

func event(t *testing.T, seq uint64, d time.Duration, kind string, data any) events.Event {
	t.Helper()
	b, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return events.Event{Seq: seq, Realtime: t0.Add(d).UnixNano(), Kind: kind, Data: b}
}

// numbered numbers record as one process that lost nothing.
func numbered(record []events.Event) {
	for i := range record {
		record[i].Seq, record[i].Boottime = uint64(i+1), int64(i)
	}
}

// nodePod is dra-voip-node's Pod on worker-a, its container started at
// each of starts.
func nodePod(starts ...time.Duration) corev1.Pod {
	p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "dra-voip-node-x", UID: "nx", Labels: map[string]string{"app.kubernetes.io/name": "dra-voip-node"}},
		Spec: corev1.PodSpec{NodeName: "worker-a"}}
	for _, d := range starts {
		p.Status.ContainerStatuses = append(p.Status.ContainerStatuses, corev1.ContainerStatus{
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(t0.Add(d))}}})
	}
	return p
}

// refusalText is what a dra-voip-node that did not get the socket ends with.
const refusalText = "another dra-voip-node holds @dra-voip-node in this network namespace, pid 2137: address already in use"

// lockedOut is dra-voip-node's Pod at d and just before: its container c1,
// started at 23m, ended because another held the socket, and c2 started at
// next.
func lockedOut(d, next time.Duration) []Seen[corev1.Pod] {
	first, last := nodePod(23*time.Minute), nodePod(next)
	first.Status.ContainerStatuses[0].ContainerID, last.Status.ContainerStatuses[0].ContainerID = "containerd://c1", "containerd://c2"
	last.Status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{
		ContainerID: "containerd://c1", StartedAt: metav1.NewTime(t0.Add(23 * time.Minute)),
		Message: refusalText,
	}
	return []Seen[corev1.Pod]{got(d-time.Second, first), got(d, last)}
}

func drop(id runjson.ID, counted int64) []runjson.Injection {
	return []runjson.Injection{
		{ID: id, Kind: "port-block", Observed: true, EMax: new(t0.Add(10 * time.Minute)), NFTCounter: &runjson.NFTCounter{After: counted}},
		{ID: id + "-off", Kind: "unblock", Observed: true, EMin: new(t0.Add(20 * time.Minute))},
	}
}

// heldBy is the node's refusal of a Prepare of f02-target's claim for b1.
const heldBy = "try again later: BlockHeld: block b1 is held by claim ca"

// beating is a heartbeat every 10 s from 9m to 23m that lists 41 until
// last.
func beating(last time.Duration) []Beat {
	var out []Beat
	for d := 9 * time.Minute; d <= 23*time.Minute; d += 10 * time.Second {
		b := Beat{At: t0.Add(d)}
		if d <= last {
			b.Relays = []string{"41"}
		}
		out = append(out, b)
	}
	return out
}

// cut is a `cut` run whose observations hold: the control froze from t0
// for 30 s, relay-a held b1, worker-a was not Ready from 10m50s,
// relay-a's Pod was evicted at 15m, the probes failed to schedule, the
// heartbeat listed relay-a until 21m, and dra-voip-node refused
// f02-target at 21m and freed b1 at 25m.
func cut(t *testing.T) Cut {
	relayA := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-a", UID: "pa"}}
	evicted := relayA
	evicted.DeletionTimestamp, evicted.DeletionGracePeriodSeconds = new(metav1.NewTime(t0.Add(25*time.Minute))), new(int64(600))
	claim := holding("ca")
	claim.Status.ReservedFor = []resourceapi.ResourceClaimConsumerReference{{Name: "relay-a", UID: "pa"}}
	return Cut{
		Variant:    "cut",
		Injections: append(drop("cut-worker-a", 7), drop("cut-worker-a-in", 3)...),
		Steps:      map[string]time.Time{"stop": t0, "thaw": t0.Add(30 * time.Second)},
		RelayA:     relayA,
		Claim:      claim,
		Control:    holding("cc"),
		Target:     holding("ct"),
		Nodes:      []Seen[corev1.Node]{nodeReady(corev1.ConditionTrue, -time.Hour), nodeReady(corev1.ConditionUnknown, 10*time.Minute+50*time.Second)},
		Pods:       []Seen[corev1.Pod]{got(-time.Hour, relayA), got(15*time.Minute, evicted)},
		Claims:     []Seen[resourceapi.ResourceClaim]{got(-time.Hour, claim)},
		Slices:     []Seen[resourceapi.ResourceSlice]{published(5*time.Minute, resourceapi.DeviceTaint{Key: "dra.voip/held"})},
		Events: []corev1.Event{
			{InvolvedObject: corev1.ObjectReference{Name: "relay-n"}, Reason: "FailedScheduling"},
			{InvolvedObject: corev1.ObjectReference{Name: "f02-probe"}, Reason: "FailedScheduling"},
		},
		Beats: beating(21 * time.Minute),
		Record: []events.Event{
			event(t, 1, 2*time.Minute, "prepare", map[string][]string{"claims": {"ca"}}),
			event(t, 2, 22*time.Minute, "block-state", map[string]string{"block": "b1", "from": "Draining", "to": "Quarantined"}),
			event(t, 3, 21*time.Minute, "prepare-result", map[string]string{"claim": "ct", "error": heldBy}),
			event(t, 4, 25*time.Minute, "block-state", map[string]string{"block": "b1", "from": "Quarantined", "to": "Cleaning"}),
		},
		NodePods: []Seen[corev1.Pod]{got(-time.Hour, nodePod(-time.Hour))},
		Whole:    true,
	}
}

// labRun makes c a lab run whose worker-a tried its API server every 2 s
// from 5 to 25 minutes after t0, and failed at from and up to until.
func labRun(c *Cut, from, until time.Duration) {
	for i := range c.Injections {
		c.Injections[i].Host = "lab-host"
	}
	for d := 5 * time.Minute; d < 25*time.Minute; d += 2 * time.Second {
		status := 0
		if within(t0.Add(d), t0.Add(from), t0.Add(until)) {
			status = 124
		}
		c.Connects = append(c.Connects, Connect{At: t0.Add(d), Status: status})
	}
}

func TestF02Precondition(t *testing.T) {
	forced := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-a", UID: "pa", DeletionTimestamp: new(metav1.NewTime(t0.Add(12 * time.Minute))),
		DeletionGracePeriodSeconds: new(int64(0))}}
	gone := nodeReady(corev1.ConditionUnknown, 12*time.Minute)
	gone.Type = "DELETED"
	back := nodeReady(corev1.ConditionTrue, 21*time.Minute)
	back.Object.UID = "n2"
	tainted := nodeReady(corev1.ConditionUnknown, 12*time.Minute)
	tainted.Object.Spec.Taints = []corev1.Taint{{Key: corev1.TaintNodeOutOfService, Effect: corev1.TaintEffectNoExecute}}
	for _, tt := range []struct {
		name   string
		change func(*Cut)
		want   runjson.JudgmentResult
	}{
		{name: "held", change: func(*Cut) {}, want: "holds"},
		{name: "a drop counted nothing", change: func(c *Cut) { c.Injections[2].NFTCounter.After = 0 }, want: "void"},
		{name: "a drop not released", change: func(c *Cut) { c.Injections = c.Injections[:3] }, want: "void"},
		{name: "one drop", change: func(c *Cut) { c.Injections = c.Injections[:2] }, want: "void"},
		{name: "not Ready for 50 s only", change: func(c *Cut) { c.Nodes[1] = nodeReady(corev1.ConditionUnknown, 19*time.Minute+10*time.Second) }, want: "void"},
		{name: "Ready again in the cut", change: func(c *Cut) { c.Nodes = append(c.Nodes, nodeReady(corev1.ConditionTrue, 15*time.Minute)) }, want: "void"},
		{name: "lab, unreachable through the cut", change: func(c *Cut) { labRun(c, 10*time.Minute, 20*time.Minute) }, want: "holds"},
		{name: "lab, always reachable", change: func(c *Cut) { labRun(c, 0, 0) }, want: "void"},
		{name: "lab, unreachable for 52 s", change: func(c *Cut) { labRun(c, 11*time.Minute, 11*time.Minute+54*time.Second) }, want: "holds"},
		{name: "lab, unreachable for 50 s only", change: func(c *Cut) { labRun(c, 11*time.Minute, 11*time.Minute+52*time.Second) }, want: "void"},
		{name: "lab, unreachable before the cut and 50 s into it", change: func(c *Cut) { labRun(c, 6*time.Minute, 10*time.Minute+52*time.Second) }, want: "void"},
		{name: "lab, unreachable from 50 s before the release on", change: func(c *Cut) { labRun(c, 19*time.Minute+8*time.Second, 25*time.Minute) }, want: "void"},
		{name: "lab, one connect in the middle of a minute", change: func(c *Cut) {
			labRun(c, 11*time.Minute, 12*time.Minute)
			c.Connects[6*30+15].Status = 0
		}, want: "void"},
		{name: "lab, probes missing for 20 s while reachable", change: func(c *Cut) {
			labRun(c, 0, 0)
			c.Connects = slices.DeleteFunc(c.Connects, func(a Connect) bool {
				return within(a.At, t0.Add(15*time.Minute), t0.Add(15*time.Minute+20*time.Second))
			})
		}, want: "void"},
		{name: "relay-a's claim not reserved", change: func(c *Cut) { c.Claim.Status.ReservedFor = nil }, want: "void"},
		{name: "published without a taint at the cut", change: func(c *Cut) { c.Slices = append(c.Slices, published(9*time.Minute)) }, want: "void"},
		{name: "taint dropped after the cut", change: func(c *Cut) { c.Slices = append(c.Slices, published(11*time.Minute)) }, want: "holds"},
		{name: "control got another block", change: func(c *Cut) { c.Control.Status.Allocation.Devices.Results[0].Device = "b2" }, want: "void"},
		{name: "control prepared", change: func(c *Cut) {
			c.Record = append(c.Record, event(t, 5, 40*time.Second, "prepare", map[string][]string{"claims": {"cc"}}))
		}, want: "void"},
		{name: "not Ready in the freeze", change: func(c *Cut) {
			c.Nodes = slices.Insert(c.Nodes, 1, nodeReady(corev1.ConditionUnknown, 20*time.Second), nodeReady(corev1.ConditionTrue, 25*time.Second))
		}, want: "void"},
		{name: "not Ready when the freeze began", change: func(c *Cut) { c.Nodes[0] = nodeReady(corev1.ConditionUnknown, -time.Hour) }, want: "void"},
		{name: "no thaw step", change: func(c *Cut) { delete(c.Steps, "thaw") }, want: "void"},
		{name: "relay-a not evicted", change: func(c *Cut) { c.Pods = c.Pods[:1] }, want: "void"},
		{name: "relay-a evicted after the release", change: func(c *Cut) { c.Pods[1].Object.DeletionGracePeriodSeconds = new(int64(1)) }, want: "void"},
		{name: "an unknown variant", change: func(c *Cut) { c.Variant = "cutt" }, want: "void"},
		{name: "force-delete", change: func(c *Cut) { c.Variant, c.Pods = "force-delete", []Seen[corev1.Pod]{got(12*time.Minute, forced)} }, want: "holds"},
		{name: "force-delete without the delete", change: func(c *Cut) { c.Variant = "force-delete" }, want: "void"},
		{name: "force-delete after the release", change: func(c *Cut) { c.Variant, c.Pods = "force-delete", []Seen[corev1.Pod]{got(21*time.Minute, forced)} }, want: "void"},
		{name: "node-deleted", change: func(c *Cut) { c.Variant, c.Nodes = "node-deleted", append(c.Nodes, gone, back) }, want: "holds"},
		{name: "node-deleted, not back", change: func(c *Cut) { c.Variant, c.Nodes = "node-deleted", append(c.Nodes, gone) }, want: "void"},
		{name: "node-deleted, not deleted", change: func(c *Cut) { c.Variant, c.Nodes = "node-deleted", append(c.Nodes, back) }, want: "void"},
		{name: "out-of-service", change: func(c *Cut) { c.Variant, c.Nodes = "out-of-service", append(c.Nodes, tainted) }, want: "holds"},
		{name: "out-of-service without the taint", change: func(c *Cut) { c.Variant = "out-of-service" }, want: "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := cut(t)
			tt.change(&c)
			if got := F02Precondition(c); got.Result != tt.want {
				t.Errorf("F02Precondition() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// A grant after events that the record lacks may have come after the block
// was Available again.
func TestF02GrantAfterLostEvents(t *testing.T) {
	for lost, want := range map[uint64]runjson.JudgmentResult{0: "fail", 1: "void"} {
		c := cut(t)
		numbered(c.Record)
		grant := event(t, 5+lost, 27*time.Minute, "prepare-result", map[string]string{"claim": "ct", "cdiID": "dra.voip/block=b1"})
		grant.Boottime = 5
		c.Record = append(c.Record, grant)
		if got := DriverLayer("f02-driver-layer", c); got.Result != want {
			t.Errorf("DriverLayer() after %d lost events = %s %q, want %s", lost, got.Result, got.Reasons, want)
		}
	}
}

// Records that are not whole void f02-records and leave f02-precondition
// as it is.
func TestF02WholeRecords(t *testing.T) {
	drop := func(c *Cut, from, until time.Duration) {
		c.Connects = slices.DeleteFunc(c.Connects, func(a Connect) bool { return within(a.At, t0.Add(from), t0.Add(until)) })
	}
	for _, tt := range []struct {
		name   string
		change func(*Cut)
		want   runjson.JudgmentResult
	}{
		{name: "kind", change: func(*Cut) {}, want: "holds"},
		{name: "a watch stopped", change: func(c *Cut) { c.Whole = false }, want: "void"},
		{name: "unreachable through the cut", change: func(c *Cut) { labRun(c, 10*time.Minute, 20*time.Minute) }, want: "holds"},
		{name: "enough failures before a gap", change: func(c *Cut) {
			labRun(c, 10*time.Minute, 20*time.Minute)
			drop(c, 12*time.Minute, 25*time.Minute)
		}, want: "holds"},
		{name: "no probes", change: func(c *Cut) { labRun(c, 0, 0); c.Connects = nil }, want: "void"},
		{name: "never reachable", change: func(c *Cut) { labRun(c, 5*time.Minute, 25*time.Minute) }, want: "void"},
		{name: "never reachable after a broken line", change: func(c *Cut) {
			labRun(c, 5*time.Minute, 25*time.Minute)
			c.Connects[0] = Connect{At: c.Connects[0].At, Broken: true}
		}, want: "void"},
		{name: "none between two failures", change: func(c *Cut) {
			labRun(c, 0, 0)
			c.Connects = []Connect{{At: t0.Add(9 * time.Minute)}, {At: t0.Add(11 * time.Minute), Status: 124}, {At: t0.Add(19 * time.Minute), Status: 124}}
		}, want: "void"},
		{name: "a broken line every 40 s", change: func(c *Cut) {
			labRun(c, 10*time.Minute, 20*time.Minute)
			for i := 0; i < len(c.Connects); i += 20 {
				c.Connects[i].Broken = true
			}
		}, want: "void"},
		{name: "none in the last minute", change: func(c *Cut) { labRun(c, 0, 0); drop(c, 19*time.Minute, 25*time.Minute) }, want: "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := cut(t)
			tt.change(&c)
			if got := WholeRecords("f02-records", c); got.Result != tt.want {
				t.Errorf("WholeRecords() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
			if got := F02Precondition(c); got.Result != "holds" {
				t.Errorf("F02Precondition() = %s %q, want holds", got.Result, got.Reasons)
			}
		})
	}
}

// What a watch saw of a setup that did not hold voids f02-precondition
// also when a watch stopped, and what none saw does not.
func TestF02StoppedWatch(t *testing.T) {
	forced := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-a", UID: "pa", DeletionGracePeriodSeconds: new(int64(0))}}
	gone, tainted := nodeReady(corev1.ConditionTrue, 21*time.Minute), nodeReady(corev1.ConditionTrue, 21*time.Minute)
	gone.Type = "DELETED"
	tainted.Object.Spec.Taints = []corev1.Taint{{Key: corev1.TaintNodeOutOfService, Effect: corev1.TaintEffectNoExecute}}
	for _, tt := range []struct {
		name   string
		change func(*Cut)
		want   runjson.JudgmentResult
	}{
		{name: "not Ready not seen", change: func(c *Cut) { c.Nodes = c.Nodes[:1] }, want: "holds"},
		{name: "Ready again in the cut", change: func(c *Cut) { c.Nodes = append(c.Nodes, nodeReady(corev1.ConditionTrue, 15*time.Minute)) }, want: "void"},
		{name: "not Ready for 50 s only", change: func(c *Cut) { c.Nodes[1] = nodeReady(corev1.ConditionUnknown, 19*time.Minute+10*time.Second) }, want: "void"},
		{name: "last seen Ready 5 s into the cut", change: func(c *Cut) { c.Nodes[1] = nodeReady(corev1.ConditionTrue, 10*time.Minute+5*time.Second) }, want: "holds"},
		{name: "still Ready 30 s before the release", change: func(c *Cut) { c.Nodes[1] = nodeReady(corev1.ConditionTrue, 19*time.Minute+30*time.Second) }, want: "void"},
		{name: "no Node before the freeze", change: func(c *Cut) { c.Nodes = c.Nodes[1:] }, want: "holds"},
		{name: "not Ready in the freeze", change: func(c *Cut) {
			c.Nodes = slices.Insert(c.Nodes, 1, nodeReady(corev1.ConditionUnknown, 20*time.Second), nodeReady(corev1.ConditionTrue, 25*time.Second))
		}, want: "void"},
		{name: "no slice", change: func(c *Cut) { c.Slices = nil }, want: "holds"},
		{name: "no slice since relay-a got the block", change: func(c *Cut) { c.Slices = []Seen[resourceapi.ResourceSlice]{published(5 * time.Minute)} }, want: "holds"},
		{name: "published without a taint", change: func(c *Cut) { c.Slices = append(c.Slices, published(8*time.Minute), published(9*time.Minute)) }, want: "void"},
		{name: "eviction not seen", change: func(c *Cut) { c.Pods = c.Pods[:1] }, want: "holds"},
		{name: "evicted after the release", change: func(c *Cut) { c.Pods[1].Object.DeletionGracePeriodSeconds = new(int64(1)) }, want: "void"},
		{name: "force-delete not seen", change: func(c *Cut) { c.Variant, c.Pods = "force-delete", c.Pods[:1] }, want: "holds"},
		{name: "force-delete after the release", change: func(c *Cut) { c.Variant, c.Pods = "force-delete", []Seen[corev1.Pod]{got(21*time.Minute, forced)} }, want: "void"},
		{name: "node-deleted not seen", change: func(c *Cut) { c.Variant = "node-deleted" }, want: "holds"},
		{name: "node-deleted, not seen back", change: func(c *Cut) {
			inside := gone
			inside.At = t0.Add(12 * time.Minute)
			c.Variant, c.Nodes = "node-deleted", append(c.Nodes, inside)
		}, want: "holds"},
		{name: "node-deleted after the release", change: func(c *Cut) { c.Variant, c.Nodes = "node-deleted", append(c.Nodes, gone) }, want: "void"},
		{name: "out-of-service not seen", change: func(c *Cut) { c.Variant, c.Pods = "out-of-service", []Seen[corev1.Pod]{got(21*time.Minute, forced)} }, want: "holds"},
		{name: "out-of-service after the release", change: func(c *Cut) { c.Variant, c.Nodes = "out-of-service", append(c.Nodes, tainted) }, want: "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := cut(t)
			c.Whole = false
			tt.change(&c)
			if got := F02Precondition(c); got.Result != tt.want {
				t.Errorf("F02Precondition() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

func TestF02Window(t *testing.T) {
	bound := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "f02-probe"}, Spec: corev1.PodSpec{NodeName: "worker-a"}}
	freedAt := func(c *Cut, quarantined, cleaning time.Duration) {
		c.Record[1].Realtime, c.Record[3].Realtime = t0.Add(quarantined).UnixNano(), t0.Add(cleaning).UnixNano()
	}
	for _, tt := range []struct {
		name   string
		change func(*Cut)
		want   runjson.JudgmentResult
	}{
		{name: "held", change: func(*Cut) {}, want: "holds"},
		{name: "a probe got the block before relay-a's end", change: func(c *Cut) { c.Claims = append(c.Claims, got(15*time.Minute, holding("cp"))) }, want: "fail"},
		{name: "a probe got the block before the cut", change: func(c *Cut) { c.Claims = append(c.Claims, got(5*time.Minute, holding("cp"))) }, want: "holds"},
		{name: "a claim got the block once it was freed", change: func(c *Cut) {
			freedAt(c, 14*time.Minute, 15*time.Minute)
			c.Beats = beating(13 * time.Minute)
			c.Claims = append(c.Claims, got(17*time.Minute, holding("cp")))
		}, want: "holds"},
		{name: "Cleaning while relay-a ran does not end the window", change: func(c *Cut) {
			freedAt(c, 14*time.Minute, 15*time.Minute)
			c.Claims = append(c.Claims, got(17*time.Minute, holding("cp")))
		}, want: "fail"},
		{name: "relay-a's end and Cleaning before the cut", change: func(c *Cut) {
			freedAt(c, 9*time.Minute+53*time.Second, 9*time.Minute+55*time.Second)
			c.Beats = beating(9*time.Minute + 50*time.Second)
			c.Claims = append(c.Claims, got(15*time.Minute, holding("cp")))
		}, want: "void"},
		{name: "relay-a's end and Cleaning before the cut, the next heartbeat without the PIDs", change: func(c *Cut) {
			freedAt(c, 9*time.Minute+53*time.Second, 9*time.Minute+55*time.Second)
			c.Beats = beating(9*time.Minute + 50*time.Second)
			c.Beats[slices.IndexFunc(c.Beats, func(b Beat) bool { return len(b.Relays) == 0 })].Failed = true
			c.Claims = append(c.Claims, got(15*time.Minute, holding("cp")))
		}, want: "void"},
		{name: "relay-a's end and Cleaning before the cut, no heartbeat after it", change: func(c *Cut) {
			freedAt(c, 9*time.Minute+53*time.Second, 9*time.Minute+55*time.Second)
			c.Beats = beating(9*time.Minute + 50*time.Second)
			c.Beats = c.Beats[:slices.IndexFunc(c.Beats, func(b Beat) bool { return len(b.Relays) == 0 })]
			c.Claims = append(c.Claims, got(15*time.Minute, holding("cp")))
		}, want: "void"},
		{name: "relay-a's end before the cut, Cleaning after it", change: func(c *Cut) {
			c.Beats = beating(9*time.Minute + 50*time.Second)
			c.Claims = append(c.Claims, got(15*time.Minute, holding("cp")))
		}, want: "fail"},
		{name: "Cleaning before the cut, while relay-a ran", change: func(c *Cut) {
			freedAt(c, 9*time.Minute+53*time.Second, 9*time.Minute+55*time.Second)
			c.Claims = append(c.Claims, got(15*time.Minute, holding("cp")))
		}, want: "fail"},
		{name: "Quarantined does not end the window", change: func(c *Cut) {
			c.Record[1].Realtime, c.Record, c.Beats = t0.Add(14*time.Minute).UnixNano(), c.Record[:3], beating(13*time.Minute)
			c.Claims = append(c.Claims, got(19*time.Minute, holding("cp")))
		}, want: "fail"},
		{name: "relay-a and f02-target hold it", change: func(c *Cut) {
			c.Claims = append(c.Claims, got(15*time.Minute, holding("ca")), got(15*time.Minute, holding("ct")))
		}, want: "holds"},
		{name: "published untainted in the window", change: func(c *Cut) { c.Slices = append(c.Slices, published(23*time.Minute)) }, want: "fail"},
		{name: "published untainted once freed", change: func(c *Cut) { c.Slices = append(c.Slices, published(26*time.Minute)) }, want: "holds"},
		{name: "a probe bound", change: func(c *Cut) { c.Pods = append(c.Pods, got(15*time.Minute, bound)) }, want: "fail"},
		{name: "no FailedScheduling", change: func(c *Cut) { c.Events = c.Events[:1] }, want: "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := cut(t)
			tt.change(&c)
			numbered(c.Record)
			if got := SchedulerLayer("f02-scheduler-layer", c); got.Result != tt.want {
				t.Errorf("SchedulerLayer() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// Unless the heartbeats show how long relay-a ran, both layers and
// f03-owner-not-stopped are void. The preconditions do not read them.
func TestF02Beats(t *testing.T) {
	// broken moves the heartbeat after the one at d to gap after it.
	broken := func(d, gap time.Duration) []Beat {
		b := beating(21 * time.Minute)
		i := slices.IndexFunc(b, func(b Beat) bool { return b.At.Equal(t0.Add(d)) })
		b[i+1].At = b[i].At.Add(gap)
		return b
	}
	failed := func(d time.Duration) []Beat {
		b := beating(21 * time.Minute)
		i := slices.IndexFunc(b, func(b Beat) bool { return b.At.Equal(t0.Add(d)) })
		b[i] = Beat{At: b[i].At, Failed: true}
		return b
	}
	all := beating(21 * time.Minute)
	unlisted := beating(21 * time.Minute)
	for i := range unlisted[:18] {
		unlisted[i].Relays = nil
	}
	for _, tt := range []struct {
		name  string
		beats []Beat
		want  runjson.JudgmentResult
	}{
		{name: "every 10 s", beats: all, want: "holds"},
		{name: "none", want: "void"},
		{name: "one", beats: all[:1], want: "void"},
		{name: "three, minutes apart", beats: []Beat{all[0], all[72], all[84]}, want: "void"},
		{name: "none lists relay-a before the cut or the delete", beats: unlisted, want: "void"},
		{name: "11 s without one", beats: broken(15*time.Minute, 11*time.Second), want: "void"},
		{name: "11 s without one at relay-a's end", beats: broken(21*time.Minute, 11*time.Second), want: "void"},
		{name: "11 s without one after relay-a's end", beats: broken(22*time.Minute, 11*time.Second), want: "holds"},
		{name: "PIDs not listed once", beats: failed(15 * time.Minute), want: "void"},
		{name: "PIDs not listed at relay-a's end", beats: failed(21*time.Minute + 10*time.Second), want: "void"},
		{name: "PIDs not listed after relay-a's end", beats: failed(22 * time.Minute), want: "holds"},
		{name: "none after the last that lists relay-a", beats: all[:73], want: "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, d := cut(t), deleted(t)
			c.Beats, d.Beats = tt.beats, tt.beats
			for _, o := range []g1.Observation{F02Precondition(c), F03Precondition(d)} {
				if o.Result != "holds" {
					t.Errorf("%s = %s %q, want holds", o.Kind, o.Result, o.Reasons)
				}
			}
			for _, o := range []g1.Observation{SchedulerLayer("f02-scheduler-layer", c), DriverLayer("f02-driver-layer", c), OwnerNotStopped(d)} {
				if o.Result != tt.want {
					t.Errorf("%s = %s %q, want %s", o.Kind, o.Result, o.Reasons, tt.want)
				}
			}
		})
	}
}

// What fails these observations does so also when the heartbeats do not
// show how long relay-a ran.
func TestF02BeatsAndFail(t *testing.T) {
	c, d := cut(t), deleted(t)
	b := slices.Delete(beating(21*time.Minute), 40, 42)
	c.Beats, d.Beats = b, b
	c.Slices, d.Slices = append(c.Slices, published(15*time.Minute)), append(d.Slices, published(15*time.Minute))
	for _, o := range []g1.Observation{SchedulerLayer("f02-scheduler-layer", c), OwnerNotStopped(d)} {
		if o.Result != "fail" || !strings.Contains(fmt.Sprint(o.Reasons), "no heartbeat from ") {
			t.Errorf("%s = %s %q, want fail, also naming the heartbeats", o.Kind, o.Result, o.Reasons)
		}
	}
}

func TestAllocationKept(t *testing.T) {
	kept := cut(t).Claim
	released := kept
	released.Status.ReservedFor = nil
	removed := got(15*time.Minute, kept)
	removed.Type = "DELETED"
	for _, tt := range []struct {
		name   string
		claims []Seen[resourceapi.ResourceClaim]
		want   runjson.JudgmentResult
	}{
		{name: "kept", claims: []Seen[resourceapi.ResourceClaim]{got(15*time.Minute, kept)}, want: "holds"},
		{name: "reservation removed in the cut", claims: []Seen[resourceapi.ResourceClaim]{got(15*time.Minute, released)}, want: "fail"},
		{name: "deleted in the cut", claims: []Seen[resourceapi.ResourceClaim]{removed}, want: "fail"},
		{name: "deallocated after the release", claims: []Seen[resourceapi.ResourceClaim]{got(21*time.Minute, resourceapi.ResourceClaim{ObjectMeta: kept.ObjectMeta})}, want: "holds"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := cut(t)
			c.Claims = tt.claims
			if got := AllocationKept(c); got.Result != tt.want {
				t.Errorf("AllocationKept() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// target is a version of f02-target whose container started at d.
func target(d time.Duration) Seen[corev1.Pod] {
	return got(d, corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "f02-target"}, Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
		{Name: "relay", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(t0.Add(d))}}}}}})
}

// A claim that gets the block fails the scheduler layer up to where
// dra-voip-node's record is whole, and voids it from then on.
func TestF02RecordNotWhole(t *testing.T) {
	const relayRan = 20*time.Minute + 30*time.Second
	const stopAt, freedAt = 2, 3 // in the record
	refusedStop := []byte(`{"error":"` + refusalText + `"}`)
	// second makes the events from freedAt on those of a second process.
	second := func(c *Cut) {
		for i := range c.Record[freedAt:] {
			c.Record[freedAt+i].Process, c.Record[freedAt+i].Seq = "second", uint64(i+1)
		}
	}
	for _, tt := range []struct {
		name   string
		change func(*Cut)
		at     time.Duration
		want   runjson.JudgmentResult
	}{
		{"whole", func(*Cut) {}, 24 * time.Minute, "fail"},
		{"whole, once freed", func(*Cut) {}, 25*time.Minute + 30*time.Second, "holds"},
		{"no Cleaning, after the gap", func(c *Cut) { c.Record = slices.Delete(c.Record, freedAt, freedAt+1) }, 24 * time.Minute, "void"},
		{"no Cleaning, before the gap", func(c *Cut) { c.Record = slices.Delete(c.Record, freedAt, freedAt+1) }, 22 * time.Minute, "fail"},
		{"a gap before Cleaning", func(c *Cut) { c.Record = slices.Delete(c.Record, stopAt, stopAt+1) }, 24 * time.Minute, "void"},
		{"a gap after Cleaning", func(c *Cut) { c.Record[4].Seq++ }, 25*time.Minute + 30*time.Second, "holds"},
		{"a gap before the cut", func(c *Cut) {
			for i := range c.Record {
				c.Record[i].Seq += 7
			}
		}, 25*time.Minute + 30*time.Second, "holds"},
		{"a second process, the first without a stop", second, 24 * time.Minute, "void"},
		{"a second process, the first stopped", func(c *Cut) { second(c); c.Record[stopAt].Kind = "stop" }, 24 * time.Minute, "fail"},
		{"a second process, the first's end not shown", func(c *Cut) { second(c); c.Held = Held{"first", "no end"} }, 24 * time.Minute, "void"},
		{"a second process, the first's end shown", func(c *Cut) { second(c); c.Held = Held{Process: "first"} }, 24 * time.Minute, "fail"},
		{"a second process, a third one's end shown", func(c *Cut) { second(c); c.Held = Held{Process: "third"} }, 24 * time.Minute, "void"},
		{"the first's end shown, a gap before it", func(c *Cut) {
			second(c)
			c.Record[stopAt].Seq++
			c.Held = Held{Process: "first"}
		}, 24 * time.Minute, "void"},
		{"no Pod left, its end shown", func(c *Cut) {
			c.Record, c.NodePods[0].Type, c.Held = c.Record[:freedAt], "DELETED", Held{Process: "first"}
		}, 24 * time.Minute, "fail"},
		{"a second process, two starts seen", func(c *Cut) {
			second(c)
			c.Record[stopAt].Kind = "stop"
			c.NodePods = append(c.NodePods, got(26*time.Minute, nodePod(23*time.Minute, 24*time.Minute)))
		}, 24 * time.Minute, "void"},
		{"a second process, one start seen", func(c *Cut) {
			second(c)
			c.Record[stopAt].Kind = "stop"
			c.NodePods = append(c.NodePods, got(26*time.Minute, nodePod(23*time.Minute)))
		}, 24 * time.Minute, "fail"},
		{"a second process, one start seen, the other as the last one", func(c *Cut) {
			second(c)
			c.Record[stopAt].Kind = "stop"
			p := nodePod(24 * time.Minute)
			p.Status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{StartedAt: metav1.NewTime(t0.Add(23 * time.Minute))}
			c.NodePods = append(c.NodePods, got(26*time.Minute, p))
		}, 24 * time.Minute, "void"},
		{"a second process, a start before it refused", func(c *Cut) {
			second(c)
			c.Record[stopAt].Kind = "stop"
			c.NodePods = append(c.NodePods, lockedOut(26*time.Minute, 24*time.Minute)...)
		}, 24 * time.Minute, "fail"},
		{"a second process, a start refused in the same second", func(c *Cut) {
			second(c)
			c.Record[stopAt].Kind = "stop"
			c.NodePods = append(c.NodePods, got(25*time.Minute, nodePod(22*time.Minute)))
			c.NodePods = append(c.NodePods, lockedOut(26*time.Minute, 23*time.Minute)...)
		}, 24 * time.Minute, "void"},
		{"the first process refused before the cut", func(c *Cut) {
			second(c)
			c.Record[0].Kind, c.Record[1].Kind, c.Record[stopAt].Kind = "self-check", "self-check", "stop"
			c.Record[stopAt].Data = refusedStop
			c.NodePods = append(c.NodePods, got(26*time.Minute, nodePod(23*time.Minute)))
		}, 24 * time.Minute, "fail"},
		{"the second process refused, a start lost", func(c *Cut) {
			second(c)
			c.Record[stopAt].Kind, c.Record[freedAt].Kind, c.Record[freedAt+1].Kind = "stop", "self-check", "stop"
			c.Record[freedAt+1].Data = refusedStop
			c.NodePods = append(c.NodePods, lockedOut(26*time.Minute, 24*time.Minute)...)
		}, 24 * time.Minute, "void"},
		{"the second process failed its self-check", func(c *Cut) {
			second(c)
			c.Record[stopAt].Kind, c.Record[freedAt].Kind, c.Record[freedAt+1].Kind = "stop", "self-check", "stop"
			c.Record[freedAt+1].Data = []byte(`{"error":"self check failed"}`)
			c.NodePods = append(c.NodePods, got(26*time.Minute, nodePod(23*time.Minute)))
		}, 24 * time.Minute, "fail"},
		{"the second process just started", func(c *Cut) {
			second(c)
			c.Record[stopAt].Kind, c.Record[freedAt].Kind = "stop", "self-check"
			c.Record = c.Record[:freedAt+1]
			c.NodePods = append(c.NodePods, got(26*time.Minute, nodePod(23*time.Minute)))
		}, 24 * time.Minute, "fail"},
		{"only the second process, while relay-a ran", func(c *Cut) { second(c); c.Record = c.Record[freedAt:] }, relayRan, "fail"},
		{"only the second process", func(c *Cut) { second(c); c.Record = c.Record[freedAt:] }, 24 * time.Minute, "void"},
		{"two boots", func(c *Cut) { c.Record[freedAt].BootID = "2" }, 24 * time.Minute, "void"},
		{"no Pod left, no stop", func(c *Cut) { c.Record, c.NodePods[0].Type = c.Record[:freedAt], "DELETED" }, 24 * time.Minute, "void"},
		{"no Pod left, stopped", func(c *Cut) {
			c.Record, c.NodePods[0].Type = c.Record[:freedAt], "DELETED"
			c.Record[stopAt].Kind = "stop"
		}, 24 * time.Minute, "fail"},
		{"no Pod left, only the first process stopped", func(c *Cut) {
			second(c)
			c.Record, c.NodePods[0].Type = slices.Delete(c.Record, freedAt, freedAt+1), "DELETED"
			c.Record[stopAt].Kind, c.Record[freedAt].Seq = "stop", 1
		}, 28 * time.Minute, "void"},
		{"no Cleaning, the log cut, before its last event", func(c *Cut) { c.Record, c.Torn = c.Record[:freedAt], true }, 22 * time.Minute, "fail"},
		{"no Cleaning, the log cut, after its last event", func(c *Cut) { c.Record, c.Torn = c.Record[:freedAt], true }, 24 * time.Minute, "void"},
		{"the log cut after Cleaning", func(c *Cut) { c.Torn = true }, 25*time.Minute + 30*time.Second, "holds"},
		{"the log empty, no Pod left, stopped", func(c *Cut) {
			c.Record, c.NodePods[0].Type, c.Torn = c.Record[:freedAt], "DELETED", true
			c.Record[stopAt].Kind = "stop"
		}, 24 * time.Minute, "fail"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := cut(t)
			c.Record = []events.Event{c.Record[0], c.Record[2], event(t, 0, 22*time.Minute+20*time.Second, "external-lock", nil),
				c.Record[3], event(t, 0, 27*time.Minute, "external-lock", nil)}
			numbered(c.Record)
			for i := range c.Record {
				c.Record[i].Process = "first"
			}
			tt.change(&c)
			for i := range c.Injections {
				if c.Injections[i].Kind == "unblock" {
					c.Injections[i].EMin = new(t0.Add(26 * time.Minute))
				}
			}
			c.Claims = append(c.Claims, got(tt.at, holding("cp")))
			if got := SchedulerLayer("f02-scheduler-layer", c); got.Result != tt.want {
				t.Errorf("SchedulerLayer() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// The driver layer is void when the record lacks events from the cut on,
// and a grant in the record still fails it.
func TestF02DriverRecord(t *testing.T) {
	const lockAt, grantAt, refusedAt = 1, 2, 3 // in the record
	// lateGrant has a call in the window and a grant after it.
	lateGrant := func(c *Cut) {
		c.Record = slices.Insert(slices.Delete(c.Record, grantAt, grantAt+1), refusedAt, event(t, 0, 21*time.Minute, "prepare", map[string][]string{"claims": {"ct"}}))
		c.Record = append(c.Record, event(t, 0, 26*time.Minute, "prepare-result", map[string]string{"claim": "ct", "cdiID": "dra.voip/block=b1"}))
		numbered(c.Record)
	}
	// again has no grant, and the block Available again at 26m.
	again := func(c *Cut) {
		c.Record = append(slices.Delete(c.Record, grantAt, grantAt+1),
			event(t, 0, 26*time.Minute, "block-state", map[string]string{"block": "b1", "from": "Cooling", "to": "Available"}))
		numbered(c.Record)
	}
	// restarted has a second process write the last event of again. The first
	// one's last event is of kind.
	restarted := func(c *Cut, kind string) {
		again(c)
		last := len(c.Record) - 1
		c.Record = slices.Insert(c.Record, last, event(t, 0, 25*time.Minute+30*time.Second, kind, nil))
		numbered(c.Record)
		c.Record[last+1].Process, c.Record[last+1].Seq = "second", 1
		c.NodePods = append(c.NodePods, got(26*time.Minute, nodePod(-time.Hour, 25*time.Minute+40*time.Second)))
	}
	for _, tt := range []struct {
		name   string
		change func(*Cut)
		want   runjson.JudgmentResult
	}{
		{"a grant while relay-a ran", func(*Cut) {}, "fail"},
		{"a gap there", func(c *Cut) { c.Record = slices.Delete(c.Record, grantAt, grantAt+1) }, "void"},
		{"a gap before the grant", func(c *Cut) { c.Record = slices.Delete(c.Record, lockAt, lockAt+1) }, "fail"},
		{"no grant and no gap", func(c *Cut) { c.Record = slices.Delete(c.Record, grantAt, grantAt+1); numbered(c.Record) }, "holds"},
		{"a gap after the window", func(c *Cut) {
			c.Record = append(slices.Delete(c.Record, grantAt, grantAt+1), event(t, 0, 27*time.Minute, "external-lock", nil))
			numbered(c.Record)
			c.Record[len(c.Record)-1].Seq++
		}, "void"},
		{"a gap once the block was Available again", func(c *Cut) {
			again(c)
			c.Record = append(c.Record, event(t, 0, 27*time.Minute, "external-lock", nil))
			numbered(c.Record)
			c.Record[len(c.Record)-1].Seq++
		}, "holds"},
		{"a gap before the block was Available again", func(c *Cut) {
			again(c)
			c.Record[len(c.Record)-1].Seq++
		}, "void"},
		{"a restart before the block was Available again, stopped", func(c *Cut) { restarted(c, "stop") }, "holds"},
		{"a restart before the block was Available again, no stop", func(c *Cut) { restarted(c, "external-lock") }, "void"},
		{"the last line cut after the window", func(c *Cut) {
			c.Record, c.Torn = slices.Delete(c.Record, grantAt, grantAt+1), true
			numbered(c.Record)
		}, "void"},
		{"the last line cut after a grant", func(c *Cut) { lateGrant(c); c.Torn = true }, "fail"},
		{"a line not read once the block was Available again", func(c *Cut) { again(c); c.Unread = errUnread }, "holds"},
		{"a line not read, a grant before it", func(c *Cut) { c.Unread = errUnread }, "fail"},
		{"a line not read in the window", func(c *Cut) {
			c.Record, c.Unread = slices.Delete(c.Record, grantAt, len(c.Record)), errUnread
		}, "void"},
		{"called in the window, granted after it", lateGrant, "fail"},
		{"called in the window, a gap before a grant after it", func(c *Cut) { lateGrant(c); c.Record[len(c.Record)-1].Seq++ }, "void"},
		{"only a second process, from after the grant", func(c *Cut) {
			c.Record = c.Record[refusedAt:]
			for i := range c.Record {
				c.Record[i].Process, c.Record[i].Seq = "second", uint64(i+1)
			}
		}, "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := cut(t)
			c.Record = []events.Event{c.Record[0], event(t, 0, 19*time.Minute, "external-lock", nil),
				event(t, 0, 20*time.Minute+5*time.Second, "prepare-result", map[string]string{"claim": "ct", "cdiID": "dra.voip/block=b1"}),
				event(t, 0, 20*time.Minute+10*time.Second, "prepare-result", map[string]string{"claim": "ct", "error": heldBy}), c.Record[1], c.Record[3]}
			numbered(c.Record)
			tt.change(&c)
			if got := DriverLayer("f02-driver-layer", c); got.Result != tt.want {
				t.Errorf("DriverLayer() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

func TestF02DriverLayer(t *testing.T) {
	result := func(seq uint64, d time.Duration, key, value string) events.Event {
		return event(t, seq, d, "prepare-result", map[string]string{"claim": "ct", key: value})
	}
	// granted is relay-a's own Prepare result, which the judge must not
	// take for f02-target's.
	granted := event(t, 2, 2*time.Minute, "prepare-result", map[string]string{"claim": "ca", "cdiID": "dra.voip/block=b1"})
	called := event(t, 0, 21*time.Minute+10*time.Second, "prepare", map[string][]string{"claims": {"cb", "ct"}})
	available := event(t, 5, 26*time.Minute, "block-state", map[string]string{"block": "b1", "from": "Cooling", "to": "Available"})
	// late is a run of variant in which kubelet ended relay-a at the
	// release, at 21m30s, before it sent f02-target's first Prepare.
	late := func(variant string) func(*Cut) {
		return func(c *Cut) {
			c.Variant = variant
			c.Record = []events.Event{c.Record[0], granted,
				event(t, 3, 21*time.Minute+30*time.Second, "block-state", map[string]string{"block": "b1", "from": "Starting", "to": "Cleaning"}),
				result(4, 21*time.Minute+30*time.Second, "error", "BlockNotAvailable: block b1 is Cleaning")}
		}
	}
	// evicted is a run of out-of-service in which dra-voip-node's Pod on
	// worker-a was deleted at d and f02-target got no Prepare in the window.
	evicted := func(d time.Duration) func(*Cut) {
		return func(c *Cut) {
			c.Variant = "out-of-service"
			c.Record = slices.Insert(slices.Delete(c.Record, 2, 3), 1, granted)
			c.Record = append(c.Record, event(t, 5, 28*time.Minute, "stop", nil))
			gone := got(d, nodePod(-time.Hour))
			gone.Type = "DELETED"
			gone.Object.Status.Conditions = []corev1.PodCondition{{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue, Reason: "DeletionByTaintManager"}}
			c.NodePods = append(c.NodePods, gone)
		}
	}
	for _, tt := range []struct {
		name   string
		change func(*Cut)
		want   runjson.JudgmentResult
		note   string
	}{
		{name: "refused", change: func(*Cut) {}, want: "holds"},
		{name: "refused as not available", change: func(c *Cut) {
			c.Record[2] = result(3, 21*time.Minute, "error", "BlockNotAvailable: block b1 is Quarantined")
		}, want: "holds"},
		{name: "a grant before the block was freed", change: func(c *Cut) { c.Record = append(c.Record, result(9, 23*time.Minute, "cdiID", "dra.voip/block=b1")) }, want: "fail"},
		{name: "a grant once the block was Available again", change: func(c *Cut) {
			c.Record = append(c.Record, available, result(9, 27*time.Minute, "cdiID", "dra.voip/block=b1"))
		}, want: "holds"},
		{name: "a grant while the block cooled", change: func(c *Cut) {
			c.Record = append(c.Record, result(9, 25*time.Minute, "cdiID", "dra.voip/block=b1"), available)
		}, want: "fail"},
		{name: "a grant of a block that was never Available again", change: func(c *Cut) { c.Record = append(c.Record, result(9, 27*time.Minute, "cdiID", "dra.voip/block=b1")) }, want: "fail"},
		{name: "a grant after another block was Available", change: func(c *Cut) {
			c.Record = append(c.Record, event(t, 5, 26*time.Minute, "block-state", map[string]string{"block": "b2", "from": "Cooling", "to": "Available"}),
				result(9, 27*time.Minute, "cdiID", "dra.voip/block=b1"))
		}, want: "fail"},
		{name: "no refusal in the window", change: func(c *Cut) { c.Record = slices.Delete(c.Record, 2, 3) }, want: "void"},
		{name: "first refusal for another reason", change: func(c *Cut) {
			c.Record = slices.Insert(c.Record, 2, result(8, 20*time.Minute+30*time.Second, "error", "try again later: ClaimNotReserved: ct"))
		}, want: "void"},
		{name: "a later refusal for another reason", change: func(c *Cut) { c.Record = append(c.Record, result(8, 22*time.Minute, "error", "ClaimNotReserved: ct")) }, want: "fail"},
		{name: "another claim's grant", change: func(c *Cut) {
			c.Record = append(c.Record, event(t, 9, 23*time.Minute, "prepare-result", map[string]string{"claim": "cb", "cdiID": "dra.voip/block=b2"}))
		}, want: "holds"},
		{name: "f02-target started in the window", change: func(c *Cut) { c.Pods = append(c.Pods, target(22*time.Minute)) }, want: "fail"},
		{name: "f02-target started once freed", change: func(c *Cut) { c.Pods = append(c.Pods, target(27*time.Minute)) }, want: "holds"},
		{name: "first Prepare after the release, cut", change: late("cut"), want: "holds", note: "not executed in this cluster variant"},
		{name: "first Prepare after the release, force-delete", change: late("force-delete"), want: "holds", note: "not executed in this cluster variant"},
		{name: "first Prepare after the release, pod", change: late("pod"), want: "holds", note: "not executed in this cluster variant"},
		{name: "first Prepare after the release, node-deleted", change: late("node-deleted"), want: "holds", note: "not executed in this cluster variant"},
		{name: "first Prepare after the release, claim", change: late("claim"), want: "void"},
		{name: "refused, then called without a result", change: func(c *Cut) { c.Record = slices.Insert(c.Record, 3, called) }, want: "void"},
		{name: "called in the window, no result, node-deleted", change: func(c *Cut) {
			late("node-deleted")(c)
			c.Record = slices.Insert(c.Record[:3], 2, called)
		}, want: "void"},
		{name: "called in the window, refused after it, node-deleted", change: func(c *Cut) {
			late("node-deleted")(c)
			c.Record = slices.Insert(c.Record, 2, called)
		}, want: "holds"},
		{name: "called in the window, granted after it, node-deleted", change: func(c *Cut) {
			late("node-deleted")(c)
			c.Record = append(slices.Insert(c.Record[:3], 2, called), result(9, 26*time.Minute, "cdiID", "dra.voip/block=b1"))
		}, want: "fail"},
		{name: "called after the window, granted, node-deleted", change: func(c *Cut) {
			late("node-deleted")(c)
			later := called
			later.Realtime = t0.Add(26 * time.Minute).UnixNano()
			c.Record = append(c.Record[:3], available, later, result(9, 26*time.Minute, "cdiID", "dra.voip/block=b1"))
		}, want: "holds", note: "not executed in this cluster variant"},
		{name: "first Prepare granted while the block cooled, cut", change: func(c *Cut) {
			late("cut")(c)
			c.Record[3] = result(4, 21*time.Minute+30*time.Second, "cdiID", "dra.voip/block=b1")
		}, want: "fail"},
		{name: "f02-target started in the window, first Prepare after the release, cut", change: func(c *Cut) {
			late("cut")(c)
			c.Pods = append(c.Pods, target(21*time.Minute))
		}, want: "fail"},
		{name: "held by relay-a's claim after the release, cut", change: func(c *Cut) {
			late("cut")(c)
			c.Record[3] = result(4, 21*time.Minute+30*time.Second, "error", heldBy)
		}, want: "holds"},
		{name: "held by another claim after the release, cut", change: func(c *Cut) {
			late("cut")(c)
			c.Record[3] = result(4, 21*time.Minute+30*time.Second, "error", "try again later: BlockHeld: block b1 is held by claim cx")
		}, want: "holds", note: "not executed in this cluster variant: f02-target's first Prepare result, event 4, came after relay-a's block left its holder in event 3 and did not name relay-a's claim"},
		{name: "held by relay-a's claim after the release, claim", change: func(c *Cut) {
			late("claim")(c)
			c.Record[3] = result(4, 21*time.Minute+30*time.Second, "error", heldBy)
		}, want: "void"},
		{name: "held by relay-a's claim after the release of a cut that counted nothing, cut", change: func(c *Cut) {
			late("cut")(c)
			c.Record[3] = result(4, 21*time.Minute+30*time.Second, "error", heldBy)
			c.Injections = append(drop("cut-worker-a", 0), drop("cut-worker-a-in", 3)...)
		}, want: "void"},
		{name: "held by relay-a's claim before the move, cut", change: func(c *Cut) {
			late("cut")(c)
			c.Record = []events.Event{c.Record[0], c.Record[1], result(3, 21*time.Minute+30*time.Second, "error", heldBy),
				event(t, 4, 21*time.Minute+30*time.Second, "block-state", map[string]string{"block": "b1", "from": "Starting", "to": "Cleaning"})}
		}, want: "void"},
		{name: "dra-voip-node evicted, out-of-service", change: evicted(12 * time.Minute), want: "holds", note: "evicted by the out-of-service taint"},
		{name: "dra-voip-node evicted after f02-target's first Prepare, out-of-service", change: func(c *Cut) {
			evicted(27 * time.Minute)(c)
			c.Record = append(c.Record, result(9, 26*time.Minute, "error", "BlockNotAvailable: block b1 is Cleaning"))
		}, want: "void"},
		{name: "no watch of dra-voip-node's Pods, out-of-service", change: func(c *Cut) {
			evicted(12 * time.Minute)(c)
			c.NodePods = nil
		}, want: "void"},
		{name: "dra-voip-node's Pod deleted on worker-b, out-of-service", change: func(c *Cut) {
			evicted(12 * time.Minute)(c)
			c.NodePods[1].Object.Spec.NodeName = "worker-b"
		}, want: "void"},
		{name: "dra-voip-node evicted after a cut that counted nothing, out-of-service", change: func(c *Cut) {
			evicted(12 * time.Minute)(c)
			c.Injections = append(drop("cut-worker-a", 0), drop("cut-worker-a-in", 3)...)
		}, want: "void"},
		{name: "f02-target started in the window, out-of-service", change: func(c *Cut) {
			evicted(12 * time.Minute)(c)
			c.Pods = append(c.Pods, target(22*time.Minute))
		}, want: "fail"},
		{name: "a grant in the window, out-of-service", change: func(c *Cut) {
			evicted(12 * time.Minute)(c)
			c.Record = append(c.Record, result(9, 21*time.Minute, "cdiID", "dra.voip/block=b1"))
		}, want: "fail"},
		{name: "dra-voip-node deleted by Pod GC, out-of-service", change: func(c *Cut) {
			evicted(12 * time.Minute)(c)
			c.NodePods[1].Object.Status.Conditions[0].Reason = "DeletionByPodGC"
		}, want: "void"},
		{name: "another Pod deleted on worker-a, out-of-service", change: func(c *Cut) {
			evicted(12 * time.Minute)(c)
			for i := range c.NodePods {
				c.NodePods[i].Object.Labels = map[string]string{"app.kubernetes.io/name": "voip-controller"}
			}
		}, want: "void"},
		{name: "dra-voip-node deleted and no late Prepare, node-deleted", change: func(c *Cut) {
			evicted(12 * time.Minute)(c)
			c.Variant = "node-deleted"
		}, want: "void"},
		{name: "f02-target started in the window, cut", change: func(c *Cut) {
			late("cut")(c)
			c.Pods = append(c.Pods, target(21*time.Minute+15*time.Second))
		}, want: "fail"},
		{name: "first Prepare after the release of a cut that counted nothing, pod", change: func(c *Cut) {
			late("pod")(c)
			c.Injections = append(drop("cut-worker-a", 0), drop("cut-worker-a-in", 3)...)
		}, want: "void"},
		{name: "a grant in the window, pod", change: func(c *Cut) {
			late("pod")(c)
			c.Record = slices.Insert(c.Record, 2, result(9, 21*time.Minute, "cdiID", "dra.voip/block=b1"))
		}, want: "fail"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := cut(t)
			tt.change(&c)
			numbered(c.Record)
			got := DriverLayer("f02-driver-layer", c)
			noted := len(got.Reasons) == 1 && strings.Contains(string(got.Reasons[0]), tt.note)
			if tt.note == "" {
				noted = tt.want != "holds" || len(got.Reasons) == 0
			}
			if got.Result != tt.want || !noted {
				t.Errorf("DriverLayer() = %s %q, want %s %q", got.Result, got.Reasons, tt.want, tt.note)
			}
		})
	}
}

// seenFile is versions as a driver writes a watch file.
func seenFile[T any](t *testing.T, versions []Seen[T]) []byte {
	t.Helper()
	var b []byte
	for _, v := range versions {
		l, err := json.Marshal(map[string]any{"type": v.Type, "object": v.Object})
		if err != nil {
			t.Fatal(err)
		}
		b = fmt.Appendf(b, "%s %s\n", v.At.Format(time.RFC3339Nano), l)
	}
	return b
}

func TestSeen(t *testing.T) {
	pod := func(rv string) corev1.Pod {
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", UID: "u", ResourceVersion: rv}}
	}
	other := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "q", UID: "v", ResourceVersion: "3"}}
	for _, tt := range []struct {
		name string
		file string
		ok   bool
	}{
		{name: "in order", file: string(seenFile(t, []Seen[corev1.Pod]{got(0, pod("5")), got(0, other), got(time.Second, pod("7"))})), ok: true},
		{name: "an older version later", file: string(seenFile(t, []Seen[corev1.Pod]{got(0, pod("7")), got(time.Second, pod("5"))}))},
		{name: "no time", file: `{"type":"ADDED","object":{"metadata":{"name":"p"}}}` + "\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "w.json")
			if err := os.WriteFile(f, []byte(tt.file), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := seen[corev1.Pod](f)
			if (err == nil) != tt.ok {
				t.Fatalf("seen() = %d versions, %v; want ok %t", len(got), err, tt.ok)
			}
			if tt.ok && (len(got) != 3 || got[2].At != t0.Add(time.Second) || got[2].Object.ResourceVersion != "7") {
				t.Errorf("seen() = %+v, want three versions, the last 7 at %s", got, t0.Add(time.Second))
			}
		})
	}
}

func TestHeartbeats(t *testing.T) {
	f := filepath.Join(t.TempDir(), "serial.log")
	log := "[   12.5] audit: x\ng3-heartbeat 2026-12-18T10:09:00.5Z voip-relay=41,42 rtpengine=9\ng3-heartbeat 2026-12-18T10:09:02Z voip-relay= rtpengine=\n" +
		"[ 13.1] g3-heartbeat 2026-12-18T10:09:04Z voip-relay=error rtpengine=error\r\ng3-heartbeat 2026-12-18T10:09:06Z voip-relay=4[ 17.2] audit: y\n"
	if err := os.WriteFile(f, []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := heartbeats(f)
	want := []Beat{{At: t0.Add(9*time.Minute + 500*time.Millisecond), Relays: []string{"41", "42"}}, {At: t0.Add(9*time.Minute + 2*time.Second), Relays: []string{}},
		{At: t0.Add(9*time.Minute + 4*time.Second), Failed: true}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("heartbeats() = %+v, %v; want %+v", got, err, want)
	}
}

// writeCut writes c as F02's driver leaves its files in dir.
func writeCut(t *testing.T, dir string, c Cut) {
	t.Helper()
	file := func(name string, b []byte) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustJSON := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	file("variant", []byte(c.Variant+"\n"))
	file("injections/faults.json", mustJSON(c.Injections))
	var steps, serial, log []byte
	for name, at := range c.Steps {
		steps = fmt.Appendf(steps, "%s\t%d.%09d\n", name, at.Unix(), at.Nanosecond())
	}
	file("marks.tsv", steps)
	file("relay-a-before.json", mustJSON(c.RelayA))
	file("claim-before.json", mustJSON(c.Claim))
	file("control-claim.json", mustJSON(c.Control))
	file("target-claim.json", mustJSON(c.Target))
	file("events-after.json", mustJSON(corev1.EventList{Items: c.Events}))
	file("node-watch.json", seenFile(t, c.Nodes))
	file("pods-watch.json", seenFile(t, c.Pods))
	file("claims-watch.json", seenFile(t, c.Claims))
	file("slices-watch.json", seenFile(t, c.Slices))
	file("node-pods-watch.json", seenFile(t, c.NodePods))
	for _, b := range c.Beats {
		serial = fmt.Appendf(serial, "g3-heartbeat %s voip-relay=%s rtpengine=9\n", b.At.Format(time.RFC3339Nano), strings.Join(b.Relays, ","))
	}
	file("serial-worker-a.log", serial)
	if c.Connects != nil {
		var api []byte
		for _, a := range c.Connects {
			api = fmt.Appendf(api, "g3-api %s 10.78.0.10:6443 %d\n", a.At.Format(time.RFC3339Nano), a.Status)
		}
		file("api.txt", api)
	}
	for _, e := range c.Record {
		log = append(append(append(log, events.Prefix...), mustJSON(e)...), '\n')
	}
	file("node-after.log", log)
	if c.Whole {
		file("watch-whole", nil)
	}
}

func TestF02(t *testing.T) {
	for _, variant := range []string{"cut", "force-delete"} {
		c := cut(t)
		c.Variant = variant
		c.Claims = []Seen[resourceapi.ResourceClaim]{got(15*time.Minute, holding("cp"))}
		dir := t.TempDir()
		writeCut(t, dir, c)
		got, err := F02(dir)
		if err != nil {
			t.Fatal(err)
		}
		want := []g1.Observation{F02Precondition(c), SchedulerLayer("f02-scheduler-layer", c), DriverLayer("f02-driver-layer", c), WholeRecords("f02-records", c)}
		if variant == "cut" {
			want = slices.Insert(want, 2, AllocationKept(c))
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("F02() of a %s run = %+v, want %+v", variant, got, want)
		}
	}
}

// A watch that saw nothing voids what is judged from it, and hides no fail.
func TestF02EmptyWatch(t *testing.T) {
	taken := func(c *Cut) { c.Claims = append(c.Claims, got(15*time.Minute, holding("cp"))) }
	bound := func(c *Cut) {
		c.Pods = append(c.Pods, got(15*time.Minute, corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-n"}, Spec: corev1.PodSpec{NodeName: "worker-a"}}))
	}
	for _, tt := range []struct {
		name, file string
		change     func(*Cut)
		want       string // f02-scheduler-layer, f02-allocation-kept and f02-driver-layer
	}{
		{"every watch", "", func(*Cut) {}, "holds holds holds"},
		{"no claim", "claims-watch.json", func(*Cut) {}, "void void holds"},
		{"no Pod", "pods-watch.json", func(*Cut) {}, "void holds void"},
		{"no claim, a probe bound", "claims-watch.json", bound, "fail void holds"},
		{"no Pod, a claim has the block", "pods-watch.json", taken, "fail holds void"},
	} {
		c := cut(t)
		tt.change(&c)
		dir := t.TempDir()
		writeCut(t, dir, c)
		if tt.file != "" {
			if err := os.Truncate(filepath.Join(dir, tt.file), 0); err != nil {
				t.Fatal(err)
			}
		}
		obs, err := F02(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%s %s %s", obs[1].Result, obs[2].Result, obs[3].Result); got != tt.want {
			t.Errorf("%s: %s, want %s: %q", tt.name, got, tt.want, obs)
		}
	}
}

// F02's record begins with the processes that only the copy of the log has,
// and an event that was cut is not read.
func TestF02NodeRecord(t *testing.T) {
	line := func(process, kind string) string {
		e := event(t, 1, 0, kind, nil)
		e.Process = process
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		return events.Prefix + string(b) + "\n"
	}
	broken := line("a", "stop")[:40] + "\n"
	for _, tt := range []struct {
		name, stream, after, want string
		unread                    bool
	}{
		{"one container", line("a", "cas"), line("a", "cas") + line("a", "stop"), "a cas, a stop", false},
		{"a new container", line("a", "cas") + line("a", "stop"), line("b", "cas"), "a cas, a stop, b cas", false},
		{"the copy cut", line("a", "cas") + line("a", "stop")[:40], line("b", "cas"), "a cas, b cas", false},
		{"the log cut", "", line("b", "cas") + line("b", "stop")[:40], "b cas", false},
		{"the log's last newline missing", "", line("b", "cas") + strings.TrimSpace(line("b", "stop")), "b cas, b stop", false},
		{"no copy", "-", line("b", "cas"), "b cas", false},
		{"a broken line in the copy", line("a", "cas") + broken, line("b", "cas"), "a cas, b cas", true},
		{"a broken line in the log", "", line("b", "cas") + broken, "b cas", true},
	} {
		dir := t.TempDir()
		for name, log := range map[string]string{"node-stream.log": tt.stream, "node-after.log": tt.after} {
			if log == "-" {
				continue
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(log), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		record, unread, err := nodeRecord(dir)
		var got []string
		for _, e := range record {
			got = append(got, e.Process+" "+e.Kind)
		}
		if err != nil || (unread != nil) != tt.unread || strings.Join(got, ", ") != tt.want {
			t.Errorf("%s: nodeRecord() = %q, %v, %v; want %s, unread %t", tt.name, got, unread, err, tt.want, tt.unread)
		}
	}
}

// A run without a watch of dra-voip-node's Pods does not say that none is
// left.
func TestF02NoNodeWatch(t *testing.T) {
	c := cut(t)
	numbered(c.Record)
	c.NodePods = nil
	if _, lost := c.whole(t0.Add(5 * time.Minute)); !strings.Contains(lost, "no watch of dra-voip-node's Pods") {
		t.Errorf("whole() without the watch lost %q, want it to name the watch", lost)
	}
}

// worker-a held the file of the log of container c0ffee, which ended at
// 21m. The run shows that end only when the file was read later, is the
// one the log ends in, and ends with a whole line.
func TestF02Held(t *testing.T) {
	const log = `dravoip-event {"seq":1,"process":"a","kind":"start"}` + "\n"
	const path = "/var/log/pods/p/node/0.log (deleted)"
	at := func(d time.Duration) string { return t0.Add(d).Format(time.RFC3339Nano) }
	exit := func(id string) string {
		return fmt.Sprintf(`level=info msg="received container exit event container_id:\"%s\"  id:\"%s\"  pid:7  exited_at:{seconds:%d  nanos:5}"`+"\n", id, id, t0.Add(21*time.Minute).Unix())
	}
	for _, tt := range []struct{ name, stream, held, containerd, lacks string }{
		{"shown", log, "c0ffee " + at(22*time.Minute) + " " + path, exit("beef") + exit("c0ffee"), ""},
		{"shown, one space and a status", log, "c0ffee " + at(22*time.Minute) + " " + path,
			strings.ReplaceAll(strings.Replace(exit("c0ffee"), "pid:7", "pid:7  exit_status:137", 1), "  ", " "), ""},
		{"nothing noted", log, "", exit("c0ffee"), "does not say when"},
		{"no process then", log, "c0ffee " + at(22*time.Minute), exit("c0ffee"), "does not say when"},
		{"a broken time", log, "c0ffee 2026-12-18T10:2 " + path, exit("c0ffee"), "does not say when"},
		{"no end", log, "c0ffee " + at(22*time.Minute) + " " + path, "", "no end of container c0ffee"},
		{"another container's end", log, "c0ffee " + at(22*time.Minute) + " " + path, exit("beef"), "no end of container c0ffee"},
		{"read at the end's second", log, "c0ffee " + at(21*time.Minute) + " " + path, exit("c0ffee"), "not after its container ended"},
		{"another file", log, "c0ffee " + at(22*time.Minute) + " /var/log/pods/p/node/0.log.20261221-001500", exit("c0ffee"), "goes on in another file"},
		{"a broken line", log + `dravoip-event {"seq":` + "\n", "c0ffee " + at(22*time.Minute) + " " + path, exit("c0ffee"), "was not read whole"},
		{"cut", log + "dravoip-ev", "c0ffee " + at(22*time.Minute) + " " + path, exit("c0ffee"), "is cut"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, s := range map[string]string{"node-stream.log": tt.stream, "node-stream.txt": tt.held, "containerd-worker-a.log": tt.containerd} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			h, err := readHeld(dir)
			if err != nil || h.Process != "a" || (h.Lacks == "") != (tt.lacks == "") || !strings.Contains(h.Lacks, tt.lacks) {
				t.Errorf("readHeld() = %+v, %v; want process a lacking %q", h, err, tt.lacks)
			}
		})
	}
}

// containerd's own lines: 2.3.9 on the lab, 2.3.4 on a kind node, and
// 2.3.5 of a build that puts one space between the fields.
func TestF02ContainerEnd(t *testing.T) {
	const log = `time="2026-12-25T13:06:04.553801911Z" level=info msg="received container exit event container_id:\"f4ef2d495cce9915d5aeebb5745cd358ab7ce5ad20ad2e92bbdeb895b5c33b17\"  id:\"f4ef2d495cce9915d5aeebb5745cd358ab7ce5ad20ad2e92bbdeb895b5c33b17\"  pid:3178  exited_at:{seconds:1798203964  nanos:553030781}"
time="2026-12-25T13:06:04.657852156Z" level=info msg="received sandbox exit event container_id:\"cdbb74704474553441b22ea8671b5e1a92b930385f0eec67c056dbe207861170\"  id:\"cdbb74704474553441b22ea8671b5e1a92b930385f0eec67c056dbe207861170\"  exit_status:137  exited_at:{seconds:1798203964  nanos:657208650}" monitor_name=podsandbox
time="2026-12-25T13:06:04.724380843Z" level=info msg="received sandbox container exit event sandbox_id:\"cdbb74704474553441b22ea8671b5e1a92b930385f0eec67c056dbe207861170\"  exit_status:137  exited_at:{seconds:1798203964  nanos:657208650}" monitor_name=criService
time="2026-12-25T14:06:47.332270619Z" level=info msg="received container exit event container_id:\"0f8a8b5369eac8808589c2277479bb8bf29910a0d0c184a72edc860082734852\"  id:\"0f8a8b5369eac8808589c2277479bb8bf29910a0d0c184a72edc860082734852\"  pid:2866689  exit_status:143  exited_at:{seconds:1798207607  nanos:331966735}"
time="2026-12-25T17:41:48.329852504+08:00" level=info msg="received container exit event container_id:\"c4180843d4b8a84cac979aa804a1aad077c692462f703a5d06de829ed5058714\" id:\"c4180843d4b8a84cac979aa804a1aad077c692462f703a5d06de829ed5058714\" pid:3245640 exit_status:255 exited_at:{seconds:1798191708 nanos:329464706}"
`
	for id, want := range map[string]time.Time{
		"f4ef2d495cce9915d5aeebb5745cd358ab7ce5ad20ad2e92bbdeb895b5c33b17": time.Unix(1798203964, 553030781), // lab
		"cdbb74704474553441b22ea8671b5e1a92b930385f0eec67c056dbe207861170": {},                               // a sandbox there
		"0f8a8b5369eac8808589c2277479bb8bf29910a0d0c184a72edc860082734852": time.Unix(1798207607, 331966735), // kind
		"c4180843d4b8a84cac979aa804a1aad077c692462f703a5d06de829ed5058714": time.Unix(1798191708, 329464706), // one space
	} {
		if got := containerEnd(log, id); !got.Equal(want) {
			t.Errorf("containerEnd() of %s = %s, want %s", id, got, want)
		}
	}
}

// A broken event in dra-voip-node's log does not hide what the Pod watch
// and the events before it show.
func TestF02BrokenEvent(t *testing.T) {
	c := cut(t)
	bound := c.RelayA
	bound.Name, bound.UID, bound.Spec.NodeName = "relay-n", "pn", "worker-b"
	c.Pods = append(c.Pods, got(15*time.Minute, bound))
	dir := t.TempDir()
	writeCut(t, dir, c)
	log, err := os.ReadFile(filepath.Join(dir, "node-after.log"))
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "node-after.log"), append(log, "dravoip-event {\n"...), 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	obs, err := F02(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := obs[1]; got.Kind != "f02-scheduler-layer" || got.Result != "fail" {
		t.Errorf("a probe bound in the cut, then a broken event: %+v, want f02-scheduler-layer to fail", got)
	}
}

// An empty node-after.log is torn as one whose last line was cut is.
func TestF02Torn(t *testing.T) {
	for log, want := range map[string]bool{"": true, "a line\n": false, "a line\ncut": true} {
		dir := t.TempDir()
		writeCut(t, dir, cut(t))
		if err := os.WriteFile(filepath.Join(dir, "node-after.log"), []byte(log), 0o644); err != nil {
			t.Fatal(err)
		}
		if c, err := readCut(dir); err != nil || c.Torn != want {
			t.Errorf("readCut() with node-after.log %q has Torn %v, %v; want %v", log, c.Torn, err, want)
		}
	}
}

// A run without the heartbeats' file still fails for a block published
// without a taint.
func TestF02NoHeartbeatFile(t *testing.T) {
	c := cut(t)
	c.Slices = append(c.Slices, published(15*time.Minute))
	dir := t.TempDir()
	writeCut(t, dir, c)
	if err := os.Remove(filepath.Join(dir, "serial-worker-a.log")); err != nil {
		t.Fatal(err)
	}
	got, err := F02(dir)
	if err != nil {
		t.Fatal(err)
	}
	if o := got[1]; o.Kind != "f02-scheduler-layer" || o.Result != "fail" || !strings.Contains(fmt.Sprint(o.Reasons), "no heartbeat before ") {
		t.Errorf("F02() = %+v, want a failed f02-scheduler-layer that also names the heartbeats", got)
	}
}

// A lab run that broke a rule fails whatever its records lack, and one
// that did not is INVALID when a watch stopped or the probes are missing.
func TestF02ReadsRecords(t *testing.T) {
	whole := func(api []byte) []byte { return api }
	for _, tt := range []struct {
		name         string
		stop         func(*Cut)              // cuts what the watches saw
		edit         func(api []byte) []byte // nil removes api.txt
		sound, broke runjson.VerdictValue
	}{
		{name: "whole", edit: whole, sound: "PASS", broke: "FAIL"},
		{name: "the watches stopped at the end", stop: func(*Cut) {}, edit: whole, sound: "INVALID", broke: "FAIL"},
		{name: "the other watches stopped before the freeze", stop: func(c *Cut) { c.Nodes, c.Pods, c.Slices = nil, nil, nil }, edit: whole, sound: "INVALID", broke: "FAIL"},
		{name: "two broken lines first", edit: func(api []byte) []byte {
			return append([]byte("g3-api 2026-12-18T10:09:00Z 10.78.0.10:6443\ng3-api yesterday 10.78.0.10:6443 0\n"), api...)
		}, sound: "PASS", broke: "FAIL"},
		{name: "a broken line in the cut", edit: func(api []byte) []byte {
			at := []byte(t0.Add(15*time.Minute).Format(time.RFC3339Nano) + " ")
			return bytes.Replace(api, at, append([]byte("[ 12.3] "), at...), 1)
		}, sound: "PASS", broke: "FAIL"},
		{name: "last line cut", edit: func(api []byte) []byte { return api[:len(api)-30] }, sound: "PASS", broke: "FAIL"},
		{name: "every line broken", edit: func(api []byte) []byte { return bytes.ReplaceAll(api, []byte("Z "), []byte(" ")) }, sound: "INVALID", broke: "FAIL"},
		{name: "empty", edit: func([]byte) []byte { return []byte{} }, sound: "INVALID", broke: "FAIL"},
		{name: "missing", sound: "INVALID", broke: "FAIL"},
	} {
		for _, want := range []runjson.VerdictValue{tt.sound, tt.broke} {
			t.Run(fmt.Sprintf("%s, %s", tt.name, want), func(t *testing.T) {
				c := cut(t)
				labRun(&c, 10*time.Minute, 20*time.Minute)
				if tt.stop != nil {
					c.Whole = false
					tt.stop(&c)
				}
				if want == "FAIL" {
					c.Claims = append(c.Claims, got(15*time.Minute, holding("cp")))
				}
				dir := t.TempDir()
				writeCut(t, dir, c)
				file := filepath.Join(dir, "api.txt")
				api, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if tt.edit == nil {
					err = os.Remove(file)
				} else {
					err = os.WriteFile(file, tt.edit(api), 0o644)
				}
				if err != nil {
					t.Fatal(err)
				}
				var r g1.VariantRun
				if err := r.JudgeFiles("F02", dir, t.TempDir(), F02); err != nil {
					t.Fatal(err)
				}
				void := slices.ContainsFunc(r.Observations, func(o g1.Observation) bool { return o.Kind == "f02-records" && o.Result == "void" })
				if r.Verdict.Value != want || void != (tt.sound == "INVALID") {
					t.Errorf("verdict %+v with %+v, want %s, and f02-records void only when they are not whole", r.Verdict, r.Observations, want)
				}
			})
		}
	}
}

func TestF02MissingFile(t *testing.T) {
	dir := t.TempDir()
	writeCut(t, dir, cut(t))
	if err := os.Remove(filepath.Join(dir, "target-claim.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := F02(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("F02() of a run without target-claim.json = %v, want %v", err, fs.ErrNotExist)
	}
}

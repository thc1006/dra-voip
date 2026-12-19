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
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// heldRun returns a run of M17's first variant that holds: port 20001 of
// b1 held from second 10, relay-m17's Pod created at 20 and Pending, and
// its Prepare refused for the socket.
func heldRun() Held {
	pending := corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "m1", CreationTimestamp: metav1.NewTime(time.Unix(20, 0))},
		Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}}}
	r := numbered("block-state", `{"block":"b1","from":"Starting","to":"Available"}`,
		"prepare-result", `{"claim":"c1","error":"relayBackend of b1: socket 127.0.0.1:20001 is bound","retry":false}`)
	holder := Process{PID: 70, Ticks: 700, Comm: "perl"}
	return Held{Holder: [2]Process{holder, holder}, Alive: [2]bool{true, true}, HeldAt: time.Unix(10, 0), Port: 20001, Block: "b1",
		Pods: []corev1.Pod{pending, pending}, Events: []corev1.Event{{Reason: "FailedPrepareDynamicResources"}},
		Claim: secondStart().Claim, Record: r, Mark: r[0]}
}

func TestHeld(t *testing.T) {
	add := func(h *Held, kind, data string) {
		h.Record = append(h.Record, events.Event{Seq: uint64(len(h.Record) + 1), Kind: kind, Data: json.RawMessage(data)})
	}
	for _, tc := range []struct {
		name                      string
		change                    func(*Held)
		setup, notReady, samePort runjson.JudgmentResult
	}{
		{"as it should", func(*Held) {}, "holds", "holds", "holds"},
		{"holder replaced", func(h *Held) { h.Holder[1].Ticks = 900 }, "void", "holds", "holds"},
		{"holder gone", func(h *Held) { h.Alive[1] = false }, "void", "holds", "holds"},
		{"held after the Pod was created", func(h *Held) { h.HeldAt = time.Unix(21, 0) }, "void", "holds", "holds"},
		{"held in the Pod's second", func(h *Held) { h.HeldAt = time.Unix(20, 500) }, "holds", "holds", "holds"},
		{"no FailedPrepareDynamicResources", func(h *Held) { h.Events = nil }, "void", "holds", "holds"},
		{"an event of another reason", func(h *Held) { h.Events = []corev1.Event{{Reason: "Scheduled"}} }, "void", "holds", "holds"},
		{"refused for another claim", func(h *Held) {
			h.Record = h.Record[:1]
			add(h, "prepare-result", `{"claim":"c2","error":"relayBackend of b1: socket 127.0.0.1:20001 is bound"}`)
		}, "void", "holds", "holds"},
		{"refused for another port", func(h *Held) {
			h.Record = h.Record[:1]
			add(h, "prepare-result", `{"claim":"c1","error":"relayBackend of b1: socket 127.0.0.1:20003 is bound"}`)
		}, "void", "holds", "holds"},
		{"record with a gap", func(h *Held) { h.Record = h.Record[1:] }, "void", "holds", "void"},
		{"claim on another block", func(h *Held) { h.Claim.Status.Allocation.Devices.Results[0].Device = "b0" }, "void", "holds", "fail"},
		{"Pod Ready", func(h *Held) { h.Pods[1].Status.Conditions[0].Status = corev1.ConditionTrue }, "holds", "fail", "holds"},
		{"ready to start containers", func(h *Held) {
			h.Pods[1].Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReadyToStartContainers, Status: corev1.ConditionTrue}}
		}, "holds", "fail", "holds"},
		{"relay container started", func(h *Held) {
			h.Pods[1].Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", ContainerID: "containerd://c9"}}
		}, "holds", "fail", "holds"},
		{"second Pod", func(h *Held) { h.Pods[1].UID = "m2" }, "holds", "fail", "holds"},
		{"no Pod seen", func(h *Held) { h.Pods = nil }, "void", "void", "holds"},
		{"Prepare worked later", func(h *Held) { add(h, "prepare-result", `{"claim":"c1","cdiID":"dra.voip/relay=c1"}`) }, "holds", "holds", "fail"},
		{"AuthorizeStart ran", func(h *Held) { add(h, "authorize-result", `{"claim":"c1","result":"OK"}`) }, "holds", "holds", "fail"},
		{"another claim authorized", func(h *Held) { add(h, "authorize-result", `{"claim":"c2","result":"OK"}`) }, "holds", "holds", "holds"},
	} {
		h := heldRun()
		tc.change(&h)
		for _, c := range []struct {
			got  func(Held) g1.Observation
			want runjson.JudgmentResult
		}{{HeldSetup, tc.setup}, {NotReady, tc.notReady}, {SamePort, tc.samePort}} {
			if o := c.got(h); o.Result != c.want {
				t.Errorf("%s: %s got %s %q, want %s", tc.name, o.Kind, o.Result, o.Reasons, c.want)
			}
		}
	}
}

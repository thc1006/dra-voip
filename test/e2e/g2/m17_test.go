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
	pending := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-m17", UID: "m1", CreationTimestamp: metav1.NewTime(time.Unix(20, 0))},
		Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}}}
	r := numbered("block-state", `{"block":"b1","from":"Starting","to":"Available"}`,
		"prepare-result", `{"claim":"c1","error":"relayBackend of b1: socket 127.0.0.1:20001 is bound","retry":false}`)
	holder := Process{PID: 70, Ticks: 700, Comm: "perl"}
	return Held{Holder: [2]Process{holder, holder}, Alive: [2]bool{true, true}, HeldAt: time.Unix(10, 0), Port: 20001, Block: "b1",
		Pods: []corev1.Pod{pending, pending}, Whole: true, Events: []corev1.Event{{Reason: "FailedPrepareDynamicResources"}},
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
		{"Pod scheduled", func(h *Held) {
			h.Pods[1].Status.Conditions = append(h.Pods[1].Status.Conditions, corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionTrue})
		}, "holds", "holds", "holds"},
		{"relay container started", func(h *Held) {
			h.Pods[1].Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", ContainerID: "containerd://c9"}}
		}, "holds", "fail", "holds"},
		{"second Pod", func(h *Held) { h.Pods[1].UID = "m2" }, "holds", "fail", "holds"},
		{"no Pod seen", func(h *Held) { h.Pods = nil }, "void", "void", "holds"},
		{"Pods watch broke", func(h *Held) { h.Whole = false }, "holds", "void", "holds"},
		{"Prepare worked later", func(h *Held) { add(h, "prepare-result", `{"claim":"c1","cdiID":"dra.voip/relay=c1"}`) }, "holds", "holds", "fail"},
		{"AuthorizeStart ran", func(h *Held) { add(h, "authorize-result", `{"claim":"c1","result":"OK"}`) }, "holds", "holds", "fail"},
		{"another claim authorized", func(h *Held) { add(h, "authorize-result", `{"claim":"c2","result":"OK"}`) }, "holds", "holds", "holds"},
	} {
		h := heldRun()
		tc.change(&h)
		for _, c := range []struct {
			got  func(string, Held) g1.Observation
			want runjson.JudgmentResult
		}{{HeldSetup, tc.setup}, {NotReady, tc.notReady}, {SamePort, tc.samePort}} {
			if o := c.got("m17-x", h); o.Result != c.want {
				t.Errorf("%s: %s got %s %q, want %s", tc.name, o.Kind, o.Result, o.Reasons, c.want)
			}
		}
	}
}

// heldFiles returns the files m17.sh leaves for h.
func heldFiles(t *testing.T, h Held) map[string]any {
	t.Helper()
	other := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", UID: "p1"}}
	files := map[string]any{"holder-alive.txt": fmt.Sprintln(h.Alive[1]), "events-relay-m17.json": corev1.EventList{Items: h.Events},
		"holder.json": map[string]any{"pid": h.Holder[0].PID, "startTicks": h.Holder[0].Ticks, "comm": "perl", "mode": "listen",
			"port": h.Port, "block": h.Block, "at": h.HeldAt.UnixNano()},
		"claim-relay-m17.json": h.Claim, "mark.json": h.Mark, "node-end.log": logFile(t, h.Record),
		"watch-pods-voip-ns1.json": watchFile(t, append([]corev1.Pod{other}, h.Pods...))}
	if h.Whole {
		files["watch-pods-voip-ns1.whole"] = ""
	}
	return files
}

// A record with a gap voids the setup for the gap itself, not only for
// the refused Prepare that the gap hides.
func TestHeldSetupGap(t *testing.T) {
	h := heldRun()
	h.Record = h.Record[1:]
	o := HeldSetup("m17-x", h)
	if !slices.ContainsFunc(o.Reasons, func(r runjson.Reason) bool { return strings.Contains(string(r), "record has a gap") }) {
		t.Errorf("HeldSetup %s %q, want a void for the gap", o.Result, o.Reasons)
	}
}

func TestM17(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Held)
		want   []runjson.JudgmentResult
	}{
		{"as it should", func(*Held) {}, []runjson.JudgmentResult{"holds", "holds", "holds"}},
		{"holder gone at the end", func(h *Held) { h.Alive[1] = false }, []runjson.JudgmentResult{"void", "holds", "holds"}},
		{"relay-m17 started", func(h *Held) {
			h.Pods[1].Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", ContainerID: "containerd://c9"}}
		}, []runjson.JudgmentResult{"holds", "fail", "holds"}},
		{"Pods watch broke", func(h *Held) { h.Whole = false }, []runjson.JudgmentResult{"holds", "void", "holds"}},
	} {
		h := heldRun()
		tc.change(&h)
		obs, err := M17(writeFiles(t, heldFiles(t, h)))
		if err != nil {
			t.Fatalf("%s: M17() = %v", tc.name, err)
		}
		var got []runjson.JudgmentResult
		for _, o := range obs {
			got = append(got, o.Result)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: M17() = %v %v, want %v", tc.name, got, obs, tc.want)
		}
	}
}

// NG04 is M17 under NG04's kinds.
func TestNG04(t *testing.T) {
	obs, err := NG04(writeFiles(t, heldFiles(t, heldRun())))
	if err != nil {
		t.Fatalf("NG04() = %v", err)
	}
	var got []string
	for _, o := range obs {
		got = append(got, o.Kind[strings.LastIndex(o.Kind, "/")+1:]+" "+string(o.Result))
	}
	if want := []string{"ng04-precondition holds", "ng04-not-ready holds", "ng04-same-port holds"}; !slices.Equal(got, want) {
		t.Errorf("NG04() = %v, want %v", got, want)
	}
}

// A run with a file missing has nothing to judge, which voids it.
func TestM17MissingFile(t *testing.T) {
	files := heldFiles(t, heldRun())
	delete(files, "holder-alive.txt")
	if _, err := M17(writeFiles(t, files)); err == nil || !strings.Contains(err.Error(), "holder-alive.txt") {
		t.Errorf("M17() without holder-alive.txt = %v, want an error naming it", err)
	}
}

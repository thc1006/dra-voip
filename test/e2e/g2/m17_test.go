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
	"errors"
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
		Claim: secondStart().Claim, Record: r, Mark: r[0], Looked: time.Unix(0, 1)}
}

func TestHeld(t *testing.T) {
	add := func(h *Held, kind, data string) {
		h.Record = append(h.Record, events.Event{Seq: uint64(len(h.Record) + 1), Kind: kind, Data: json.RawMessage(data)})
	}
	for _, tc := range []struct {
		name                               string
		change                             func(*Held)
		setup, refused, notReady, samePort runjson.JudgmentResult
	}{
		{"as it should", func(*Held) {}, "holds", "holds", "holds", "holds"},
		{"holder replaced", func(h *Held) { h.Holder[1].Ticks = 900 }, "void", "holds", "holds", "holds"},
		{"holder gone", func(h *Held) { h.Alive[1] = false }, "void", "holds", "holds", "holds"},
		{"held after the Pod was created", func(h *Held) { h.HeldAt = time.Unix(21, 0) }, "void", "holds", "holds", "holds"},
		{"held in the Pod's second", func(h *Held) { h.HeldAt = time.Unix(20, 500) }, "holds", "holds", "holds", "holds"},
		{"no FailedPrepareDynamicResources", func(h *Held) { h.Events = nil }, "holds", "void", "holds", "holds"},
		{"an event of another reason", func(h *Held) { h.Events = []corev1.Event{{Reason: "Scheduled"}} }, "holds", "void", "holds", "holds"},
		{"refused for another claim", func(h *Held) {
			h.Record = h.Record[:1]
			add(h, "prepare-result", `{"claim":"c2","error":"relayBackend of b1: socket 127.0.0.1:20001 is bound"}`)
		}, "holds", "void", "holds", "holds"},
		{"refused for another port", func(h *Held) {
			h.Record = h.Record[:1]
			add(h, "prepare-result", `{"claim":"c1","error":"relayBackend of b1: socket 127.0.0.1:20003 is bound"}`)
		}, "holds", "void", "holds", "holds"},
		{"record with a gap", func(h *Held) { h.Record = h.Record[1:] }, "holds", "holds", "holds", "void"},
		{"record ends before the last look", func(h *Held) { h.Looked = time.Unix(0, 3) }, "holds", "holds", "holds", "void"},
		{"record ends at the last look", func(h *Held) { h.Looked = time.Unix(0, 2) }, "holds", "holds", "holds", "holds"},
		{"claim on another block", func(h *Held) { h.Claim.Status.Allocation.Devices.Results[0].Device = "b0" }, "holds", "holds", "holds", "fail"},
		{"Pod Ready", func(h *Held) { h.Pods[1].Status.Conditions[0].Status = corev1.ConditionTrue }, "holds", "holds", "fail", "holds"},
		{"ready to start containers", func(h *Held) {
			h.Pods[1].Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReadyToStartContainers, Status: corev1.ConditionTrue}}
		}, "holds", "holds", "fail", "holds"},
		{"Pod scheduled", func(h *Held) {
			h.Pods[1].Status.Conditions = append(h.Pods[1].Status.Conditions, corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionTrue})
		}, "holds", "holds", "holds", "holds"},
		{"relay container started", func(h *Held) {
			h.Pods[1].Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", ContainerID: "containerd://c9"}}
		}, "holds", "holds", "fail", "holds"},
		{"second Pod", func(h *Held) { h.Pods[1].UID = "m2" }, "holds", "holds", "fail", "holds"},
		{"no Pod seen", func(h *Held) { h.Pods = nil }, "holds", "holds", "void", "holds"},
		{"Pods watch broke", func(h *Held) { h.Whole = false }, "holds", "holds", "void", "holds"},
		{"Prepare worked on the held port", func(h *Held) {
			h.Events, h.Record = nil, h.Record[:1]
			add(h, "prepare-result", `{"claim":"c1","cdiID":"dra.voip/relay=c1"}`)
		}, "holds", "void", "holds", "fail"},
		{"Prepare worked once the holder was gone", func(h *Held) {
			h.Alive[1], h.Events, h.Record = false, nil, h.Record[:1]
			add(h, "prepare-result", `{"claim":"c1","cdiID":"dra.voip/relay=c1"}`)
		}, "void", "void", "holds", "fail"},
		{"Prepare worked and a record with a gap", func(h *Held) {
			add(h, "prepare-result", `{"claim":"c1","cdiID":"dra.voip/relay=c1"}`)
			h.Record = h.Record[1:]
		}, "holds", "holds", "holds", "fail"},
		{"claim without a block", func(h *Held) { h.Claim.Status.Allocation = nil }, "holds", "holds", "holds", "void"},
		{"no Prepare", func(h *Held) { h.Events, h.Record = nil, h.Record[:1] }, "holds", "void", "holds", "holds"},
		{"Prepare worked later", func(h *Held) { add(h, "prepare-result", `{"claim":"c1","cdiID":"dra.voip/relay=c1"}`) }, "holds", "holds", "holds", "fail"},
		{"AuthorizeStart ran", func(h *Held) { add(h, "authorize-result", `{"claim":"c1","result":"OK"}`) }, "holds", "holds", "holds", "fail"},
		{"another claim authorized", func(h *Held) { add(h, "authorize-result", `{"claim":"c2","result":"OK"}`) }, "holds", "holds", "holds", "holds"},
	} {
		h := heldRun()
		tc.change(&h)
		for _, c := range []struct {
			got  func(string, Held) g1.Observation
			want runjson.JudgmentResult
		}{{HeldSetup, tc.setup}, {PrepareRefused, tc.refused}, {NotReady, tc.notReady}, {SamePort, tc.samePort}} {
			if o := c.got("m17-x", h); o.Result != c.want {
				t.Errorf("%s: %s got %s %q, want %s", tc.name, o.Kind, o.Result, o.Reasons, c.want)
			}
		}
	}
}

// heldFiles returns the files m17.sh leaves for h.
func heldFiles(t *testing.T, h Held) map[string]any {
	t.Helper()
	log := logFile(t, h.Record)
	if h.Unread != nil {
		log += events.Prefix + "{\n"
	}
	other := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", UID: "p1"}}
	files := map[string]any{"holder-alive.txt": fmt.Sprintln(h.Alive[1]), "events-relay-m17.json": corev1.EventList{Items: h.Events},
		"holder.json": map[string]any{"pid": h.Holder[0].PID, "startTicks": h.Holder[0].Ticks, "comm": "perl", "mode": "listen",
			"port": h.Port, "block": h.Block, "at": h.HeldAt.UnixNano()},
		"claim-relay-m17.json": h.Claim, "mark.json": h.Mark, "node-end.log": log,
		"window.json":              map[string]int64{"end": h.Looked.UnixNano()},
		"watch-pods-voip-ns1.json": watchFile(t, append([]corev1.Pod{other}, h.Pods...))}
	if h.Whole {
		files["watch-pods-voip-ns1.whole"] = ""
	}
	return files
}

func TestM17(t *testing.T) {
	gone := func(h *Held) { h.Alive[1] = false }
	moved := func(h *Held) { h.Claim.Status.Allocation.Devices.Results[0].Device = "b0" }
	worked := func(h *Held) {
		h.Record = append(h.Record, events.Event{Seq: 3, Kind: "prepare-result", Data: json.RawMessage(`{"claim":"c1","cdiID":"dra.voip/relay=c1"}`)})
	}
	for _, tc := range []struct {
		name   string
		change func(*Held)
		want   string
	}{
		{"as it should", func(*Held) {}, "PASS"},
		{"holder gone at the end", gone, "INVALID"},
		{"relay-m17 started", func(h *Held) {
			h.Pods[1].Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", ContainerID: "containerd://c9"}}
		}, "FAIL"},
		{"Pods watch broke", func(h *Held) { h.Whole = false }, "INVALID"},
		{"no event", func(h *Held) { h.Events = nil }, "INVALID"},
		{"Prepare worked", worked, "FAIL"},
		{"Prepare worked, no event", func(h *Held) { worked(h); h.Events = nil }, "FAIL"},
		{"Prepare worked, record with a gap", func(h *Held) { worked(h); h.Record = h.Record[1:] }, "FAIL"},
		{"Ready, record with a gap", func(h *Held) {
			h.Pods[1].Status.Conditions[0].Status, h.Record = corev1.ConditionTrue, h.Record[1:]
		}, "FAIL"},
		{"Ready, no Prepare", func(h *Held) {
			h.Pods[1].Status.Conditions[0].Status, h.Record = corev1.ConditionTrue, h.Record[:1]
		}, "FAIL"},
		{"AuthorizeStart answered, no Prepare", func(h *Held) {
			h.Record = append(h.Record[:1], events.Event{Seq: 2, Kind: "authorize-result", Data: json.RawMessage(`{"claim":"c1","result":"OK"}`)})
		}, "FAIL"},
		{"no Prepare", func(h *Held) { h.Record = h.Record[:1] }, "INVALID"},
		{"a broken event after the refusal", func(h *Held) { h.Unread = errors.ErrUnsupported }, "INVALID"},
		{"a broken event after a Prepare that worked", func(h *Held) { worked(h); h.Unread = errors.ErrUnsupported }, "FAIL"},
		{"record ends before the last look", func(h *Held) { h.Looked = time.Unix(0, 3) }, "INVALID"},
		{"Prepare worked, record ends before the last look", func(h *Held) { worked(h); h.Looked = time.Unix(0, 3) }, "FAIL"},
		{"Prepare worked, holder gone", func(h *Held) { worked(h); gone(h) }, "INVALID"},
		{"claim on another block", moved, "FAIL"},
		{"claim on another block, holder gone", func(h *Held) { moved(h); gone(h) }, "FAIL"},
	} {
		h := heldRun()
		tc.change(&h)
		obs, err := M17(writeFiles(t, heldFiles(t, h)))
		if err != nil {
			t.Fatalf("%s: M17() = %v", tc.name, err)
		}
		r := g1.VariantRun{Observations: obs}
		if r.Judge(); string(r.Verdict.Value) != tc.want {
			t.Errorf("%s: verdict %s %q, want %s", tc.name, r.Verdict.Value, r.Verdict.Reasons, tc.want)
		}
	}
}

// Without the time of the driver's last look, m17-same-port is void, and
// what the other files show still fails the run.
func TestM17NoWindow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Held)
		want   string
	}{
		{"as it should", func(*Held) {}, "INVALID"},
		{"Ready", func(h *Held) { h.Pods[1].Status.Conditions[0].Status = corev1.ConditionTrue }, "FAIL"},
		{"Prepare worked", func(h *Held) {
			h.Record = append(h.Record, events.Event{Seq: 3, Kind: "prepare-result", Data: json.RawMessage(`{"claim":"c1","cdiID":"dra.voip/relay=c1"}`)})
		}, "FAIL"},
	} {
		for _, window := range []any{nil, "", `{"end": 17`, "{}"} {
			h := heldRun()
			tc.change(&h)
			files := heldFiles(t, h)
			if files["window.json"] = window; window == nil {
				delete(files, "window.json")
			}
			obs, err := M17(writeFiles(t, files))
			if err != nil {
				t.Fatalf("%s, window.json %v: M17() = %v", tc.name, window, err)
			}
			r := g1.VariantRun{Observations: obs}
			if r.Judge(); string(r.Verdict.Value) != tc.want || !strings.Contains(fmt.Sprint(obs), "last look at relay-m17: ") {
				t.Errorf("%s, window.json %v: verdict %s of %v, want %s and why the look has no time", tc.name, window, r.Verdict.Value, obs, tc.want)
			}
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
	if want := []string{"ng04-refused holds", "ng04-not-ready holds", "ng04-same-port holds", "ng04-precondition holds"}; !slices.Equal(got, want) {
		t.Errorf("NG04() = %v, want %v", got, want)
	}
}

// A file that is missing or cut voids the run, which names it. What the
// others show still fails it, unless whether the port was held is not known.
func TestM17MissingFile(t *testing.T) {
	ready := func(h *Held) { h.Pods[1].Status.Conditions[0].Status = corev1.ConditionTrue }
	worked := func(h *Held) {
		h.Record = append(h.Record, events.Event{Seq: 3, Kind: "prepare-result", Data: json.RawMessage(`{"claim":"c1","cdiID":"dra.voip/relay=c1"}`)})
	}
	moved := func(h *Held) { h.Claim.Status.Allocation.Devices.Results[0].Device = "b0" }
	for _, tc := range []struct {
		file   string
		change func(*Held) // shown by another file
		want   string
	}{
		{"holder.json", ready, "INVALID"},
		{"holder.json", moved, "INVALID"},
		{"holder-alive.txt", ready, "INVALID"},
		{"holder-alive.txt", moved, "FAIL"},
		{"events-relay-m17.json", ready, "FAIL"},
		{"claim-relay-m17.json", ready, "FAIL"},
		{"mark.json", worked, "FAIL"},
		{"watch-pods-voip-ns1.json", worked, "FAIL"},
		{"node-end.log", ready, "FAIL"},
	} {
		for _, cut := range []bool{false, true} {
			for i, change := range []func(*Held){func(*Held) {}, tc.change} {
				h := heldRun()
				change(&h)
				files := heldFiles(t, h)
				if delete(files, tc.file); cut && tc.file != "holder-alive.txt" {
					files[tc.file] = events.Prefix + "{\n"
				}
				obs, err := M17(writeFiles(t, files))
				if err != nil {
					t.Fatalf("M17() without %s: %v", tc.file, err)
				}
				r, want := g1.VariantRun{Observations: obs}, "INVALID"
				if i == 1 {
					want = tc.want
				}
				if r.Judge(); string(r.Verdict.Value) != want || want == "INVALID" && !strings.Contains(fmt.Sprint(obs), tc.file) {
					t.Errorf("without %s, cut %v, change %d: verdict %s of %v; want %s, and the file's name if void", tc.file, cut, i, r.Verdict.Value, obs, want)
				}
			}
		}
	}
}

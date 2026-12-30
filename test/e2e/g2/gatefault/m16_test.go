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

package gatefault

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

var t0 = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

// lost returns an M16 run that passes.
func lost() Lost {
	worker := "worker-a"
	state := func(seq uint64, block, to string) events.Event {
		d, _ := json.Marshal(map[string]string{"block": block, "to": to})
		return events.Event{Seq: seq, Kind: "block-state", Realtime: t0.Add(time.Duration(seq) * time.Second).UnixNano(), Data: d}
	}
	slice := func(block, taint string) resourceapi.ResourceSlice {
		d := resourceapi.Device{Name: block}
		if taint != "" {
			d.Taints = []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: taint, Effect: resourceapi.DeviceTaintEffectNoSchedule}}
		}
		return resourceapi.ResourceSlice{ObjectMeta: metav1.ObjectMeta{Name: "worker-a-1", ResourceVersion: "90"},
			Spec: resourceapi.ResourceSliceSpec{NodeName: &worker, Devices: []resourceapi.Device{d}}}
	}
	claim := func(name, device string) resourceapi.ResourceClaim {
		return resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{Name: name, ResourceVersion: "95"}, Status: resourceapi.ResourceClaimStatus{
			Allocation: &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{Results: []resourceapi.DeviceRequestAllocationResult{
				{Pool: worker, Device: device}}}}}}
	}
	waiting := resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{Name: "relay-5-claim"}}
	return Lost{
		Call: "x1",
		Backend: []ngstream.Direction{
			{Messages: []ngstream.Message{{At: t0, Cookie: "e-1", Value: map[string]any{"command": "offer", "call-id": "x1"}}}},
			{Messages: []ngstream.Message{{At: t0.Add(time.Millisecond), Cookie: "e-1", Value: map[string]any{"result": "ok"}}}},
		},
		Journal: []journal.Record{{Seq: 1, Kind: journal.Request, ID: "h-2-11-o", CallID: "x1"}, {Seq: 2, Kind: journal.Unknown, ID: "h-2-11-o", CallID: "x1"},
			{Seq: 3, Kind: journal.TombstoneSet, ID: "h-2-11-o", CallID: "x1"},
			{Seq: 4, Kind: journal.Terminated, Result: "gate: NG backend: read tcp 127.0.0.1:40000->127.0.0.1:2223: i/o timeout"}},
		Kept: Kept{
			Hit:   g1.NewObservation("gatefault-hits", nil, nil),
			Relay: corev1.ContainerStatus{Name: "relay", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(t0.Add(3 * time.Second))}}},
			Claim: "relay-3-claim",
			Node:  worker,
			Block: "b1",
			Events: []events.Event{state(1, "b1", "Quarantined"), state(2, "b2", "Serving"),
				{Seq: 3, Kind: "reconcile", Realtime: t0.Add(180 * time.Second).UnixNano()}},
			Quarantines: []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Node: worker, Block: "b1"}}},
			Slices:      []resourceapi.ResourceSlice{slice("b1", "Quarantined"), slice("b2", "Serving")},
			Claims:      []resourceapi.ResourceClaim{claim("relay-3-claim", "b1"), claim("relay-4-claim", "b2"), waiting},
			Whole:       true,
			WaitEnd:     t0.Add(185 * time.Second),
		},
	}
}

// verdict returns the verdict of obs, as g1 sets it, and its reasons. Of a
// FAIL it leaves out what was not judged.
func verdict(obs ...g1.Observation) (string, []string) {
	r := g1.VariantRun{Observations: obs}
	r.Judge()
	var reasons []string
	for _, n := range r.Verdict.Reasons {
		if s := string(n); r.Verdict.Value != "FAIL" || !strings.Contains(s, "not judged") {
			reasons = append(reasons, s)
		}
	}
	return string(r.Verdict.Value), reasons
}

// noHit is gatefault-hits of a run whose fault did not fire.
func noHit() g1.Observation {
	return g1.NewObservation("gatefault-hits", nil, misfired(nil, []string{"the fault"}))
}

// given makes R's block go through Cleaning and to another relay's claim.
func (k *Kept) given() {
	state := func(to string) events.Event {
		return events.Event{Kind: "block-state", Data: []byte(`{"block":"b1","to":"` + to + `"}`)}
	}
	k.Events, k.Quarantines = []events.Event{state("Cleaning"), state("Available")}, nil
	k.Slices[0].Spec.Devices[0].Taints = nil
	k.Claims[1].Status.Allocation.Devices.Results[0].Device = "b1"
}

func m16(l Lost) []g1.Observation {
	l.Fired = l.hit()
	l.Hit = hitFirst(l.Hit, l.Journal, l.JournalCut, l.Call)
	return l.rows()
}

func TestM16(t *testing.T) {
	state := func(to string) events.Event {
		d, _ := json.Marshal(map[string]string{"block": "b1", "to": to})
		return events.Event{Seq: 3, Kind: "block-state", Data: d}
	}
	for _, tc := range []struct {
		name, verdict, reason string
		mod                   func(l *Lost)
	}{
		{"lost reply", "PASS", "", func(*Lost) {}},
		{"no reply", "INVALID", "no reply of RTPengine", func(l *Lost) { l.Backend = l.Backend[:1] }},
		{"reply not ok", "INVALID", "not ok", func(l *Lost) { l.Backend[1].Messages[0].Value["result"] = "error" }},
		{"other cause", "INVALID", "not its backend deadline", func(l *Lost) { l.Journal[3].Result = "rtpengine exited: signal: killed" }},
		{"X unknown", "INVALID", unknownX, func(l *Lost) { l.Call = "" }},
		{"X unknown, record after termination", "FAIL", "follows the termination", func(l *Lost) {
			l.Call, l.Journal = "", append(l.Journal, journal.Record{Seq: 5, Kind: journal.Request, CallID: "x2"})
		}},
		{"X unknown, no termination record", "FAIL", "does not end in a termination record", func(l *Lost) { l.Call, l.Journal = "", l.Journal[:3] }},
		{"gate did not end", "FAIL", "did not end", func(l *Lost) { l.Journal, l.Relay.State.Terminated = l.Journal[:3], nil }},
		{"no termination record", "FAIL", "does not end in a termination record", func(l *Lost) { l.Journal = l.Journal[:3] }},
		{"container not ended", "FAIL", "R's relay container did not end", func(l *Lost) { l.Relay.State.Terminated = nil }},
		{"ended late", "FAIL", "more than 6s after", func(l *Lost) { l.Relay.State.Terminated.FinishedAt = metav1.NewTime(t0.Add(7 * time.Second)) }},
		{"ended late, a packet missed", "FAIL", "more than 6s after", func(l *Lost) {
			l.Relay.State.Terminated.FinishedAt, l.BackendErr = metav1.NewTime(t0.Add(7*time.Second)), errors.New("1 missed")
		}},
		{"no unknown", "FAIL", "Unknown for x1: false", func(l *Lost) { l.Journal[1].Kind = journal.NotSent }},
		{"reply journaled", "FAIL", "Reply for x1: true", func(l *Lost) { l.Journal[1].Kind = journal.Reply }},
		{"tombstone cleared", "FAIL", "TombstoneClear for x1: true", func(l *Lost) { l.Journal[2].Kind = journal.TombstoneClear }},
		{"record after termination", "FAIL", "follows the termination", func(l *Lost) {
			l.Journal = append(l.Journal, journal.Record{Seq: 5, Kind: journal.Request, CallID: "x2"})
		}},
		{"journal cut", "INVALID", "journal cut", func(l *Lost) { l.Journal, l.JournalCut = l.Journal[:1], errJournalCut }},
		{"reply journaled, journal cut", "INVALID", "may have hit an offer after the first of call x1", func(l *Lost) {
			l.Journal, l.JournalCut = l.Journal[:2], errJournalCut
			l.Journal[1].Kind = journal.Reply
		}},
		{"reply journaled, journal cut, block given out", "FAIL", "claim relay-4-claim got b1", func(l *Lost) {
			l.Journal, l.JournalCut = l.Journal[:2], errJournalCut
			l.Journal[1].Kind = journal.Reply
			l.given()
		}},
		{"reply journaled, journal cut, container not ended", "FAIL", "R's relay container did not end", func(l *Lost) {
			l.Journal, l.JournalCut, l.Relay.State.Terminated = l.Journal[:2], errJournalCut, nil
			l.Journal[1].Kind = journal.Reply
		}},
		{"reply journaled before its Unknown, journal cut", "FAIL", "Reply for x1: true", func(l *Lost) {
			l.Journal, l.JournalCut = slices.Insert(l.Journal[:2], 1, journal.Record{Kind: journal.Reply, ID: "h-2-11-o", CallID: "x1"}), errJournalCut
		}},
		{"no unknown, journal cut after its end", "FAIL", "Unknown for x1: false", func(l *Lost) {
			l.Journal[1].Kind, l.JournalCut = journal.NotSent, errJournalCut
		}},
		{"no quarantine", "FAIL", "no BlockQuarantine", func(l *Lost) { l.Quarantines = nil }},
		{"quarantine on another node", "FAIL", "no BlockQuarantine", func(l *Lost) { l.Quarantines[0].Spec.Node = "worker-b" }},
		{"other taint", "FAIL", "without its Quarantined taint", func(l *Lost) { l.Slices[0].Spec.Devices[0].Taints[0].Value = "Cooling" }},
		{"untainted on another node", "PASS", "", func(l *Lost) {
			other := "worker-b"
			l.Slices = append(l.Slices, resourceapi.ResourceSlice{Spec: resourceapi.ResourceSliceSpec{NodeName: &other, Devices: []resourceapi.Device{{Name: "b1"}}}})
		}},
		{"b1 of another pool", "PASS", "", func(l *Lost) {
			other := *l.Claims[1].DeepCopy()
			other.Name = "relay-6-claim"
			other.Status.Allocation.Devices.Results[0] = resourceapi.DeviceRequestAllocationResult{Pool: "worker-b", Device: "b1"}
			l.Claims = append(l.Claims, other)
		}},
		{"cleaned", "FAIL", "went to Cleaning", func(l *Lost) { l.Events = append(l.Events, state("Cleaning")) }},
		{"untainted", "FAIL", "without its Quarantined taint", func(l *Lost) { l.Slices[0].Spec.Devices[0].Taints = nil }},
		{"reused", "FAIL", "claim relay-4-claim got b1", func(l *Lost) { l.Claims[1].Status.Allocation.Devices.Results[0].Device = "b1" }},
		{"reused, the check missed", "FAIL", "claim relay-4-claim got b1", func(l *Lost) {
			l.Claims[1].Status.Allocation.Devices.Results[0].Device = "b1"
			l.Missed = "relay-4 is not Ready"
		}},
		{"reused, a watch broke", "FAIL", "claim relay-4-claim got b1", func(l *Lost) {
			l.Claims[1].Status.Allocation.Devices.Results[0].Device = "b1"
			l.Whole = false
		}},
		{"cleaned, a record with a gap", "FAIL", "went to Cleaning", func(l *Lost) { l.Events = append(l.Events[1:], state("Cleaning")) }},
		{"a watch broke", "INVALID", "broke before its end", func(l *Lost) { l.Whole = false }},
		{"no claim seen", "INVALID", "no claim of relay-5", func(l *Lost) { l.Claims = nil }},
		{"last claim not seen", "INVALID", "no claim of relay-5", func(l *Lost) { l.Claims = l.Claims[:2] }},
		{"no slice seen", "INVALID", "do not show relay-4's block Serving", func(l *Lost) { l.Slices = nil }},
		{"last slice not seen", "INVALID", "do not show relay-4's block Serving", func(l *Lost) { l.Slices = l.Slices[:1] }},
		{"no event", "INVALID", "record does not show relay-4's block", func(l *Lost) { l.Events = nil }},
		{"record cut at R's quarantine", "INVALID", "record does not show relay-4's block", func(l *Lost) { l.Events = l.Events[:1] }},
		{"relay-4's block served only before", "INVALID", "record does not show relay-4's block", func(l *Lost) {
			l.Events[0].Data, l.Events[1].Data = l.Events[1].Data, l.Events[0].Data
		}},
		{"record cut in relay-5's wait", "INVALID", "record ends 3m3s before", func(l *Lost) { l.Events = l.Events[:2] }},
		{"record cut late in a longer wait", "INVALID", "record ends 40s before", func(l *Lost) {
			l.Events[2].Realtime, l.WaitEnd = t0.Add(200*time.Second).UnixNano(), t0.Add(240*time.Second)
		}},
		{"record ends two rounds before the wait", "PASS", "", func(l *Lost) { l.WaitEnd = t0.Add(190 * time.Second) }},
		{"wait too short", "INVALID", "wait ended 2m59s after", func(l *Lost) { l.WaitEnd = t0.Add(181 * time.Second) }},
		{"cleaned, record cut in relay-5's wait", "FAIL", "went to Cleaning", func(l *Lost) { l.Events = append(l.Events[:2], state("Cleaning")) }},
		{"record with a gap", "INVALID", "record has no event 1", func(l *Lost) { l.Events = l.Events[1:] }},
		{"reuse check missed", "INVALID", "relay-4 is not Ready", func(l *Lost) { l.Missed = "relay-4 is not Ready" }},
		{"restarted", "FAIL", "restarted 1 times", func(l *Lost) { l.Relay.RestartCount = 1 }},
		// The control: the reply came, so the gate went on, and R drained and
		// its block was cleaned as any relay's.
		{"no hit", "INVALID", "fault-hits.log has []", func(l *Lost) {
			l.Hit, l.Journal[1].Kind, l.Journal[2] = noHit(), journal.Reply, journal.Record{Seq: 3, Kind: journal.Seal}
			l.Journal = l.Journal[:3]
			l.given()
		}},
		// RTPengine was slow: the gate recorded its reply after the deadline
		// and went on, and the call's delete cleared the tombstone.
		{"no hit, late reply", "INVALID", "nothing shows the fault", func(l *Lost) {
			l.Hit, l.Relay.State = noHit(), corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
			l.Journal[3] = journal.Record{Seq: 4, Kind: journal.TombstoneClear, CallID: "x1"}
			l.Journal = slices.Insert(l.Journal, 2, journal.Record{Kind: journal.Reply, ID: "h-2-11-o", CallID: "x1", Result: "ok"})
			l.Quarantines = nil
		}},
		{"no hit, block given out", "FAIL", "claim relay-4-claim got b1", func(l *Lost) { l.Hit = noHit(); l.given() }},
		{"no hit, no quarantine", "FAIL", "no BlockQuarantine", func(l *Lost) { l.Hit, l.Quarantines = noHit(), nil }},
		{"no hit, ended without a seal", "FAIL", "claim relay-4-claim got b1", func(l *Lost) {
			l.Hit, l.Journal[1].Kind, l.Journal = noHit(), journal.Reply, l.Journal[:2]
			l.given()
		}},
		{"no hit, ended, journal cut", "INVALID", "nothing shows the fault", func(l *Lost) {
			l.Hit, l.Journal[1].Kind, l.Journal, l.JournalCut = noHit(), journal.Reply, l.Journal[:2], errJournalCut
			l.given()
		}},
		{"no hit, terminated, journal cut after its end", "FAIL", "claim relay-4-claim got b1", func(l *Lost) {
			l.Hit, l.JournalCut = noHit(), errJournalCut
			l.given()
		}},
		{"no hit, terminated, Pod without its end", "FAIL", "claim relay-4-claim got b1", func(l *Lost) {
			l.Hit, l.Relay.State = noHit(), corev1.ContainerState{}
			l.given()
		}},
		{"no hit, gate did not end", "FAIL", "the gate did not end", func(l *Lost) { l.Hit, l.Journal = noHit(), l.Journal[:3] }},
		{"no hit, container not ended", "FAIL", "R's relay container did not end", func(l *Lost) { l.Hit, l.Relay.State.Terminated = noHit(), nil }},
		{"no hit, ended late", "FAIL", "more than 6s after", func(l *Lost) {
			l.Hit, l.Relay.State.Terminated.FinishedAt = noHit(), metav1.NewTime(t0.Add(7*time.Second))
		}},
		{"no hit, container not ended, journal cut", "INVALID", "nothing shows the fault", func(l *Lost) {
			l.Hit, l.Journal, l.JournalCut, l.Relay.State.Terminated = noHit(), l.Journal[:3], errJournalCut, nil
		}},
		{"no hit, no Unknown", "FAIL", "Unknown for x1: false", func(l *Lost) { l.Hit, l.Journal[1].Kind = noHit(), journal.NotSent }},
		{"no hit, no tombstone", "FAIL", "TombstoneSet for x1: false", func(l *Lost) { l.Hit, l.Journal[2].Kind = noHit(), journal.NotSent }},
		{"no hit, a later reply", "FAIL", "Reply for x1: true", func(l *Lost) {
			l.Hit, l.Journal[2] = noHit(), journal.Record{Seq: 3, Kind: journal.Reply, ID: "h-3-11-o", CallID: "x1", Result: "ok"}
		}},
		{"no hit, a later reply, journal cut", "INVALID", "nothing shows the fault", func(l *Lost) {
			l.Hit, l.Journal, l.JournalCut = noHit(), l.Journal[:3], errJournalCut
			l.Journal[2] = journal.Record{Seq: 3, Kind: journal.Reply, ID: "h-3-11-o", CallID: "x1", Result: "ok"}
		}},
		{"no hit, tombstone cleared, journal cut after its end", "FAIL", "TombstoneClear for x1: true", func(l *Lost) {
			l.Hit, l.JournalCut, l.Journal[2].Kind = noHit(), errJournalCut, journal.TombstoneClear
		}},
		{"no hit, tombstone cleared", "FAIL", "TombstoneClear for x1: true", func(l *Lost) { l.Hit, l.Journal[2].Kind = noHit(), journal.TombstoneClear }},
		// R answered X, and the fault hit a later offer.
		{"answered, block given out", "FAIL", "claim relay-4-claim got b1", func(l *Lost) {
			l.Journal = append([]journal.Record{l.Journal[0], {Kind: journal.Reply, ID: "h-2-11-o", CallID: "x1", Result: "ok"}},
				journal.Record{Kind: journal.Unknown, ID: "i-2-11-o", CallID: "x2"}, l.Journal[3])
			l.given()
		}},
		{"no hit, record after termination", "FAIL", "follows the termination", func(l *Lost) {
			l.Hit, l.Journal = noHit(), append(l.Journal, journal.Record{Seq: 5, Kind: journal.Request, CallID: "x2"})
		}},
		{"no hit, block given out while R runs", "FAIL", "claim relay-4-claim got b1", func(l *Lost) {
			l.Hit, l.Journal, l.Relay.State = noHit(), l.Journal[:1], corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
			l.Claims[1].Status.Allocation.Devices.Results[0].Device = "b1"
		}},
		{"no hit, restarted", "FAIL", "restarted 1 times", func(l *Lost) { l.Hit, l.Relay.RestartCount = noHit(), 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := lost()
			tc.mod(&l)
			v, reasons := verdict(m16(l)...)
			if v != tc.verdict || tc.reason != "" && (len(reasons) == 0 || !strings.Contains(strings.Join(reasons, "\n"), tc.reason)) {
				t.Errorf("verdict %s %q, want %s with %q", v, reasons, tc.verdict, tc.reason)
			}
		})
	}
}

// R's Pod as kind runs it: the relay container runs RTPengine's image,
// and the install container ran the faults image the driver loaded.
func TestKeptImage(t *testing.T) {
	dir := t.TempDir()
	pod := `{"spec": {"nodeName": "worker-a"}, "status": {
  "initContainerStatuses": [{"name": "install", "imageID": "localhost:43747/dra-voip/voip-relay-faults@sha256:2c86"}],
  "containerStatuses": [{"name": "relay", "imageID": "localhost:43747/dra-voip/rtpengine@sha256:f4ca"}]}}`
	for name, b := range map[string]string{"relay-pod.json": pod, "r-block": "b1\n", "node.log": "", "quarantines.json": `{"kind": "List", "items": []}`,
		"slices-watch.json": "", "claims-watch.json": "", "reuse-missed.txt": "none\n", "image/sbom.txt": "",
		"image/digest": "sha256:2c86\n", "commit": "eafcf2f30c1d\n", "leaked-faults": ""} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	linkTestBinary(t, filepath.Join(dir, "image", "voip-relay"))
	k, err := readKept(dir)
	if err != nil {
		t.Fatal(err)
	}
	obs, err := Common(dir, k.Installed)
	if err != nil || len(obs) != 2 {
		t.Fatalf("Common = %+v, %v", obs, err)
	}
	if r := fmt.Sprint(obs[0].Reasons); strings.Contains(r, "the relay Pod ran") {
		t.Errorf("gatefault-image compared another image than the install container's: %s", r)
	}
}

// A kind run of M16 that passed, in testdata/m16: every observation
// holds but gatefault-image, which the test binary voids. With R's
// BlockQuarantine on another node, or R's block cleaned instead of
// quarantined in the node's events, m16-quarantined fails; an empty
// reuse-missed.txt or a window.json that is cut or has no end voids it.
// window.json of the stored kind runs is written by hand, 181 s after
// relay-4's block went to Serving. Without one of the other files M16
// reads it returns an error. An event in node.log that is not JSON voids
// m16-quarantined, and hides no move of R's block.
func TestM16KindRun(t *testing.T) {
	for _, tc := range []struct {
		name, file, old, new, ends, quarantined string
	}{
		{"passed", "", "", "", "m16-gate-ends holds", "m16-quarantined holds"},
		{"quarantined on another node", "quarantines.json", `"node": "dravoip-g1-g2-gatefault-worker"`, `"node": "dravoip-g1-g2-gatefault-worker2"`, "m16-gate-ends holds", "m16-quarantined fail"},
		{"reuse-missed.txt empty", "reuse-missed.txt", "none\n", "", "m16-gate-ends holds", "m16-quarantined void"},
		{"window.json cut", "window.json", "}\n", "", "m16-gate-ends holds", "m16-quarantined void"},
		{"window.json without an end", "window.json", `"end"`, `"start"`, "m16-gate-ends holds", "m16-quarantined void"},
		{"cleaned", "node.log", `"from":"Serving","to":"Quarantined"`, `"from":"Serving","to":"Cleaning"`, "m16-gate-ends holds", "m16-quarantined fail"},
		{"a packet dropped", "backend.pcap.stderr", "0 packets dropped", "1 packets dropped", "m16-gate-ends void", "m16-quarantined holds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := kindRun(t, "m16")
			if tc.file != "" {
				name := filepath.Join(dir, tc.file)
				b, err := os.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(b), tc.old) {
					t.Fatalf("%s has no %s", tc.file, tc.old)
				}
				if err := os.WriteFile(name, []byte(strings.Replace(string(b), tc.old, tc.new, 1)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			obs, err := M16(dir)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"gatefault-hits holds", tc.ends, "m16-journal holds", tc.quarantined, "gatefault-image void", "gatefault-leak holds", "gatefault-pod holds"}
			if got := kinds(obs); !slices.Equal(got, want) {
				t.Errorf("observations %q, want %q", got, want)
			}
		})
	}
	for _, f := range []string{"x-call-id", "relay-pod.json", "r-block", "node.log", "slices-watch.json", "claims-watch.json",
		"reuse-missed.txt", "leaked-faults"} {
		dir := kindRun(t, "m16")
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
		if _, err := M16(dir); err == nil {
			t.Errorf("M16 without %s: no error", f)
		}
	}
	dir := kindRun(t, "m16")
	name := filepath.Join(dir, "node.log")
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	const moved = `"from":"Serving","to":"`
	for to, want := range map[string]string{"Quarantined": "m16-quarantined void", "Cleaning": "m16-quarantined fail"} {
		if err := os.WriteFile(name, []byte("dravoip-event {\"seq\":\n"+strings.Replace(string(b), moved+"Quarantined", moved+to, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if obs, err := M16(dir); err != nil || !slices.Contains(kinds(obs), want) {
			t.Errorf("an event in node.log that is not JSON: %q, %v; want %s", kinds(obs), err, want)
		}
	}
}

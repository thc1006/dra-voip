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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// numbered returns events of kind and data, numbered from 1, one a ns.
func numbered(kindData ...string) []events.Event {
	var out []events.Event
	for i := 0; i < len(kindData); i += 2 {
		out = append(out, events.Event{Seq: uint64(i/2 + 1), Realtime: int64(i/2 + 1), Kind: kindData[i], Data: json.RawMessage(kindData[i+1])})
	}
	return out
}

// slicePool returns a version of a slice of pool with device b1,
// tainted with state if not empty.
func slicePool(pool, version, state string) resourceapi.ResourceSlice {
	d := resourceapi.Device{Name: "b1"}
	if state != "" {
		d.Taints = []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: state, Effect: resourceapi.DeviceTaintEffectNoSchedule}}
	}
	return resourceapi.ResourceSlice{ObjectMeta: metav1.ObjectMeta{Name: "s1", ResourceVersion: version},
		Spec: resourceapi.ResourceSliceSpec{Pool: resourceapi.ResourcePool{Name: pool}, Devices: []resourceapi.Device{d}}}
}

// secondStart returns a second start of claim c1's relay on block b1
// that holds: its RTPengine killed, the new voip-relay refused, b1
// Quarantined and its slice tainted.
func secondStart() SecondStart {
	claim := resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{UID: "c1"}}
	claim.Status.Allocation = &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
		Results: []resourceapi.DeviceRequestAllocationResult{{Pool: "w1", Device: "b1"}}}}
	r := numbered("authorize-result", `{"claim":"c1","result":"OK","epoch":"e1"}`, "block-state", `{"block":"b1","from":"Starting","to":"Serving"}`,
		"block-state", `{"block":"b1","from":"Serving","to":"Quarantined"}`, "authorize-result", `{"claim":"c1","result":"AlreadyAuthorized"}`)
	r = append(r, events.Event{Seq: 5, Realtime: time.Unix(185, 0).UnixNano(), Kind: "reconcile"})
	return SecondStart{Claim: claim, Killed: Process{PID: 40, Ticks: 100, Comm: "rtpengine"},
		Samples: []Process{{PID: 30, Ticks: 90, Comm: "voip-relay"}, {PID: 40, Ticks: 100, Comm: "rtpengine"}, {PID: 50, Ticks: 300, Comm: "voip-relay"}},
		Record:  r, Mark: r[1],
		Epochs:      []v1alpha1.RelayEpoch{{Spec: v1alpha1.RelayEpochSpec{ClaimUID: "c1"}}, {Spec: v1alpha1.RelayEpochSpec{ClaimUID: "c2"}}},
		Quarantines: []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b1", Reason: "UnplannedEnd"}}},
		Slices:      []resourceapi.ResourceSlice{slicePool("w1", "1", ""), slicePool("w1", "2", "Quarantined"), slicePool("w1", "3", "Quarantined")},
		Whole:       true, SampledUntil: time.Unix(200, 0), WindowEnd: time.Unix(190, 0)}
}

func TestSecondStartAs(t *testing.T) {
	add := func(s *SecondStart, kind, data string) {
		s.Record = append(s.Record, events.Event{Seq: uint64(len(s.Record) + 1), Kind: kind, Data: json.RawMessage(data)})
	}
	for _, tc := range []struct {
		name   string
		change func(*SecondStart)
		want   runjson.JudgmentResult
	}{
		{"refused and quarantined", func(*SecondStart) {}, "holds"},
		{"no refusal", func(s *SecondStart) { s.Record = s.Record[:3] }, "void"},
		{"record with a gap", func(s *SecondStart) { s.Record = s.Record[1:] }, "void"},
		{"second start authorized", func(s *SecondStart) { add(s, "authorize-result", `{"claim":"c1","result":"OK","epoch":"e2"}`) }, "fail"},
		{"authorized and never refused", func(s *SecondStart) {
			s.Record = s.Record[:3]
			add(s, "authorize-result", `{"claim":"c1","result":"OK","epoch":"e2"}`)
		}, "fail"},
		{"another refusal", func(s *SecondStart) { add(s, "authorize-result", `{"claim":"c1","result":"SocketConflict"}`) }, "fail"},
		{"another refusal, first start seen by its RelayEpoch", func(s *SecondStart) {
			s.Record[0].Data, s.Record[3].Data = json.RawMessage(`{"claim":"c2"}`), json.RawMessage(`{"claim":"c1","result":"NotPrepared"}`)
		}, "fail"},
		{"another refusal, first start seen by its OK", func(s *SecondStart) {
			s.Epochs, s.Record[3].Data = nil, json.RawMessage(`{"claim":"c1","result":"NotPrepared"}`)
		}, "fail"},
		{"another refusal, first start seen by its rtpengine", func(s *SecondStart) {
			s.Epochs, s.Record[0].Data, s.Record[3].Data = nil, json.RawMessage(`{"claim":"c2"}`), json.RawMessage(`{"claim":"c1","result":"NotPrepared"}`)
		}, "fail"},
		{"another refusal, no first start seen", func(s *SecondStart) {
			s.Killed.Comm = "voip-relay"
			s.Epochs, s.Record[0].Data, s.Record[3].Data = nil, json.RawMessage(`{"claim":"c2"}`), json.RawMessage(`{"claim":"c1","result":"NotPrepared"}`)
		}, "void"},
		{"no RelayEpoch", func(s *SecondStart) { s.Epochs = s.Epochs[1:] }, "fail"},
		{"no RelayEpoch, first start seen by its rtpengine", func(s *SecondStart) {
			s.Epochs, s.Record[0].Data = s.Epochs[1:], json.RawMessage(`{"claim":"c2"}`)
		}, "fail"},
		{"no RelayEpoch, no first start seen", func(s *SecondStart) {
			s.Killed.Comm = "voip-relay"
			s.Epochs, s.Record[0].Data = s.Epochs[1:], json.RawMessage(`{"claim":"c2"}`)
		}, "void"},
		{"refused, then Unavailable and CallerRejected", func(s *SecondStart) {
			add(s, "authorize-result", `{"claim":"c1","result":"Unavailable"}`)
			add(s, "authorize-result", `{"claim":"c1","result":"CallerRejected"}`)
		}, "holds"},
		{"only Unavailable", func(s *SecondStart) { s.Record[3].Data = json.RawMessage(`{"claim":"c1","result":"Unavailable"}`) }, "void"},
		{"only CallerRejected", func(s *SecondStart) { s.Record[3].Data = json.RawMessage(`{"claim":"c1","result":"CallerRejected"}`) }, "void"},
		{"out of Quarantined", func(s *SecondStart) { add(s, "block-state", `{"block":"b1","from":"Quarantined","to":"Cleaning"}`) }, "fail"},
		{"never quarantined", func(s *SecondStart) { s.Record[2].Data = json.RawMessage(`{"block":"b0","to":"Quarantined"}`) }, "fail"},
		{"record ends before the BlockQuarantine", func(s *SecondStart) {
			s.Record, s.Quarantines[0].CreationTimestamp = s.Record[:2], metav1.NewTime(time.Unix(100, 0))
		}, "void"},
		{"record ends, no BlockQuarantine", func(s *SecondStart) { s.Record, s.Quarantines = s.Record[:2], nil }, "fail"},
		{"never quarantined, long after the BlockQuarantine", func(s *SecondStart) {
			s.Record[2].Data, s.Record[3].Realtime = json.RawMessage(`{"block":"b0","to":"Quarantined"}`), time.Unix(110, 0).UnixNano()
			s.Quarantines[0].CreationTimestamp = metav1.NewTime(time.Unix(100, 0))
		}, "fail"},
		{"no BlockQuarantine", func(s *SecondStart) { s.Quarantines[0].Spec.Reason = "ForeignSocket" }, "fail"},
		{"two RelayEpochs", func(s *SecondStart) { s.Epochs[1].Spec.ClaimUID = "c1" }, "fail"},
		{"RTPengine started again", func(s *SecondStart) { s.Samples = append(s.Samples, Process{PID: 60, Ticks: 310, Comm: "rtpengine"}) }, "fail"},
		{"another process killed", func(s *SecondStart) { s.Killed.Comm = "voip-relay" }, "void"},
		{"taint lost", func(s *SecondStart) { s.Slices = append(s.Slices, slicePool("w1", "4", "")) }, "fail"},
		{"never tainted", func(s *SecondStart) { s.Slices = s.Slices[:1] }, "fail"},
		{"another pool's device", func(s *SecondStart) { s.Slices = append(s.Slices, slicePool("w2", "4", "")) }, "holds"},
		{"no slice seen", func(s *SecondStart) { s.Slices = nil }, "void"},
		{"only another pool's slice seen", func(s *SecondStart) { s.Slices = []resourceapi.ResourceSlice{slicePool("w2", "1", "")} }, "void"},
		{"watch broke untainted", func(s *SecondStart) { s.Slices, s.Whole = s.Slices[:1], false }, "void"},
		{"watch broke after the taint", func(s *SecondStart) { s.Whole = false }, "void"},
		{"samples ended before the window", func(s *SecondStart) { s.SampledUntil = time.Unix(150, 0) }, "void"},
		{"record ended before the window", func(s *SecondStart) { s.Record = s.Record[:4] }, "void"},
		{"clock set back before the mark, refusal lost", func(s *SecondStart) {
			s.Record[0].Realtime = 1000
			s.Record = slices.Delete(s.Record, 3, 4)
		}, "void"},
		{"another claim authorized", func(s *SecondStart) { add(s, "authorize-result", `{"claim":"c2","result":"OK","epoch":"e9"}`) }, "holds"},
		{"another block leaves Quarantined", func(s *SecondStart) { add(s, "block-state", `{"block":"b0","from":"Quarantined","to":"Cleaning"}`) }, "holds"},
	} {
		s := secondStart()
		tc.change(&s)
		if o := SecondStartAs("k06-second-start", setup(), s); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

// setup returns how a second start that holds was set up.
func setup() Setup {
	binding := func(namespaces ...string) admissionv1.ValidatingAdmissionPolicyBinding {
		return admissionv1.ValidatingAdmissionPolicyBinding{Spec: admissionv1.ValidatingAdmissionPolicyBindingSpec{PolicyName: relayPods,
			MatchResources: &admissionv1.MatchResources{NamespaceSelector: &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
				{Key: "kubernetes.io/metadata.name", Operator: metav1.LabelSelectorOpIn, Values: namespaces}}}}}}
	}
	scratch := func(restarts int32) corev1.Pod {
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "scratch-1", UID: "p1"}, Status: corev1.PodStatus{
			Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "relay", RestartCount: restarts}}}}
	}
	relay2 := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-2", Generation: 1}, Spec: relayPodSpec()}
	return Setup{Before: binding("voip-ns1", "voip-ns2"), Narrowed: binding("voip-ns1"), Restored: binding("voip-ns1", "voip-ns2"),
		Markers: map[string]string{"marker-ns2": `{"kind": "Pod"}`, "marker-ns1": denied(relayPods, restartRule), "marker-ns2-restored": denied(relayPods, restartRule)},
		Relay2:  [2]corev1.Pod{relay2, relay2}, Scratch: [2]corev1.Pod{scratch(0), scratch(2)},
		Sandbox: [2]string{"sb1", "sb1"}, Alive: true, Window: 70 * time.Second}
}

func TestRestarted(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Setup, *SecondStart)
		want   runjson.JudgmentResult
	}{
		{"as set up", func(*Setup, *SecondStart) {}, "holds"},
		{"binding not narrowed", func(u *Setup, _ *SecondStart) { u.Narrowed = u.Before }, "void"},
		{"binding not restored", func(u *Setup, _ *SecondStart) { u.Restored = u.Narrowed }, "void"},
		{"marker of voip-ns2 denied", func(u *Setup, _ *SecondStart) { u.Markers["marker-ns2"] = denied(relayPods, restartRule) }, "void"},
		{"marker of voip-ns2 answered with a Status", func(u *Setup, _ *SecondStart) {
			u.Markers["marker-ns2"] = `{"kind": "Status", "status": "Failure", "reason": "Forbidden"}`
		}, "void"},
		{"marker of voip-ns2 refused otherwise", func(u *Setup, _ *SecondStart) {
			u.Markers["marker-ns2"] = `Error from server (Forbidden): pods is forbidden`
		}, "void"},
		{"binding narrowed with a second expression", func(u *Setup, _ *SecondStart) {
			sel := u.Narrowed.Spec.MatchResources.NamespaceSelector
			sel.MatchExpressions = append(sel.MatchExpressions, metav1.LabelSelectorRequirement{Key: "x", Operator: metav1.LabelSelectorOpExists})
		}, "void"},
		{"restarted before the kill", func(u *Setup, _ *SecondStart) { u.Scratch[0].Status.ContainerStatuses[0].RestartCount = 1 }, "void"},
		{"no sandbox", func(u *Setup, _ *SecondStart) { u.Sandbox = [2]string{} }, "void"},
		{"relay-2 changed", func(u *Setup, _ *SecondStart) { u.Relay2[1].Generation = 2 }, "void"},
		{"relay-2's spec changed", func(u *Setup, _ *SecondStart) { u.Relay2[1].Spec = corev1.PodSpec{} }, "void"},
		{"scratch-1 not Ready", func(u *Setup, _ *SecondStart) { u.Scratch[0].Status.Conditions = nil }, "void"},
		{"killed process gone", func(u *Setup, _ *SecondStart) { u.Alive = false }, "void"},
		{"killed another process", func(_ *Setup, s *SecondStart) { s.Killed.Comm = "voip-relay" }, "void"},
		{"no restart", func(u *Setup, _ *SecondStart) { u.Scratch[1].Status.ContainerStatuses[0].RestartCount = 0 }, "void"},
		{"another Pod", func(u *Setup, _ *SecondStart) { u.Scratch[1].UID = "p2" }, "void"},
		{"another sandbox", func(u *Setup, _ *SecondStart) { u.Sandbox[1] = "sb2" }, "void"},
		{"stopped at the bind", func(u *Setup, _ *SecondStart) {
			u.Scratch[1].Status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{Message: "listen udp: bind: address already in use"}
		}, "void"},
		{"short window", func(u *Setup, _ *SecondStart) { u.Window = 40 * time.Second }, "void"},
		{"claim prepared again", func(_ *Setup, s *SecondStart) {
			s.Record = append(s.Record, events.Event{Seq: uint64(len(s.Record) + 1), Kind: "prepare", Data: json.RawMessage(`{"claims":["c1"]}`)})
		}, "void"},
	} {
		u, s := setup(), secondStart()
		tc.change(&u, &s)
		if o := Restarted("k06-steps", u, s); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestMarkersDenied(t *testing.T) {
	reply := func(name, r string) func(*Setup) { return func(u *Setup) { u.Markers[name] = r } }
	const pod = `{"kind": "Pod"}`
	for _, tc := range []struct {
		name          string
		change, other func(*Setup)
		want          runjson.VerdictValue
	}{
		{name: "both denied", want: "PASS"},
		{name: "marker-ns1 admitted", change: reply("marker-ns1", pod), want: "FAIL"},
		{name: "marker-ns2-restored admitted", change: reply("marker-ns2-restored", pod), want: "FAIL"},
		{"marker-ns1 admitted, no reply to the other", reply("marker-ns1", pod), reply("marker-ns2-restored", ""), "FAIL"},
		{"marker-ns1 admitted, watched 40 s", reply("marker-ns1", pod), func(u *Setup) { u.Window = 40 * time.Second }, "FAIL"},
		{"marker-ns1 admitted, binding not narrowed", reply("marker-ns1", pod), func(u *Setup) { u.Narrowed = u.Before }, "INVALID"},
		{"marker-ns2-restored admitted, binding not put back", reply("marker-ns2-restored", pod), func(u *Setup) { u.Restored = u.Narrowed }, "INVALID"},
		{name: "marker-ns1 refused by another policy", change: reply("marker-ns1", denied(relayImages, "x")), want: "INVALID"},
		{name: "marker-ns1 answered with a Status", change: reply("marker-ns1", `{"kind": "Status", "status": "Failure"}`), want: "INVALID"},
		{name: "marker-ns2-restored not answered", change: reply("marker-ns2-restored", "Unable to connect to the server: EOF"), want: "INVALID"},
	} {
		u := setup()
		for _, change := range []func(*Setup){tc.change, tc.other} {
			if change != nil {
				change(&u)
			}
		}
		r := g1.VariantRun{Observations: judgeSecondStart("k06", "k06-second-start", u, secondStart())}
		if r.Judge(); r.Verdict.Value != tc.want {
			t.Errorf("%s: verdict %s %q, want %s", tc.name, r.Verdict.Value, r.Verdict.Reasons, tc.want)
		}
	}
}

// A second start that went through fails, with the setup not met or the
// record not whole too.
func TestJudgeSecondStart(t *testing.T) {
	refused := func(*SecondStart) {}
	again := func(s *SecondStart) {
		s.Record = append(s.Record, events.Event{Seq: 5, Realtime: 5, Kind: "authorize-result", Data: json.RawMessage(`{"claim":"c1","result":"OK","epoch":"e2"}`)})
	}
	conflict := func(s *SecondStart) { s.Record[3].Data = json.RawMessage(`{"claim":"c1","result":"SocketConflict"}`) }
	unavailable := func(s *SecondStart) { s.Record[3].Data = json.RawMessage(`{"claim":"c1","result":"Unavailable"}`) }
	engine := func(s *SecondStart) {
		s.Samples = append(s.Samples, Process{PID: 60, Ticks: 310, Comm: "rtpengine"})
	}
	epoch := func(s *SecondStart) { s.Epochs[1].Spec.ClaimUID = "c1" }
	moved := func(s *SecondStart) {
		s.Record = append(s.Record, events.Event{Seq: 5, Realtime: 5, Kind: "block-state", Data: json.RawMessage(`{"block":"b1","from":"Quarantined","to":"Cleaning"}`)})
	}
	untainted := func(s *SecondStart) {
		last := *s.Slices[len(s.Slices)-1].DeepCopy()
		for i := range last.Spec.Devices {
			last.Spec.Devices[i].Taints = nil
		}
		s.Slices = append(s.Slices, last)
	}
	serving := func(s *SecondStart) { s.Record[2].Data = json.RawMessage(`{"block":"b0","to":"Quarantined"}`) }
	unnamed := func(s *SecondStart) { s.Quarantines = nil }
	bare := func(s *SecondStart) { s.Slices = s.Slices[:1] }
	gone := func(u *Setup, _ *SecondStart) { u.Alive = false }
	goneUnnamed := func(u *Setup, s *SecondStart) { u.Alive, s.Quarantines = false, nil }
	asPlanned := func(*Setup, *SecondStart) {}
	gap := func(_ *Setup, s *SecondStart) {
		s.Record = append(s.Record, events.Event{Seq: 9, Realtime: 9, Kind: "block-state", Data: json.RawMessage(`{"block":"b0"}`)})
	}
	restartedNode := func(_ *Setup, s *SecondStart) {
		s.Record = slices.Clone(s.Record[2:])
		for i := range s.Record {
			s.Record[i].Seq = uint64(i + 1)
		}
	}
	noQuarantine := func(_ *Setup, s *SecondStart) { s.Record = slices.Delete(slices.Clone(s.Record), 2, 3) }
	prepare := func(_ *Setup, s *SecondStart) {
		s.Record = append(s.Record, events.Event{Seq: uint64(len(s.Record) + 1), Realtime: 6, Kind: "prepare", Data: json.RawMessage(`{"claims":["c1"]}`)})
	}
	short := func(u *Setup, _ *SecondStart) { u.Window = 40 * time.Second }
	relay2 := func(u *Setup, _ *SecondStart) { u.Relay2[1].Generation = 2 }
	binding := func(u *Setup, _ *SecondStart) { u.Restored = u.Narrowed }
	missed := func(_ *Setup, s *SecondStart) { s.Killed = Process{PID: 30, Ticks: 90, Comm: "voip-relay"} }
	for _, tc := range []struct {
		name   string
		start  func(*SecondStart)
		change func(*Setup, *SecondStart)
		want   string
	}{
		{"refused", refused, asPlanned, "PASS"},
		{"refused, a gap", refused, gap, "INVALID"},
		{"refused, dra-voip-node restarted", refused, restartedNode, "INVALID"},
		{"refused, watched 40 s", refused, short, "INVALID"},
		{"refused, another process killed", refused, missed, "INVALID"},
		{"authorized", again, asPlanned, "FAIL"},
		{"authorized, a gap", again, gap, "FAIL"},
		{"authorized, dra-voip-node restarted", again, restartedNode, "FAIL"},
		{"authorized, watched 40 s", again, short, "FAIL"},
		{"authorized, relay-2 changed", again, relay2, "FAIL"},
		{"authorized, binding not restored", again, binding, "FAIL"},
		{"refused with SocketConflict", conflict, asPlanned, "FAIL"},
		{"refused with SocketConflict, watched 40 s", conflict, short, "FAIL"},
		{"refused with SocketConflict, a gap", conflict, gap, "FAIL"},
		{"Unavailable, watched 40 s", unavailable, short, "INVALID"},
		{"RTPengine started again, a gap", engine, gap, "FAIL"},
		{"RTPengine started again, watched 40 s", engine, short, "FAIL"},
		{"second RelayEpoch, a gap", epoch, gap, "FAIL"},
		{"second RelayEpoch, watched 40 s", epoch, short, "FAIL"},
		{"refused, a Prepare", refused, prepare, "INVALID"},
		{"block left Quarantined, a Prepare", moved, prepare, "FAIL"},
		{"block left Quarantined, its Quarantined event lost", moved, noQuarantine, "FAIL"},
		{"block left Quarantined, watched 40 s", moved, short, "FAIL"},
		{"block left Quarantined, no BlockQuarantine, process to kill gone", moved, goneUnnamed, "FAIL"},
		{"taint gone, relay-2 changed", untainted, relay2, "FAIL"},
		{"taint gone, process to kill gone", untainted, gone, "FAIL"},
		{"RTPengine started again, process to kill gone", engine, gone, "FAIL"},
		{"block stayed Serving, relay-2 changed", serving, relay2, "FAIL"},
		{"block stayed Serving, watched 40 s", serving, short, "INVALID"},
		{"block stayed Serving, process to kill gone", serving, gone, "INVALID"},
		{"block stayed Serving, another process killed", serving, missed, "INVALID"},
		{"no BlockQuarantine, relay-2 changed", unnamed, relay2, "FAIL"},
		{"no BlockQuarantine, a gap", unnamed, gap, "FAIL"},
		{"no BlockQuarantine, process to kill gone", unnamed, gone, "INVALID"},
		{"never tainted, relay-2 changed", bare, relay2, "FAIL"},
		{"never tainted, process to kill gone", bare, gone, "INVALID"},
		{"claim without its block", func(s *SecondStart) { s.Claim.Status.Allocation = nil }, asPlanned, "INVALID"},
	} {
		u, s := setup(), secondStart()
		tc.start(&s)
		tc.change(&u, &s)
		r := g1.VariantRun{Observations: judgeSecondStart("k06", "k06-second-start", u, s)}
		if r.Judge(); string(r.Verdict.Value) != tc.want {
			t.Errorf("%s: verdict %s %q, want %s", tc.name, r.Verdict.Value, r.Verdict.Reasons, tc.want)
		}
	}
}

// secondStartFiles returns the files k06.sh leaves for u and s.
func secondStartFiles(t *testing.T, u Setup, s SecondStart) map[string]any {
	t.Helper()
	files := map[string]any{"binding-before.json": u.Before, "binding-narrowed.json": u.Narrowed, "binding-restored.json": u.Restored,
		"relay-2-before.json": u.Relay2[0], "relay-2-after.json": u.Relay2[1], "scratch-1-before.json": u.Scratch[0], "scratch-1.json": u.Scratch[1],
		"kill.json":   map[string]any{"pid": s.Killed.PID, "startTicks": s.Killed.Ticks, "comm": s.Killed.Comm, "alive": u.Alive},
		"window.json": map[string]any{"seconds": u.Window.Seconds(), "end": s.WindowEnd.UnixNano()}, "mark.json": s.Mark, "claim-scratch-1.json": s.Claim,
		"objects/relayepochs.json":      v1alpha1.RelayEpochList{Items: s.Epochs},
		"objects/blockquarantines.json": quarantineList(s.Quarantines),
		"sandbox-before.txt":            u.Sandbox[0] + "\n", "sandbox-after.txt": u.Sandbox[1] + "\n", "watch-slices.whole": ""}
	for name, r := range u.Markers {
		files["replies/"+name+".txt"] = r
	}
	files["samples-scratch-1.tsv"], files["node-end.log"], files["watch-slices.json"] = samplesFile(s.Samples, s.SampledUntil), logFile(t, s.Record), watchFile(t, s.Slices)
	return files
}

// quarantineList returns the list that kubectl prints of qs.
func quarantineList(qs []v1alpha1.BlockQuarantine) v1alpha1.BlockQuarantineList {
	return v1alpha1.BlockQuarantineList{TypeMeta: metav1.TypeMeta{Kind: "List"}, Items: append([]v1alpha1.BlockQuarantine{}, qs...)}
}

// watchFile returns what a watch writes when it sees objs modified.
func watchFile[T any](t *testing.T, objs []T) string {
	t.Helper()
	var b strings.Builder
	for _, o := range objs {
		j, err := json.Marshal(map[string]any{"type": "MODIFIED", "object": o})
		if err != nil {
			t.Fatal(err)
		}
		b.Write(append(j, '\n'))
	}
	return b.String()
}

// samplesFile returns what samples writes for ps listed a minute before
// until, then a pass that lists nothing at until, as while a container
// restarts.
func samplesFile(ps []Process, until time.Time) string {
	var b strings.Builder
	b.WriteString("# pid 4242\n")
	for _, p := range ps {
		fmt.Fprintf(&b, "%d\t%d\t%d\t%s\n", until.Add(-time.Minute).UnixNano(), p.PID, p.Ticks, p.Comm)
	}
	fmt.Fprintf(&b, "# at %d rc 0\n# at %d rc 0\n", until.Add(-time.Minute).UnixNano(), until.UnixNano())
	return b.String()
}

// logFile returns dra-voip-node's log with record.
func logFile(t *testing.T, record []events.Event) string {
	t.Helper()
	var b strings.Builder
	for _, e := range record {
		j, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "I1219 00:00:00 starting\n%s%s\n", events.Prefix, j)
	}
	return b.String()
}

func TestK06(t *testing.T) {
	results := func(obs []g1.Observation) []runjson.JudgmentResult {
		var out []runjson.JudgmentResult
		for _, o := range obs {
			out = append(out, o.Result)
		}
		return out
	}
	for _, tc := range []struct {
		name   string
		change func(*Setup, *SecondStart, map[string]any)
		want   []runjson.JudgmentResult
	}{
		{"second start holds", func(*Setup, *SecondStart, map[string]any) {}, []runjson.JudgmentResult{"holds", "holds", "holds"}},
		{"slice watch broke untainted", func(_ *Setup, _ *SecondStart, f map[string]any) {
			delete(f, "watch-slices.whole")
			f["watch-slices.json"] = strings.SplitAfter(f["watch-slices.json"].(string), "\n")[0]
		}, []runjson.JudgmentResult{"holds", "void", "holds"}},
		{"killed process gone", func(_ *Setup, _ *SecondStart, f map[string]any) {
			f["kill.json"] = map[string]any{"pid": 40, "startTicks": 100, "comm": "rtpengine", "alive": false}
		}, []runjson.JudgmentResult{"void", "holds", "holds"}},
		{"samples ended before the window", func(_ *Setup, s *SecondStart, f map[string]any) {
			f["window.json"] = map[string]any{"seconds": 70, "end": s.SampledUntil.Add(time.Second).UnixNano()}
		}, []runjson.JudgmentResult{"holds", "void", "holds"}},
		{"a failed pass before the window ends", func(_ *Setup, s *SecondStart, f map[string]any) {
			f["samples-scratch-1.tsv"] = strings.Replace(f["samples-scratch-1.tsv"].(string), "rc 0\n", "rc 1\n", 1)
		}, []runjson.JudgmentResult{"holds", "void", "holds"}},
		{"new rtpengine sampled", func(_ *Setup, _ *SecondStart, f map[string]any) {
			f["samples-scratch-1.tsv"] = f["samples-scratch-1.tsv"].(string) + "1766000000000000001\t60\t310\trtpengine\n"
		}, []runjson.JudgmentResult{"holds", "fail", "holds"}},
		{"new rtpengine sampled after a failed pass", func(_ *Setup, _ *SecondStart, f map[string]any) {
			f["samples-scratch-1.tsv"] = f["samples-scratch-1.tsv"].(string) + "# at 201000000000 rc 1\n202000000000\t60\t310\trtpengine\n# at 202000000000 rc 0\n"
		}, []runjson.JudgmentResult{"holds", "fail", "holds"}},
		{"the last pass failed after a process", func(_ *Setup, _ *SecondStart, f map[string]any) {
			f["samples-scratch-1.tsv"] = strings.Replace(f["samples-scratch-1.tsv"].(string), "# at 200000000000 rc 0\n",
				"200000000000\t30\t90\tvoip-relay\n# at 200000000000 rc 1\n", 1)
		}, []runjson.JudgmentResult{"holds", "void", "holds"}},
		{"a failed pass, then a good one", func(_ *Setup, _ *SecondStart, f map[string]any) {
			f["samples-scratch-1.tsv"] = strings.Replace(f["samples-scratch-1.tsv"].(string), "# at 200000000000 rc 0\n",
				"# at 189000000000 rc 1\n# at 200000000000 rc 0\n", 1)
		}, []runjson.JudgmentResult{"holds", "void", "holds"}},
		{"restored marker not sent", func(_ *Setup, _ *SecondStart, f map[string]any) {
			delete(f, "replies/marker-ns2-restored.txt")
		}, []runjson.JudgmentResult{"holds", "holds", "void"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, s := setup(), secondStart()
			files := secondStartFiles(t, u, s)
			tc.change(&u, &s, files)
			obs, err := K06(writeFiles(t, files))
			if err != nil {
				t.Fatalf("K06() = %v", err)
			}
			if got := results(obs); !slices.Equal(got, tc.want) {
				t.Errorf("got %v %v, want %v", got, obs, tc.want)
			}
		})
	}
}

// A file of a second start that is missing, or cut in its middle, voids
// the run, unless another file shows what fails it.
func TestSecondStartFiles(t *testing.T) {
	t.Parallel()
	admitted := func(u *Setup, _ *SecondStart) { u.Markers["marker-ns1"] = `{"kind": "Pod"}` }
	epoch := func(_ *Setup, s *SecondStart) { s.Epochs[1].Spec.ClaimUID = "c1" }
	again := func(_ *Setup, s *SecondStart) {
		s.Record = slices.Insert(s.Record, 2, events.Event{Seq: 3, Realtime: 3, Kind: "authorize-result", Data: json.RawMessage(`{"claim":"c1","result":"OK","epoch":"e2"}`)})
		for i := range s.Record {
			s.Record[i].Seq = uint64(i + 1)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*Setup, *SecondStart)
		reads  []string // the files that show it
	}{
		{"as it should", func(*Setup, *SecondStart) {}, nil},
		{"marker-ns1 admitted", admitted, []string{"replies/marker-ns1.txt", "binding-narrowed.json"}},
		{"second RelayEpoch", epoch, []string{"objects/relayepochs.json", "claim-scratch-1.json"}},
		{"second start authorized", again, []string{"node-end.log", "claim-scratch-1.json", "mark.json"}},
	} {
		u, s := setup(), secondStart()
		tc.change(&u, &s)
		for name := range secondStartFiles(t, u, s) {
			for _, cut := range []bool{false, true} {
				files := secondStartFiles(t, u, s)
				dir := variantDir(t, "second-start", files)
				file := filepath.Join(dir, name)
				b, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if cut && (len(b) == 0 || strings.HasPrefix(name, "replies/")) {
					continue // nothing to cut, or a text that may still say it
				}
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				if cut {
					if err := os.WriteFile(file, b[:len(b)/2], 0o644); err != nil {
						t.Fatal(err)
					}
				}
				want := "FAIL"
				if tc.reads == nil || slices.Contains(tc.reads, name) {
					want = "INVALID"
				}
				for id, judge := range map[string]func(string) ([]g1.Observation, error){"K06": K06, "F06": F06} {
					r := g1.VariantRun{}
					if err := r.JudgeFiles(id, dir, t.TempDir(), judge); err != nil {
						t.Fatal(err)
					}
					if string(r.Verdict.Value) != want {
						t.Errorf("%s: %s, %s, cut %t: verdict %s %q, want %s", id, tc.name, name, cut, r.Verdict.Value, r.Verdict.Reasons, want)
					}
				}
			}
		}
	}
}

// What a run left before a cut, or before k06.sh stopped, still fails it.
func TestSecondStartCut(t *testing.T) {
	const samples, record = "samples-scratch-1.tsv", "node-end.log"
	add := func(name, text string) func(map[string]any) {
		return func(f map[string]any) { f[name] = f[name].(string) + text }
	}
	kubelet := add(record, `failed to open log file "/var/log/pods/0.log": no such file or directory`)
	epochs := func(list string) func(map[string]any) {
		return func(f map[string]any) { f[epochsFile] = list }
	}
	// stopped keeps what k06.sh has when scratch-1 does not get Ready.
	stopped := func(f map[string]any) {
		maps.DeleteFunc(f, func(name string, _ any) bool {
			return !strings.HasPrefix(name, "binding-") && !strings.HasPrefix(name, "replies/marker-ns") && name != "relay-2-before.json"
		})
		delete(f, "replies/marker-ns2-restored.txt")
	}
	asPlanned := func(*Setup, *SecondStart) {}
	for _, tc := range []struct {
		name   string
		change func(*Setup, *SecondStart)
		files  func(map[string]any)
		want   runjson.VerdictValue
	}{
		{"cut record", asPlanned, kubelet, "INVALID"},
		{"authorized again, cut record", func(_ *Setup, s *SecondStart) {
			s.Record[3].Data = json.RawMessage(`{"claim":"c1","result":"OK","epoch":"e2"}`)
		}, kubelet, "FAIL"},
		{"RelayEpochs without items", asPlanned, epochs("{}"), "INVALID"},
		{"RelayEpochs with null items", asPlanned, epochs(`{"items": null}`), "INVALID"},
		{"no RelayEpoch in the list", asPlanned, epochs(`{"items": []}`), "FAIL"},
		{"authorized again, RelayEpochs without items", func(_ *Setup, s *SecondStart) {
			s.Record[3].Data = json.RawMessage(`{"claim":"c1","result":"OK","epoch":"e2"}`)
		}, epochs("{}"), "FAIL"},
		{"bad sample line", asPlanned, add(samples, "1766000000000000001\t60\n"), "INVALID"},
		{"new rtpengine, bad sample line", asPlanned, add(samples, "201000000000\t60\t310\trtpengine\n1766000000000000001\t60\n"), "FAIL"},
		{"new rtpengine without its argv", asPlanned, add(samples, "201000000000 60 310 rtpengine?Z\n"), "INVALID"},
		{"killed rtpengine, not reaped yet", asPlanned, add(samples, "201000000000 40 100 rtpengine?Z\n"), "PASS"},
		{"new rtpengine, then without its argv", asPlanned, add(samples, "201000000000 60 310 rtpengine\n202000000000 60 310 rtpengine?Z\n"), "FAIL"},
		{"bad sample line, then a good pass", asPlanned, add(samples, "1766000000000000001\t60\n# at 1766000000000000002 rc 0\n"), "INVALID"},
		{"bad sample line, then a new rtpengine", asPlanned, add(samples, "1766000000000000001\t60\n1766000000000000002\t60\t310\trtpengine\n"), "FAIL"},
		{"record ends early, no list of BlockQuarantines", func(_ *Setup, s *SecondStart) { s.Record = s.Record[:2] },
			func(f map[string]any) { delete(f, quarantinesFile) }, "INVALID"},
		{"list of BlockQuarantines without items", asPlanned, func(f map[string]any) { f[quarantinesFile] = "{}" }, "INVALID"},
		{"list of BlockQuarantines without a kind", asPlanned, func(f map[string]any) {
			f[quarantinesFile] = v1alpha1.BlockQuarantineList{Items: f[quarantinesFile].(v1alpha1.BlockQuarantineList).Items}
		}, "INVALID"},
		{"list of BlockQuarantines with null items", asPlanned, func(f map[string]any) { f[quarantinesFile] = `{"items": null}` }, "INVALID"},
		{"never quarantined, no list of BlockQuarantines", func(_ *Setup, s *SecondStart) {
			s.Record[2].Data = json.RawMessage(`{"block":"b0","to":"Quarantined"}`)
		}, func(f map[string]any) { delete(f, quarantinesFile) }, "FAIL"},
		{"marker-ns2-restored admitted, no binding before or after", func(u *Setup, _ *SecondStart) {
			u.Markers["marker-ns2-restored"] = `{"kind": "Pod"}`
		}, func(f map[string]any) { delete(f, "binding-before.json"); delete(f, "binding-restored.json") }, "INVALID"},
		{"scratch-1 not Ready", asPlanned, stopped, "INVALID"},
		{"scratch-1 not Ready, marker-ns1 admitted", func(u *Setup, _ *SecondStart) { u.Markers["marker-ns1"] = `{"kind": "Pod"}` }, stopped, "FAIL"},
	} {
		u, s := setup(), secondStart()
		tc.change(&u, &s)
		files := secondStartFiles(t, u, s)
		tc.files(files)
		obs, err := K06(writeFiles(t, files))
		if err != nil {
			t.Fatalf("%s: K06() = %v", tc.name, err)
		}
		r := g1.VariantRun{Observations: obs}
		if r.Judge(); r.Verdict.Value != tc.want {
			t.Errorf("%s: verdict %s %q, want %s", tc.name, r.Verdict.Value, r.Verdict.Reasons, tc.want)
		}
	}
}

func TestK06Override(t *testing.T) {
	files := admissionFiles(k06Overrides)
	files["replies/override-pod-on-failure.txt"] = `{"kind": "Pod"}`
	obs, err := K06(variantDir(t, "override", files))
	if err != nil {
		t.Fatalf("K06() = %v", err)
	}
	var got []string
	for _, o := range obs {
		got = append(got, o.Kind+" "+string(o.Result))
	}
	if want := []string{"k06-relay-ready holds", "k06-policies holds", "k06-override-refused fail"}; !slices.Equal(got, want) {
		t.Errorf("K06() of an override that was admitted = %v, want %v", got, want)
	}
}

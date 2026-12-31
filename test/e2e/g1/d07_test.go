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
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

const (
	worker1 = "dravoip-g1-e2e-worker"
	blockA  = "ep-2313342264abdeea97916573"
)

// tainted is a version of worker1's slice with blockA, tainted with
// state when it is not "".
func tainted(rv, state string) resourceapi.ResourceSlice {
	d := resourceapi.Device{Name: blockA}
	if state != "" {
		d.Taints = []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: state, Effect: resourceapi.DeviceTaintEffectNoSchedule}}
	}
	return resourceapi.ResourceSlice{ObjectMeta: metav1.ObjectMeta{Name: "s", ResourceVersion: rv}, Spec: resourceapi.ResourceSliceSpec{Devices: []resourceapi.Device{d}}}
}

func blockState(seq uint64, block, to string) events.Event {
	b, _ := json.Marshal(map[string]string{"block": block, "to": to})
	return events.Event{Seq: seq, Kind: "block-state", Data: b}
}

// letBack is when recovered's dra-voip-node was let back.
var letBack = time.Date(2026, 12, 10, 5, 0, 0, 400e6, time.UTC)

// recovered is a Recovery of the corrupt variant as dra-voip-node is to
// handle it.
func recovered() Recovery {
	return Recovery{Node: worker1, Blocks: []string{blockA}, Whole: true, Conflict: true, Kill: true, Killed: true,
		Slices:      []resourceapi.ResourceSlice{tainted("10", "Quarantined")},
		Record:      []events.Event{{Seq: 1, Kind: "register"}, blockState(2, blockA, "Quarantined")},
		Conflicts:   [2]int{0, 1},
		Quarantines: []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Node: worker1, Block: blockA}}},
		Return: &Return{Nodes: []corev1.Node{nodeReadyAt("20", corev1.ConditionTrue), nodeReadyAt("21", corev1.ConditionTrue)}, Whole: true, Image: true, Pod: true,
			Back: letBack, Started: letBack.Add(3 * time.Second)},
	}
}

func nodeReadyAt(rv string, ready corev1.ConditionStatus) corev1.Node {
	return corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: worker1, ResourceVersion: rv}, Status: corev1.NodeStatus{
		Conditions: []corev1.NodeCondition{{Type: corev1.NodeDiskPressure, Status: corev1.ConditionFalse}, {Type: corev1.NodeReady, Status: ready}}}}
}

// oomAt has the OOM killer end relay-1 after its block was Quarantined at
// letBack, by kubelet's time in whole seconds.
func oomAt(after time.Duration) func(*Recovery) {
	return func(r *Recovery) {
		r.Record[1].Realtime = letBack.UnixNano()
		r.Killed, r.Relay, r.OOM = false, "relay exited with code 137 (OOMKilled)", letBack.Add(after).Truncate(time.Second)
	}
}

func TestFailClosed(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(r *Recovery)
		want   runjson.JudgmentResult
	}{
		{"quarantined", func(*Recovery) {}, "holds"},
		{"published without a taint", func(r *Recovery) { r.Slices = append(r.Slices, tainted("11", "")) }, "fail"},
		{"Available again", func(r *Recovery) { r.Record = append(r.Record, blockState(3, blockA, "Available")) }, "fail"},
		{"no BlockQuarantine", func(r *Recovery) { r.Quarantines = nil }, "fail"},
		{"BlockQuarantines not read", func(r *Recovery) { r.Quarantines, r.ListErr = nil, errors.New("no list") }, "void"},
		{"BlockQuarantines not read, not killed", func(r *Recovery) { r.Quarantines, r.ListErr, r.Killed = nil, errors.New("no list"), false }, "fail"},
		{"BlockQuarantine of another node", func(r *Recovery) { r.Quarantines[0].Spec.Node = "dravoip-g1-e2e-worker2" }, "fail"},
		{"not Quarantined", func(r *Recovery) { r.Record = r.Record[:1] }, "fail"},
		{"not Quarantined, an event missing", func(r *Recovery) { r.Record[1] = events.Event{Seq: 3, Kind: "publish-resources"} }, "void"},
		{"not Quarantined, dra-voip-node killed", func(r *Recovery) { r.Record[1] = events.Event{Seq: 1, Kind: "register"} }, "void"},
		{"not Quarantined, dra-voip-node started again", func(r *Recovery) {
			r.Record = []events.Event{{Seq: 1, Kind: "register"}, {Seq: 2, Kind: "stop"}, {Seq: 1, Kind: "register"}}
		}, "fail"},
		{"Available again, an event missing", func(r *Recovery) { r.Record[1] = blockState(3, blockA, "Available") }, "fail"},
		{"no BlockQuarantine, an event missing", func(r *Recovery) {
			r.Record[1], r.Quarantines = events.Event{Seq: 3, Kind: "publish-resources"}, nil
		}, "fail"},
		{"Quarantined, a later event missing", func(r *Recovery) {
			r.Record = append(r.Record, events.Event{Seq: 4, Kind: "publish-resources"})
		}, "holds"},
		{"no new conflict", func(r *Recovery) { r.Conflicts[1] = 0 }, "fail"},
		{"relay not killed", func(r *Recovery) { r.Killed = false }, "fail"},
		{"OOM kill before the quarantine", oomAt(-time.Second), "void"},
		{"OOM kill in the second of the quarantine", oomAt(0), "void"},
		{"OOM kill after the quarantine", oomAt(time.Second), "fail"},
		{"OOM kill, quarantine not read", func(r *Recovery) {
			oomAt(time.Second)(r)
			r.Record, r.Unread = r.Record[:1], "cut"
		}, "void"},
		{"OOM kill before the quarantine, no BlockQuarantine", func(r *Recovery) {
			oomAt(-time.Second)(r)
			r.Quarantines = nil
		}, "fail"},
		{"OOM kill, no kill needed", func(r *Recovery) {
			oomAt(time.Second)(r)
			r.Kill = false
		}, "holds"},
		{"no conflict needed", func(r *Recovery) { r.Conflict, r.Conflicts[1] = false, 0 }, "holds"},
		{"watch broke", func(r *Recovery) { r.Whole = false }, "void"},
		{"no events", func(r *Recovery) { r.Record = nil }, "void"},
		{"Available again in the events read", func(r *Recovery) {
			r.Record, r.Unread = append(r.Record, blockState(3, blockA, "Available")), "cut"
		}, "fail"},
		{"no events and no BlockQuarantine", func(r *Recovery) { r.Record, r.Quarantines = nil, nil }, "fail"},
		{"conflicts not read", func(r *Recovery) { r.Conflicts[1] = -1 }, "void"},
	} {
		r := recovered()
		c.change(&r)
		if got := FailClosed(r); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
}

// Without Unread the record is taken as whole: an empty one voids the check,
// and one without a quarantine fails it.
func TestFailClosedUnread(t *testing.T) {
	for _, c := range []struct {
		events int
		unread string
		want   []runjson.Reason
	}{
		{0, "", []runjson.Reason{"observation-requirement/d07-fail-closed: dra-voip-node on " + worker1 + " recorded no events"}},
		{1, "", []runjson.Reason{"acceptance-limit/d07-fail-closed: " + blockA + " was not Quarantined in 1 events"}},
		{2, "", nil},
		{0, "cut", []runjson.Reason{"observation-requirement/d07-fail-closed: cut"}},
		{1, "cut", []runjson.Reason{"observation-requirement/d07-fail-closed: cut"}},
		{2, "cut", []runjson.Reason{"observation-requirement/d07-fail-closed: cut"}},
	} {
		r := recovered()
		r.Record, r.Unread = r.Record[:c.events], c.unread
		if got := FailClosed(r); !slices.Equal(got.Reasons, c.want) {
			t.Errorf("%d events, Unread %q: %s %q, want %q", c.events, c.unread, got.Result, got.Reasons, c.want)
		}
	}
}

func TestKilled(t *testing.T) {
	for _, c := range []struct {
		name   string
		state  *corev1.ContainerState
		want   bool
		states string
	}{
		{"running", &corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}, false, "relay running"},
		{"SIGKILL", &corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, FinishedAt: metav1.NewTime(letBack)}}, true, "relay exited with code 137"},
		{"OOM", &corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled", FinishedAt: metav1.NewTime(letBack)}}, false, "relay exited with code 137 (OOMKilled)"},
		{"exit 1", &corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}, false, "relay exited with code 1"},
		{"no status", nil, false, ""},
	} {
		var p corev1.Pod
		if c.state != nil {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", State: *c.state}}
		}
		if got, states := Killed(p); got != c.want || states != c.states {
			t.Errorf("%s: killed %t with %q, want %t with %q", c.name, got, states, c.want, c.states)
		}
		if got := OOMTime(p); got.Equal(letBack) != (c.name == "OOM") {
			t.Errorf("%s: OOM kill at %v", c.name, got)
		}
	}
}

func TestAway(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(r *Recovery)
		want   runjson.JudgmentResult
	}{
		{"left and back", func(*Recovery) {}, "holds"},
		{"setup did not hold", func(r *Recovery) { r.Setup = "dra-voip-node did not leave" }, "void"},
		{"did not start again", func(r *Recovery) { r.Return.Started = time.Time{} }, "holds"},
		{"did not start again, not seen why", func(r *Recovery) { r.Return = nil }, "void"},
		{"did not start again, not seen why, a block released", func(r *Recovery) {
			r.Return, r.Record = nil, append(r.Record, blockState(3, blockA, "Available"))
		}, "holds"},
		{"no taint", func(r *Recovery) { r.Untainted, r.Served = blockA, true }, "holds"},
		{"no taint, no dra-voip-node had started", func(r *Recovery) { r.Untainted = blockA }, "void"},
	} {
		r := recovered()
		c.change(&r)
		if got := Away(r); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
}

// A released block fails the variant, also when its setup did not hold.
func TestJudgeD07Released(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(r *Recovery)
		want   runjson.VerdictValue
	}{
		{"published without a taint", func(r *Recovery) { r.Slices = append(r.Slices, tainted("11", "")) }, "FAIL"},
		{"Available again", func(r *Recovery) { r.Record = append(r.Record, blockState(3, blockA, "Available")) }, "FAIL"},
		{"another block without a taint", func(r *Recovery) {
			r.Slices = append(r.Slices, tainted("11", ""))
			r.Slices[1].Spec.Devices[0].Name = "other"
		}, "INVALID"},
		{"another block Available", func(r *Recovery) { r.Record = append(r.Record, blockState(3, "other", "Available")) }, "INVALID"},
		{"setup did not hold", func(r *Recovery) {
			r.Setup, r.Slices = "state.db kept its SHA-256", append(r.Slices, tainted("11", ""))
		}, "FAIL"},
		{"setup did not hold, Available again", func(r *Recovery) {
			r.Setup, r.Record = "state.db kept its SHA-256", append(r.Record, blockState(3, blockA, "Available"))
		}, "FAIL"},
		{"setup did not hold, no block released", func(r *Recovery) { r.Setup = "state.db kept its SHA-256" }, "INVALID"},
		// The watch may begin with a version from before the taint.
		{"no taint from the start, no dra-voip-node had started", func(r *Recovery) {
			r.Untainted, r.Slices = blockA, append(r.Slices, tainted("9", ""))
		}, "INVALID"},
	} {
		r := recovered()
		r.Return.Started, r.Return.Image = time.Time{}, false
		c.change(&r)
		v := VariantRun{Observations: JudgeRecovery(r, Exit{})}
		if v.Judge(); v.Verdict.Value != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, v.Verdict.Value, v.Verdict.Reasons, c.want)
		}
	}
}

// A block released in the exit fails the variant when its setup held,
// also when dra-voip-node started late and its Node was not watched.
func TestJudgeD07ReleasedInExit(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(r *Recovery, x *Exit)
		want   runjson.VerdictValue
	}{
		{"nothing released", func(*Recovery, *Exit) {}, "INVALID"},
		{"Available again", func(_ *Recovery, x *Exit) { x.Record = append(x.Record, blockState(9, blockA, "Available")) }, "FAIL"},
		{"published without a taint", func(_ *Recovery, x *Exit) { x.Slices = append(x.Slices, tainted("30", "")) }, "FAIL"},
		{"Available again, relay-1 not gone", func(_ *Recovery, x *Exit) {
			x.Setup, x.Record = "relay-1's Pod was still there", append(x.Record, blockState(9, blockA, "Available"))
		}, "FAIL"},
		{"another block Available", func(_ *Recovery, x *Exit) { x.Record = append(x.Record, blockState(9, "other", "Available")) }, "INVALID"},
		{"setup did not hold, Available again", func(r *Recovery, x *Exit) {
			r.Setup, x.Record = "state.db kept its SHA-256", append(x.Record, blockState(9, blockA, "Available"))
		}, "INVALID"},
		{"no taint from the start, no dra-voip-node had started", func(r *Recovery, x *Exit) {
			r.Untainted, x.Slices = blockA, append(x.Slices, tainted("30", ""))
		}, "INVALID"},
	} {
		r := recovered()
		r.Return.Started, r.Return.Whole = letBack.Add(200*time.Second), false
		x := Exit{Node: worker1, Whole: true, Old: r.Blocks, Record: slices.Clone(r.Record)}
		c.change(&r, &x)
		v := VariantRun{Observations: append(JudgeRecovery(r, x), TransferExit(x))}
		if v.Judge(); v.Verdict.Value != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, v.Verdict.Value, v.Verdict.Reasons, c.want)
		}
	}
}

// TestJudgeD07NotBack judges a corrupt variant whose dra-voip-node never
// came back, so nothing after it was quarantined, released or exited. It
// fails if nothing else can have kept dra-voip-node from starting, and
// names what was not seen otherwise.
func TestJudgeD07NotBack(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(r *Recovery)
		want   runjson.VerdictValue
		reason string
	}{
		{"nothing missing", func(*Recovery) {}, "FAIL", "did not start again on " + worker1 + " within 3m0s"},
		{"started late", func(r *Recovery) { r.Return.Started = letBack.Add(240 * time.Second) }, "FAIL", "did not start again on " + worker1 + " within 3m0s"},
		{"did not look", func(r *Recovery) { r.Return = nil }, "INVALID", "nothing was seen of the Node"},
		{"no Node seen", func(r *Recovery) { r.Return.Nodes = nil }, "INVALID", "the watch of the Node did not run throughout"},
		{"Node watch broke", func(r *Recovery) { r.Return.Whole = false }, "INVALID", "the watch of the Node did not run throughout"},
		{"Node not Ready meanwhile", func(r *Recovery) { r.Return.Nodes[1] = nodeReadyAt("21", corev1.ConditionUnknown) }, "INVALID", "not Ready at resourceVersion 21"},
		{"image not there", func(r *Recovery) { r.Return.Image = false }, "INVALID", "its image was not seen"},
		{"no Pod", func(r *Recovery) { r.Return.Pod = false }, "INVALID", "its Pod was not seen there"},
		{"setup did not hold", func(r *Recovery) { r.Setup = "state.db kept its SHA-256" }, "INVALID", "state.db kept its SHA-256"},
	} {
		r := recovered()
		r.Return.Started, r.Quarantines, r.Record = time.Time{}, nil, nil
		c.change(&r)
		x := Exit{Node: worker1, Whole: true, Old: r.Blocks}
		v := VariantRun{Observations: append(JudgeRecovery(r, x),
			UnprepareAfterCorrupt(OldClaim{UID: "7a1c3e0a-1da5-4584-a4be-c1546b607098", Journal: "kubelet started\n", Record: []events.Event{{Seq: 1, Kind: "register"}}}),
			TransferExit(x))}
		v.Judge()
		if v.Verdict.Value != c.want || !strings.Contains(fmt.Sprint(v.Verdict.Reasons), c.reason) {
			t.Errorf("%s: %s %q, want %s with %q", c.name, v.Verdict.Value, v.Verdict.Reasons, c.want, c.reason)
		}
	}
}

func TestReturnInTime(t *testing.T) {
	for _, c := range []struct {
		started time.Time
		want    bool
	}{
		{letBack.Truncate(time.Second), true}, // kubelet's times are of whole seconds
		{letBack.Add(180 * time.Second), true},
		{letBack.Add(181 * time.Second), false},
		{time.Time{}, false},
	} {
		if got := (&Return{Back: letBack, Started: c.started}).inTime(); got != c.want {
			t.Errorf("let back at %s, started at %s: in time %t, want %t", letBack, c.started, got, c.want)
		}
	}
}

func TestStartedAt(t *testing.T) {
	first, second := letBack.Add(time.Second), letBack.Add(20*time.Second)
	running := func(at time.Time) corev1.ContainerState {
		return corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(at)}}
	}
	ended := func(at time.Time) corev1.ContainerState {
		return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{StartedAt: metav1.NewTime(at)}}
	}
	waiting := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	for _, c := range []struct {
		name        string
		last, state corev1.ContainerState
		want        time.Time
	}{
		{"waiting", corev1.ContainerState{}, waiting, time.Time{}},
		{"running", corev1.ContainerState{}, running(first), first},
		{"ended", corev1.ContainerState{}, ended(first), first},
		{"runs again", ended(first), running(second), first},
		{"waits after its end", ended(first), waiting, first},
		{"never started by the runtime", ended(time.Unix(0, 0)), waiting, time.Time{}},
		{"started at the second try", ended(time.Unix(0, 0)), running(second), second},
	} {
		pods := []corev1.Pod{{}, {Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{LastTerminationState: c.last, State: c.state}}}}}
		if got := StartedAt(pods); !got.Equal(c.want) {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	pod := func(at time.Time) corev1.Pod {
		return corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{State: running(at)}}}}
	}
	if got := StartedAt([]corev1.Pod{pod(second), pod(first)}); !got.Equal(first) {
		t.Errorf("two Pods: %s, want the earlier start %s", got, first)
	}
	if got := StartedAfter([]corev1.Pod{pod(first), pod(second)}, first); !got.Equal(second) {
		t.Errorf("after %s: %s, want %s", first, got, second)
	}
}

// relay-1's block without its taint fails the variant if a dra-voip-node
// had started by then, also when the setup did not hold.
func TestJudgeD07Untainted(t *testing.T) {
	for _, setup := range []string{"", "state.db kept its SHA-256"} {
		for _, served := range []bool{true, false} {
			r := recovered()
			r.Setup, r.Untainted, r.Served = setup, blockA, served
			v, want := VariantRun{Observations: JudgeRecovery(r, Exit{})}, runjson.VerdictValue("INVALID")
			if served {
				want = "FAIL"
			}
			if v.Judge(); v.Verdict.Value != want {
				t.Errorf("setup %q, a dra-voip-node had started %t: %s %q, want %s", setup, served, v.Verdict.Value, v.Verdict.Reasons, want)
			}
		}
	}
}

func TestInitialized(t *testing.T) {
	init := v1alpha1.BlockQuarantine{Spec: v1alpha1.BlockQuarantineSpec{Node: worker1, Block: blockA, Reason: "TransferInit"}}
	other, corrupt := init, init
	other.Spec.Node, corrupt.Spec.Reason = "dravoip-g1-e2e-worker2", "LocalStateUntrusted"
	for _, c := range []struct {
		name   string
		writer int64
		bqs    []v1alpha1.BlockQuarantine
		want   bool
	}{
		{"done", 2, []v1alpha1.BlockQuarantine{corrupt, init}, true},
		{"quarantined, status not written", 1, []v1alpha1.BlockQuarantine{corrupt, init}, false},
		{"quarantined before the transfer only", 2, []v1alpha1.BlockQuarantine{corrupt}, false},
		{"another node's", 2, []v1alpha1.BlockQuarantine{other}, false},
	} {
		eo := v1alpha1.EndpointOwnership{Spec: v1alpha1.EndpointOwnershipSpec{Owners: []v1alpha1.Owner{{Incarnation: 1}, {Incarnation: 2}}},
			Status: v1alpha1.EndpointOwnershipStatus{WriterIncarnation: c.writer}}
		if inits, got := Initialized(worker1, []string{blockA}, eo, c.bqs); got != c.want {
			t.Errorf("%s: %t with %q, want %t", c.name, got, inits, c.want)
		}
	}
}

func exited() Exit {
	const blockB = "ep-6c1b2e3f4a5d6e7f8091a2b3"
	x := Exit{Node: worker1, Whole: true, Old: []string{blockA}, Inits: []string{blockA}, New: blockB,
		Slices: []resourceapi.ResourceSlice{tainted("20", "Quarantined")},
		Record: []events.Event{blockState(1, blockA, "Quarantined")}}
	x.Relay.Pod.Status.Phase = corev1.PodRunning
	x.Relay.Pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	x.Relay.Claim.UID = "c2f0a6d1-5b7e-4c3a-9d8e-1f2a3b4c5d6e"
	x.Relay.Claim.Status.Allocation = &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
		Results: []resourceapi.DeviceRequestAllocationResult{{Pool: worker1, Device: blockB}}}}
	return x
}

func TestTransferExit(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(x *Exit)
		want   runjson.JudgmentResult
	}{
		{"exited", func(*Exit) {}, "holds"},
		{"relay-1 made again", func(x *Exit) { x.Recreated = true }, "fail"},
		{"transfer refused", func(x *Exit) { x.Errors = []string{"transfer: Pods still use the claims"} }, "fail"},
		{"row 7 only after a restart", func(x *Exit) { x.Restarted = true }, "fail"},
		{"no TransferInit", func(x *Exit) { x.Inits = nil }, "fail"},
		{"old block Available", func(x *Exit) { x.Record = append(x.Record, blockState(2, blockA, "Available")) }, "fail"},
		{"old block untainted", func(x *Exit) { x.Slices = append(x.Slices, tainted("21", "")) }, "fail"},
		{"relay on an old block", func(x *Exit) { x.Relay.Claim.Status.Allocation.Devices.Results[0].Device = blockA }, "fail"},
		{"relay not Ready", func(x *Exit) { x.Relay.Pod.Status.Conditions = nil }, "fail"},
		{"relay-1 not gone", func(x *Exit) { x.Setup = "relay-1's Pod was still there 120 s after its delete" }, "void"},
		{"watch broken", func(x *Exit) { x.Whole = false }, "void"},
		{"relay-1 not read", func(x *Exit) { x.Unseen = "The connection to the server was refused" }, "void"},
		{"new relay not read", func(x *Exit) {
			x.Relay, x.Unread = Relay{}, "The connection to the server was refused"
		}, "void"},
		{"new relay's claim not read", func(x *Exit) { x.Relay.Claim = resourceapi.ResourceClaim{} }, "void"},
	} {
		x := exited()
		c.change(&x)
		if got := TransferExit(x); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
}

const archivedClaim = "f5b3c794-f712-4e85-9d20-06e56fdc8009"

func archived() Archived {
	return Archived{Corrupted: "c0", Claim: archivedClaim,
		Archive:  map[string]string{"/var/lib/dra-voip/archive/b-1/state.db": "c0", "/var/lib/dra-voip/archive/b-1/dra.voip-claim-" + archivedClaim + ".json": "s1"},
		Files:    map[string]string{"/var/run/cdi/dra.voip-claim-other.json": "s2"},
		State:    map[string][]byte{"markers 0000000000000001": []byte("{}")},
		Messages: []string{"state.db archived to /var/lib/dra-voip/archive/b-1"}}
}

func TestRecoveryEvidence(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(a *Archived)
		want   runjson.JudgmentResult
	}{
		{"archived", func(*Archived) {}, "holds"},
		{"file not archived", func(a *Archived) { a.Archive["/var/lib/dra-voip/archive/b-1/state.db"] = "c1" }, "fail"},
		{"no marker", func(a *Archived) { a.State = nil }, "fail"},
		{"no Event", func(a *Archived) { a.Messages = []string{"state.db is corrupt"} }, "fail"},
		{"CDI spec left", func(a *Archived) { a.Files["/var/run/cdi/dra.voip-claim-"+archivedClaim+".json"] = "s1" }, "fail"},
		{"config directory left", func(a *Archived) { a.Files["/var/lib/dra-voip/claims/"+archivedClaim+"/endpoint.json"] = "e" }, "fail"},
		{"CDI spec not in the archive", func(a *Archived) {
			delete(a.Archive, "/var/lib/dra-voip/archive/b-1/dra.voip-claim-"+archivedClaim+".json")
		}, "fail"},
		{"archive not read", func(a *Archived) { a.Archive = nil }, "void"},
	} {
		a := archived()
		c.change(&a)
		if got := RecoveryEvidence(a); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
}

// releasedClaim is relay-1's claim in released's run.
const releasedClaim = "7a1c3e0a-1da5-4584-a4be-c1546b607098"

// released's run went from unprepareStart to unprepareEnd.
var (
	unprepareStart = time.Date(2026, 12, 10, 5, 21, 0, 0, time.UTC)
	unprepareEnd   = unprepareStart.Add(2 * time.Minute)
)

// unprepareJournal is kubelet's journal on kind with an Unprepare of
// claim whose result holds value. protobuf's text puts two spaces between
// fields; sep sets them.
func unprepareJournal(claim, sep, value string) string {
	line := func(at time.Time, msg string) string {
		return at.Format("2006-01-02T15:04:05.000000Z07:00") + " worker kubelet[251]: I1210 dra_plugin.go:148] " + msg + "\n"
	}
	return line(unprepareStart.Add(-time.Minute), `"Syncing iptables rules"`) +
		line(unprepareStart.Add(time.Minute), `"Calling NodeUnprepareResource rpc" driverName="dra.voip" request="claims:{namespace:\"voip-ns1\"`+sep+`uid:\"`+claim+`\"`+sep+`name:\"relay-1-endpoint-86qgk\"}"`) +
		line(unprepareStart.Add(time.Minute), `"Done calling NodeUnprepareResources rpc" driverName="dra.voip" response="claims:{key:\"`+claim+`\"`+sep+`value:{`+value+`}}" err=null`) +
		line(unprepareEnd.Add(time.Second), `"SyncLoop (housekeeping)"`)
}

func unprepareResult(claim, err string) events.Event {
	b, _ := json.Marshal(map[string]string{"claim": claim, "error": err})
	return events.Event{Seq: 2, Kind: "unprepare-result", Data: b}
}

// released returns a corrupt run in which relay-1's claim was released.
func released() OldClaim {
	return OldClaim{UID: releasedClaim, Gone: true, Journal: unprepareJournal(releasedClaim, "  ", ""), Start: unprepareStart, End: unprepareEnd,
		Record: []events.Event{{Seq: 1, Kind: "register"}, unprepareResult(releasedClaim, "")}}
}

func TestUnprepareAfterCorrupt(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(o *OldClaim)
		want   runjson.JudgmentResult
	}{
		{"released", func(*OldClaim) {}, "holds"},
		{"released, one space", func(o *OldClaim) { o.Journal = unprepareJournal(releasedClaim, " ", "") }, "holds"},
		{"Pod stays Terminating", func(o *OldClaim) { o.Gone = false }, "fail"},
		{"Pod not read", func(o *OldClaim) { o.Gone, o.Unseen = false, "The connection to the server was refused" }, "void"},
		{"kubelet's Unprepare failed", func(o *OldClaim) { o.Journal = unprepareJournal(releasedClaim, "  ", `error:\"BlockHeld\"`) }, "fail"},
		{"recorded with an error", func(o *OldClaim) { o.Record[1] = unprepareResult(releasedClaim, "input/output error") }, "fail"},
		{"not recorded", func(o *OldClaim) { o.Record = o.Record[:1] }, "fail"},
		{"not recorded, the first event missing", func(o *OldClaim) { o.Record = []events.Event{{Seq: 3, Kind: "publish-resources"}} }, "void"},
		{"not recorded, the first event missing, Pod stays Terminating", func(o *OldClaim) {
			o.Record, o.Gone = []events.Event{{Seq: 3, Kind: "publish-resources"}}, false
		}, "fail"},
		{"journal not read", func(o *OldClaim) { o.Journal = "" }, "void"},
		{"journal starts late", func(o *OldClaim) { o.Start = unprepareStart.Add(-2 * time.Minute) }, "void"},
		{"journal ends early", func(o *OldClaim) { o.End = unprepareEnd.Add(time.Minute) }, "void"},
		{"no Unprepare call of the claim", func(o *OldClaim) { o.Journal = unprepareJournal("b9cec4c4-0000-4000-8000-000000000002", "  ", "") }, "void"},
	} {
		o := released()
		c.change(&o)
		if got := UnprepareAfterCorrupt(o); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
}

func TestStaleHolder(t *testing.T) {
	const old, taker = "7a1c3e0a-1da5-4584-a4be-c1546b607098", "b9cec4c4-0000-4000-8000-000000000002"
	result := func(kind, claim, field, value string) events.Event {
		b, _ := json.Marshal(map[string]string{"claim": claim, field: value})
		return events.Event{Kind: kind, Data: b}
	}
	refused := result("prepare-result", taker, "error", "BlockHeld: "+blockA+" is held by claim "+old)
	unprepared := result("unprepare-result", old, "error", "")
	prepared := result("prepare-result", taker, "cdiID", "dra.voip/endpoint=claim-"+taker)
	for _, c := range []struct {
		name   string
		record []events.Event
		lost   int // the event that is missing, from 1
		want   runjson.JudgmentResult
	}{
		{"held until kubelet's Unprepare", []events.Event{refused, unprepared, blockState(0, blockA, "Cleaning"), prepared}, 0, "holds"},
		{"held, never released", []events.Event{refused, refused}, 0, "fail"},
		{"prepared first", []events.Event{prepared, unprepared}, 0, "fail"},
		{"relay ended, still held", []events.Event{blockState(0, blockA, "Cleaning"), blockState(0, blockA, "Cooling"), refused, unprepared}, 0, "holds"},
		{"freed at start", []events.Event{blockState(0, blockA, "Available"), refused, unprepared}, 0, "fail"},
		{"no Prepare before the Unprepare", []events.Event{unprepared, refused}, 0, "void"},
		{"refused for another reason", []events.Event{result("prepare-result", taker, "error", "not one allocated device"), unprepared}, 0, "void"},
		{"event missing", []events.Event{refused, refused, unprepared}, 1, "void"},
		{"prepared first, then an event missing", []events.Event{prepared, refused, unprepared}, 2, "fail"},
		{"released in a missing event, then prepared", []events.Event{refused, unprepared, prepared}, 2, "void"},
	} {
		for i := range c.record {
			c.record[i].Seq = uint64(i + 1)
		}
		if c.lost > 0 {
			c.record = slices.Delete(c.record, c.lost-1, c.lost)
		}
		if got := StaleHolder(Stale{c.record, blockA, old, taker, 3}); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
	// A fault that did not fire voids the variant, whatever the record.
	unfired := []events.Event{refused, refused}
	for i := range unfired {
		unfired[i].Seq = uint64(i + 1)
	}
	if got := StaleHolder(Stale{unfired, blockA, old, taker, 0}); got.Result != "void" {
		t.Errorf("fault never fired: %s %q, want void", got.Result, got.Reasons)
	}
}

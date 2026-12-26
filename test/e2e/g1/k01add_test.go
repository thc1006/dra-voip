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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// added returns an *-add branch that holds: worker gets a1 beside a0,
// relay-3 runs there with a1, and relay-1 and relay-2 keep theirs.
func added() Added {
	a := Added{Node: "worker",
		SlicesBefore: []resourceapi.ResourceSlice{slice("worker", "pool-a", "a0"), slice("worker2", "pool-b", "b0")},
		SlicesAfter:  []resourceapi.ResourceSlice{slice("worker", "pool-a", "a0", "a1"), slice("worker2", "pool-b", "b0")},
		Watched:      []resourceapi.ResourceSlice{slice("worker", "pool-a", "a0"), slice("worker", "pool-a", "a0", "a1")},
		Whole:        true,
		Before:       []Relay{running("relay-1", "pool-a", "a0"), running("relay-2", "pool-b", "b0")},
		Endpoints:    [2]map[string]string{{"relay-1": "1", "relay-2": "2"}, {"relay-1": "1", "relay-2": "2"}},
		Waiter:       running("relay-3", "pool-a", "a1"),
		Record:       record("block-state", `{"block":"a1","from":"","to":"Available"}`)}
	a.After = append([]Relay(nil), a.Before...)
	a.Waiter.Pod.Spec.NodeName = "worker"
	a.Waiter.Pod.Status.Phase = corev1.PodRunning
	a.Waiter.Pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	return a
}

// published returns a record that publishes each of devices in turn and
// makes a1 Available.
func published(devices ...string) []events.Event {
	var kv []string
	for _, d := range devices {
		kv = append(kv, "publish-resources", `{"devices":`+d+`}`)
	}
	return record(append(kv, "block-state", `{"block":"a1","from":"","to":"Available"}`)...)
}

func TestAdd(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Added)
		want   runjson.JudgmentResult
	}{
		{"one block added", func(*Added) {}, "holds"},
		{"no new device", func(a *Added) { a.SlicesAfter[0] = slice("worker", "pool-a", "a0") }, "fail"},
		{"a device renamed", func(a *Added) { a.SlicesAfter[0] = slice("worker", "pool-a", "a2", "a1") }, "fail"},
		{"new device first published tainted", func(a *Added) {
			a.Watched[1].Spec.Devices[1].Taints = []resourceapi.DeviceTaint{{Key: "k", Effect: resourceapi.DeviceTaintEffectNoSchedule}}
		}, "fail"},
		{"new device first untainted, then Starting", func(a *Added) {
			s := *a.Watched[1].DeepCopy()
			s.Spec.Devices[1].Taints = []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: "Starting", Effect: resourceapi.DeviceTaintEffectNoSchedule}}
			a.Watched = append(a.Watched, s)
		}, "holds"},
		{"new device Starting once relay-3 has it", func(a *Added) {
			a.SlicesAfter[0].Spec.Devices[1].Taints = []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: "Starting", Effect: resourceapi.DeviceTaintEffectNoSchedule}}
		}, "holds"},
		{"never Available", func(a *Added) { a.Record = record("register", `{}`) }, "fail"},
		{"never Available, an event missing", func(a *Added) { a.Record[0] = events.Event{Seq: 2, Kind: "register"} }, "void"},
		{"never Available, an event missing, relay-3 not Ready", func(a *Added) {
			a.Record[0], a.Waiter.Pod.Status.Conditions = events.Event{Seq: 2, Kind: "register"}, nil
		}, "fail"},
		{"relay-3 on the old device", func(a *Added) { a.Waiter = running("relay-3", "pool-a", "a0") }, "fail"},
		{"relay-3 not Ready", func(a *Added) { a.Waiter.Pod.Status.Conditions = nil }, "fail"},
		{"relay-1 moved", func(a *Added) { a.After[0] = running("relay-1", "pool-a", "a1") }, "fail"},
		{"relay-2 rewritten", func(a *Added) { a.Endpoints[1]["relay-2"] = "9" }, "fail"},
		{"running relays not measured", func(a *Added) { a.Before, a.After, a.Endpoints = nil, nil, [2]map[string]string{} }, "void"},
		{"relay-2's endpoint.json not hashed after", func(a *Added) { delete(a.Endpoints[1], "relay-2") }, "void"},
		{"relay-2 not measured before or after", func(a *Added) {
			a.Before, a.After = a.Before[:1], a.After[:1]
			delete(a.Endpoints[0], "relay-2")
			delete(a.Endpoints[1], "relay-2")
		}, "void"},
		{"slices before not measured", func(a *Added) { a.SlicesBefore = nil }, "void"},
		{"no event record", func(a *Added) { a.Record = nil }, "void"},
		{"slice watch broke", func(a *Added) { a.Whole = false }, "void"},
		{"slice watch broke, relay-2 rewritten", func(a *Added) { a.Whole, a.Endpoints[1]["relay-2"] = false, "9" }, "fail"},
		{"slice watch broke before the new device", func(a *Added) { a.Whole, a.Watched = false, nil }, "void"},
		{"slice watch broke before the new device, recorded with a taint first", func(a *Added) {
			a.Whole, a.Watched, a.Record = false, nil, published(`{"a0":""}`, `{"a0":"","a1":"dra.voip/state=Starting:NoSchedule"}`)
		}, "fail"},
		{"slice watch broke before the new device, recorded without a taint first", func(a *Added) {
			a.Whole, a.Watched, a.Record = false, nil, published(`{"a0":""}`, `{"a0":"","a1":""}`, `{"a0":"","a1":"dra.voip/state=Starting:NoSchedule"}`)
		}, "void"},
		{"slice watch broke before the new device, record from after it was published", func(a *Added) {
			a.Whole, a.Watched, a.Record = false, nil, published(`{"a0":"","a1":"dra.voip/state=Starting:NoSchedule"}`)
		}, "void"},
		{"slice watch broke before the new device, record with a gap", func(a *Added) {
			a.Whole, a.Watched, a.Record = false, nil, published(`{"a0":""}`, `{"a0":""}`, `{"a0":"","a1":"dra.voip/state=Starting:NoSchedule"}`)
			a.Record = slices.Delete(a.Record, 1, 2)
		}, "void"},
		{"slice watch never saw the new device", func(a *Added) { a.Watched = a.Watched[:1] }, "void"},
	} {
		a := added()
		tc.change(&a)
		if o := Add(a); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

// TestAddOnKind judges the slices of rev-add on kind: in 4-added.json
// relay-3 already runs with the new device, so it is Starting and
// tainted, unlike its first version, which the node published at
// event 16 when the block turned Available.
func TestAddOnKind(t *testing.T) {
	const node, block = "dravoip-g1-e2e-worker2", "ep-1867ce6676e7e26f5019f8d4"
	var lists [2]resourceapi.ResourceSliceList
	for i, step := range []string{"3-pending", "4-added"} {
		b, err := os.ReadFile(filepath.Join("testdata", "k01-rev-add-"+step+".json"))
		if err == nil {
			err = json.Unmarshal(b, &lists[i])
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	i := slices.IndexFunc(lists[1].Items, func(s resourceapi.ResourceSlice) bool { return *s.Spec.NodeName == node })
	first := *lists[1].Items[i].DeepCopy()
	for j := range first.Spec.Devices {
		if first.Spec.Devices[j].Name == block {
			first.Spec.Devices[j].Taints = nil
		}
	}
	a := added()
	a.Node, a.SlicesBefore, a.SlicesAfter = node, lists[0].Items, lists[1].Items
	a.Watched = slices.Concat(lists[0].Items, []resourceapi.ResourceSlice{first, lists[1].Items[i]})
	a.Waiter.Pod.Spec.NodeName = node
	a.Waiter.Claim.Status.Allocation.Devices.Results[0].Device = block
	a.Record = record("block-state", `{"block":"`+block+`","from":"","to":"Available"}`)
	if o := Add(a); o.Result != "holds" {
		t.Errorf("got %s %q, want holds", o.Result, o.Reasons)
	}
}

func TestNextBlock(t *testing.T) {
	// Two workers with a block each, made as the demo makes them.
	var records []v1alpha1.EndpointOwnership
	var existing []endpoint.Placed
	for i, w := range []struct{ node, ip string }{{"worker", "10.89.3.2"}, {"worker2", "10.89.3.3"}} {
		spec := v1alpha1.EndpointOwnershipSpec{Realm: "demo", LocalIP: w.ip, IPFamily: "IPv4", Owners: []v1alpha1.Owner{{NodeName: w.node}}}
		e := v1alpha1.BlockEntry{AdvertisedIP: w.ip, MediaFirst: 20000, MediaLast: 20255, KamailioSetID: int32(i + 1), Authority: "dra",
			GateIngress:  v1alpha1.ListenerSpec{Transport: "UDP", BindIP: w.ip, Port: 25001},
			RelayBackend: v1alpha1.ListenerSpec{Transport: "TCP", BindIP: "127.0.0.1", Port: 26001}}
		b, _ := endpoint.ParseBlockEntry(spec, e) // fails only for the name, not set yet
		e.Name = endpoint.DeviceName(b)
		spec.Blocks = []v1alpha1.BlockEntry{e}
		records = append(records, v1alpha1.EndpointOwnership{Spec: spec})
		existing = append(existing, endpoint.Placed{Node: w.node, Name: e.Name, Block: b})
	}
	next, err := NextBlock(records[0], records)
	if err != nil {
		t.Fatal(err)
	}
	b, err := endpoint.ParseBlockEntry(records[0].Spec, next)
	if err != nil || next.MediaFirst != 20256 || next.MediaLast != 20511 || next.GateIngress.Port != 25002 || next.RelayBackend.Port != 26002 {
		t.Errorf("got %+v, %v; want ports 20256 to 20511, 25002 and 26002 under its name", next, err)
	}
	if cs := endpoint.Collisions(existing, nil, endpoint.Placed{Node: "worker", Name: next.Name, Block: b}); len(cs) > 0 {
		t.Errorf("%s collides: %v", next.Name, cs)
	}
	if _, err := NextBlock(v1alpha1.EndpointOwnership{}, records); err == nil {
		t.Error("a record without blocks: no error")
	}
}

// TestAddOrder has devices that came and went: the reasons name them in the
// same order each time.
func TestAddOrder(t *testing.T) {
	a := added()
	a.SlicesBefore[0] = slice("worker", "pool-a", "a3", "a0", "a2", "a1")
	a.SlicesAfter[0] = slice("worker", "pool-a", "a7", "a5", "a6", "a4")
	want := Add(a).Reasons
	if len(want) != 5 || !strings.Contains(string(want[4]), "[a4 a5 a6 a7]") {
		t.Errorf("got %q, want four devices gone and a4 to a7 new", want)
	}
	for range 20 {
		if got := Add(a).Reasons; !slices.Equal(got, want) {
			t.Fatalf("got %q, then %q", want, got)
		}
	}
}

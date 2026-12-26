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
	"slices"
	"testing"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// bound returns a relay on node with device d of pool p, bound to the
// gateIngress 10.0.0.<ip>:5060 while its claim was prepared, as its
// node's record shows.
func bound(name, node, p, d, ip string) Bound {
	b := Bound{Relay: running(name, p, d)}
	b.Pod.Spec.NodeName = node
	b.Claim.UID = b.Pod.UID + "-claim"
	b.Claim.Status.Allocation.Devices.Results[0].Driver = "dra.voip"
	b.Endpoint = files.Endpoint{ClaimUID: string(b.Claim.UID), DeviceName: d,
		GateIngress:  files.EndpointListener{BindIP: "10.0.0." + ip, Port: 5060, Transport: "UDP"},
		RelayBackend: files.EndpointListener{BindIP: "127.0.0.1", Port: 2223, Transport: "TCP"}}
	b.Record = record("prepare-result", `{"claim":"`+string(b.Claim.UID)+`","cdiID":"dra.voip/endpoint=claim-1"}`,
		"socket-set", `{"block":"`+d+`","sockets":[{"proto":1,"local":"10.0.0.`+ip+`:5060","inode":7,"pidNSs":[9]}]}`)
	return b
}

func slice(node, p string, devices ...string) resourceapi.ResourceSlice {
	s := resourceapi.ResourceSlice{Spec: resourceapi.ResourceSliceSpec{Driver: "dra.voip", Pool: resourceapi.ResourcePool{Name: p}, NodeName: new(node)}}
	for _, d := range devices {
		s.Spec.Devices = append(s.Spec.Devices, resourceapi.Device{Name: d})
	}
	return s
}

func TestConsistency(t *testing.T) {
	published := []resourceapi.ResourceSlice{slice("worker", "pool-a", "a0"), slice("worker2", "pool-b", "b0")}
	for _, tc := range []struct {
		name   string
		change func(*Bound)
		want   runjson.JudgmentResult
	}{
		{"one chain", func(*Bound) {}, "holds"},
		{"Pod on another node", func(b *Bound) { b.Pod.Spec.NodeName = "worker2" }, "fail"},
		{"endpoint.json of another claim", func(b *Bound) { b.Endpoint.ClaimUID = "other" }, "fail"},
		{"endpoint.json of another device", func(b *Bound) { b.Endpoint.DeviceName = "b0" }, "fail"},
		{"gateIngress not seen bound", func(b *Bound) { b.Record = record("register", `{}`) }, "fail"},
		{"no events", func(b *Bound) { b.Record = nil }, "void"},
		{"no events, endpoint.json of another claim", func(b *Bound) { b.Record, b.Endpoint.ClaimUID = nil, "other" }, "fail"},
		{"gateIngress not seen bound, an event missing", func(b *Bound) { b.Record[1] = events.Event{Seq: 3, Kind: "publish-resources"} }, "void"},
		{"gateIngress not seen bound, dra-voip-node killed", func(b *Bound) { b.Record[1] = events.Event{Seq: 1, Kind: "register"} }, "void"},
		{"gateIngress seen bound, a later event missing", func(b *Bound) {
			b.Record = append(b.Record, events.Event{Seq: 4, Kind: "publish-resources"})
		}, "holds"},
		{"gateIngress seen bound, dra-voip-node killed before the claim", func(b *Bound) {
			b.Record = append(record("register", `{}`), b.Record...)
		}, "holds"},
		{"gateIngress bound after a missing event", func(b *Bound) { b.Record[1].Seq = 3 }, "void"},
		{"gateIngress bound after the claim's unprepare", func(b *Bound) {
			b.Record = slices.Insert(b.Record, 1, events.Event{Seq: 2, Kind: "unprepare", Data: json.RawMessage(`{"claims":["` + string(b.Claim.UID) + `"]}`)})
			b.Record[2].Seq = 3
		}, "fail"},
		{"bound over TCP", func(b *Bound) { b.Endpoint.GateIngress.Transport = "TCP" }, "fail"},
	} {
		relays := []Bound{bound("relay-1", "worker", "pool-a", "a0", "2"), bound("relay-2", "worker2", "pool-b", "b0", "3")}
		tc.change(&relays[0])
		if o := Consistency(relays, published); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestNoDupTuple(t *testing.T) {
	// Both bind relayBackend on loopback, each on its own node.
	relays := []Bound{bound("relay-1", "worker", "pool-a", "a0", "2"), bound("relay-2", "worker2", "pool-b", "b0", "3")}
	if o := NoDupTuple(relays); o.Result != "holds" {
		t.Errorf("two nodes: got %s %q", o.Result, o.Reasons)
	}
	relays[1].Pod.Spec.NodeName = "worker"
	if o := NoDupTuple(relays); o.Result != "fail" {
		t.Errorf("one relayBackend twice on a node: got %s, want fail", o.Result)
	}
}

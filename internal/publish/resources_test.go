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

package publish

import (
	"fmt"
	"testing"
	"time"

	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/dynamic-resource-allocation/resourceslice"

	"github.com/thc1006/dra-voip/pkg/endpoint"
)

const node = "worker-a"

// entry is block i on 10.77.0.10, in state.
func entry(t *testing.T, i int, state string) Entry {
	t.Helper()
	first := int64(20000 + 256*i)
	b, err := endpoint.ParseBlock(endpoint.RawBlock{
		Realm: "lab", LocalIP: "10.77.0.10", AdvertisedIP: "192.0.2.10",
		MediaFirst: first, MediaLast: first + 255,
		GateIngress:   endpoint.RawListener{Transport: "UDP", BindIP: "10.77.0.10", Port: int64(25001 + i)},
		RelayBackend:  endpoint.RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: int64(26001 + i)},
		KamailioSetID: 1, Authority: "dra",
	})
	if err != nil {
		t.Fatal(err)
	}
	return Entry{Name: endpoint.DeviceName(b), Block: b, State: state}
}

func TestPublishTaints(t *testing.T) {
	for _, c := range []struct {
		state  string
		frozen bool
		want   string // the taint's value, "" for none
	}{
		{"Available", false, ""},
		{"Available", true, "Frozen"},
		{"Prepared", false, "Prepared"},
		{"Starting", true, "Starting"},
		{"Cleaning", false, "Cleaning"},
		{"Cooling", false, "Cooling"},
		{"Quarantined", false, "Quarantined"},
	} {
		e := entry(t, 0, c.state)
		e.Frozen = c.frozen
		devs := Resources(node, []Entry{e}).Pools[node].Slices[0].Devices
		want := []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: c.want, Effect: resourceapi.DeviceTaintEffectNoSchedule}}
		if c.want == "" {
			want = nil
		}
		if got := devs[0].Taints; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s, frozen %v: taints %v, want %v", c.state, c.frozen, got, want)
		}
	}
}

func TestRetiredNotPublished(t *testing.T) {
	r := Resources(node, []Entry{entry(t, 0, "Retired"), entry(t, 1, "Available")})
	if s := r.Pools[node].Slices; len(s) != 1 || len(s[0].Devices) != 1 || s[0].Devices[0].Name != entry(t, 1, "").Name {
		t.Errorf("slices %+v", s)
	}
}

func TestNodePools(t *testing.T) {
	for _, n := range []int{0, 1, 64, 65, 128, 129} {
		var entries []Entry
		for i := range n {
			entries = append(entries, entry(t, i, "Available"))
		}
		slices := Resources(node, entries).Pools[node].Slices
		var names []string
		for i, s := range slices {
			if len(s.Devices) == 0 && n > 0 || len(s.Devices) > 64 || i < len(slices)-1 && len(s.Devices) != 64 {
				t.Errorf("%d blocks: slice %d has %d devices", n, i, len(s.Devices))
			}
			for _, d := range s.Devices {
				names = append(names, d.Name)
			}
		}
		if want := max(1, (n+63)/64); len(slices) != want || len(names) != n {
			t.Fatalf("%d blocks: %d slices, %d devices; want %d, %d", n, len(slices), len(names), want, n)
		}
		for i, name := range names {
			if name != entries[i].Name {
				t.Errorf("%d blocks: device %d is %s, want %s", n, i, name, entries[i].Name)
			}
		}
	}
}

// TestPublishedSliceRebuildsEndpointAndOwner publishes through the
// helper's slice controller and reads the slices back from the API.
func TestPublishedSliceRebuildsEndpointAndOwner(t *testing.T) {
	entries := []Entry{entry(t, 0, "Available"), entry(t, 1, "Prepared")}
	client := fake.NewClientset()
	res := Resources(node, entries)
	ctl, err := resourceslice.StartController(t.Context(), resourceslice.Options{
		DriverName: endpoint.DriverName, KubeClient: client, Resources: &res,
		Owner: &resourceslice.Owner{APIVersion: "v1", Kind: "Node", Name: node, UID: "4f1c"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ctl.Stop()
	var list *resourceapi.ResourceSliceList
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if list, err = client.ResourceV1().ResourceSlices().List(t.Context(), metav1.ListOptions{}); err != nil {
			t.Fatal(err)
		}
		if len(list.Items) > 0 || time.Now().After(deadline) {
			break
		}
	}
	if len(list.Items) != 1 {
		t.Fatalf("%d slices", len(list.Items))
	}
	s := list.Items[0]
	if s.Spec.Driver != endpoint.DriverName || s.Spec.Pool.Name != node || s.Spec.NodeName == nil || *s.Spec.NodeName != node {
		t.Errorf("slice spec %+v", s.Spec)
	}
	if len(s.Spec.Devices) != len(entries) {
		t.Fatalf("%d devices", len(s.Spec.Devices))
	}
	for i, d := range s.Spec.Devices {
		b, err := rebuild(d.Attributes)
		if err != nil || b != entries[i].Block || d.Name != endpoint.DeviceName(b) {
			t.Errorf("device %s rebuilds to %+v, %v; want %+v", d.Name, b, err, entries[i].Block)
		}
		if (len(d.Taints) > 0) != (entries[i].State != "Available") {
			t.Errorf("device %s in %s: taints %v", d.Name, entries[i].State, d.Taints)
		}
	}
}

// rebuild reads a block back from its attributes: the gate binds localIP
// over UDP, the backend 127.0.0.1 over TCP.
func rebuild(a map[resourceapi.QualifiedName]resourceapi.DeviceAttribute) (endpoint.Block, error) {
	str := func(n string) string { return *a[resourceapi.QualifiedName(n)].StringValue }
	num := func(n string) int64 { return *a[resourceapi.QualifiedName(n)].IntValue }
	return endpoint.ParseBlock(endpoint.RawBlock{
		Realm: str("realm"), LocalIP: str("localIP"), AdvertisedIP: str("advertisedIP"),
		MediaFirst: num("mediaFirst"), MediaLast: num("mediaLast"),
		GateIngress:   endpoint.RawListener{Transport: "UDP", BindIP: str("localIP"), Port: num("gateIngressPort")},
		RelayBackend:  endpoint.RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: num("relayBackendPort")},
		KamailioSetID: num("kamailioSetID"), Authority: str("authority"),
	})
}

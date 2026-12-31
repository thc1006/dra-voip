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
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// block is a block whose values a seed may draw: set, gate port and the
// first of its 64 media ports.
func block(name string, set int32, gate, media int64) v1alpha1.BlockEntry {
	return v1alpha1.BlockEntry{Name: name, KamailioSetID: set, MediaFirst: media, MediaLast: media + 63,
		GateIngress: v1alpha1.ListenerSpec{Port: int32(gate)}, RelayBackend: v1alpha1.ListenerSpec{Port: int32(gate + 10000)}}
}

func TestDrawn(t *testing.T) {
	eo := func(blocks ...v1alpha1.BlockEntry) v1alpha1.EndpointOwnership {
		return v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: "eo"}, Spec: v1alpha1.EndpointOwnershipSpec{Blocks: blocks}}
	}
	drawn := eo(block("b0", 1000, 16400, 1024), block("b1", 1101, 16401, 1088))
	backend := block("b1", 1101, 16401, 1088)
	backend.RelayBackend.Port = 26001
	for _, tc := range []struct {
		name string
		eos  []v1alpha1.EndpointOwnership
		want string // in the error; "" for none
	}{
		{name: "drawn", eos: []v1alpha1.EndpointOwnership{drawn, drawn}},
		{name: "none", want: "no EndpointOwnership"},
		{name: "one block", eos: []v1alpha1.EndpointOwnership{drawn, eo(block("b0", 1000, 16400, 1024))}, want: "eo has 1 blocks"},
		{name: "set 1", eos: []v1alpha1.EndpointOwnership{eo(block("b0", 1000, 16400, 1024), block("b1", 1, 16401, 1088))}, want: "block b1 has set 1,"},
		{name: "gate port", eos: []v1alpha1.EndpointOwnership{eo(block("b0", 1000, 25001, 1024), block("b1", 1101, 16401, 1088))}, want: "block b0 has set 1000, gate port 25001,"},
		{name: "backend port", eos: []v1alpha1.EndpointOwnership{eo(block("b0", 1000, 16400, 1024), backend)}, want: "backend port 26001"},
		{name: "media below", eos: []v1alpha1.EndpointOwnership{eo(block("b0", 1000, 16400, 19950), block("b1", 1101, 16401, 1088))}, want: "media ports 19950 to 20013"},
		{name: "media above", eos: []v1alpha1.EndpointOwnership{eo(block("b0", 1000, 16400, 20250), block("b1", 1101, 16401, 1088))}, want: "media ports 20250 to 20313"},
		{name: "media ending at 20000", eos: []v1alpha1.EndpointOwnership{eo(block("b0", 1000, 16400, 19937), block("b1", 1101, 16401, 1088))}, want: "media ports 19937 to 20000"},
		{name: "media starting at 20255", eos: []v1alpha1.EndpointOwnership{eo(block("b0", 1000, 16400, 20255), block("b1", 1101, 16401, 1088))}, want: "media ports 20255 to 20318"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Drawn(tc.eos)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Drawn() = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRelays(t *testing.T) {
	b0, b1 := block("b0", 1000, 16400, 1024), block("b1", 1101, 16401, 1088)
	b0.AdvertisedIP, b1.AdvertisedIP = "10.77.0.11", "10.77.0.12"
	eos := []v1alpha1.EndpointOwnership{{Spec: v1alpha1.EndpointOwnershipSpec{Blocks: []v1alpha1.BlockEntry{b0}}},
		{Spec: v1alpha1.EndpointOwnershipSpec{Blocks: []v1alpha1.BlockEntry{b1}}}}
	epoch := func(block string) v1alpha1.RelayEpoch {
		return v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Block: block, PodUID: "pod-" + block}}
	}
	got, err := Relays(topology.G0b(), eos, []v1alpha1.RelayEpoch{epoch("b1"), epoch("b0")})
	if err != nil {
		t.Fatal(err)
	}
	want := []topology.Relay{
		{Host: topology.Host{Name: "relay-2", IP: netip.MustParseAddr("10.77.0.12")}, SetID: 1101, NGPort: 16401, MediaMin: 1088, MediaMax: 1151, Backend: 26401, PodUID: "pod-b1"},
		{Host: topology.Host{Name: "relay-1", IP: netip.MustParseAddr("10.77.0.11")}, SetID: 1000, NGPort: 16400, MediaMin: 1024, MediaMax: 1087, Backend: 26400, PodUID: "pod-b0"},
	}
	if !slices.Equal(got.Relays, want) || got.Kamailio != topology.G0b().Kamailio || len(got.UAs) != len(topology.G0b().UAs) {
		t.Errorf("Relays() = %+v, want the UAs and Kamailio of G0b and relays %+v", got, want)
	}
	if want := map[string]int{"ua-a": 1000, "ua-b": 1000, "ua-c": 1101, "ua-d": 1101}; !maps.Equal(got.Sets, want) || !got.G2 {
		t.Errorf("Relays() sets %v, G2 %v; want %v and true", got.Sets, got.G2, want)
	}
	if _, err := Relays(topology.G0b(), eos, []v1alpha1.RelayEpoch{epoch("b9")}); err == nil || !strings.Contains(err.Error(), `block "b9"`) {
		t.Errorf("Relays() of a block of no EndpointOwnership = %v", err)
	}
	b0.AdvertisedIP = "10.77.0.99"
	eos[0].Spec.Blocks[0] = b0
	if _, err := Relays(topology.G0b(), eos, []v1alpha1.RelayEpoch{epoch("b0")}); err == nil || !strings.Contains(err.Error(), "has no relay") {
		t.Errorf("Relays() of a block on another address = %v", err)
	}
}

func TestOfOwner(t *testing.T) {
	eos := []v1alpha1.EndpointOwnership{{Spec: v1alpha1.EndpointOwnershipSpec{Owners: []v1alpha1.Owner{{Incarnation: 1}, {Incarnation: 2}},
		Blocks: []v1alpha1.BlockEntry{{Name: "b0"}, {Name: "b1"}}}}, {Spec: v1alpha1.EndpointOwnershipSpec{Blocks: []v1alpha1.BlockEntry{{Name: "c0"}}}}}
	epoch := func(block string, incarnation int64) v1alpha1.RelayEpoch {
		return v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Block: block, Incarnation: incarnation}}
	}
	// b9 stays, so that Relays reports it.
	got := OfOwner(eos, []v1alpha1.RelayEpoch{epoch("b0", 1), epoch("b1", 2), epoch("c0", 1), epoch("b9", 1)})
	var blocks []string
	for _, re := range got {
		blocks = append(blocks, re.Spec.Block)
	}
	if want := []string{"b1", "c0", "b9"}; !slices.Equal(blocks, want) {
		t.Errorf("OfOwner() = epochs of %q, want %q", blocks, want)
	}
}

func TestInService(t *testing.T) {
	eos := []v1alpha1.EndpointOwnership{{Spec: v1alpha1.EndpointOwnershipSpec{Blocks: []v1alpha1.BlockEntry{
		{Name: "b0", Retired: true}, {Name: "b1", Retired: true}, {Name: "b2"}}}}}
	epoch := func(block string) v1alpha1.RelayEpoch {
		return v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Block: block, PodUID: "pod-" + block}}
	}
	// b1's Pod still runs; b2 is not retired, so its epoch stays without one.
	got := InService(eos, []v1alpha1.RelayEpoch{epoch("b0"), epoch("b1"), epoch("b2")},
		[]corev1.Pod{{ObjectMeta: metav1.ObjectMeta{UID: "pod-b1"}}})
	var blocks []string
	for _, re := range got {
		blocks = append(blocks, re.Spec.Block)
	}
	if want := []string{"b1", "b2"}; !slices.Equal(blocks, want) {
		t.Errorf("InService() = epochs of %q, want %q", blocks, want)
	}
}

// Two relays on one worker, as in M04, share its address. The older one
// keeps the name, wherever it is in the list.
func TestRelaysOneAddress(t *testing.T) {
	b0, b1 := block("b0", 1000, 16400, 1024), block("b1", 1101, 16401, 1088)
	b0.AdvertisedIP, b1.AdvertisedIP = "10.77.0.11", "10.77.0.11"
	eos := []v1alpha1.EndpointOwnership{{Spec: v1alpha1.EndpointOwnershipSpec{Blocks: []v1alpha1.BlockEntry{b0, b1}}}}
	epoch := func(block string, created int64) v1alpha1.RelayEpoch {
		return v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.Unix(created, 0)}, Spec: v1alpha1.RelayEpochSpec{Block: block}}
	}
	epochs := []v1alpha1.RelayEpoch{epoch("b0", 2), epoch("b1", 1)}
	got, err := Relays(topology.G0b(), eos, epochs)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range got.Relays {
		names = append(names, r.Name)
		if vm, err := lab.G0b().HostOf(r.Name); err != nil || vm.Name != "worker-a" {
			t.Errorf("HostOf(%q) = %s, %v; want worker-a", r.Name, vm.Name, err)
		}
	}
	if want := []string{"relay-1", "relay-1-set-1000"}; !slices.Equal(names, want) {
		t.Errorf("Relays() named %q, want %q", names, want)
	}
	if want := map[string]int{"ua-a": 1101, "ua-b": 1101}; !maps.Equal(got.Sets, want) {
		t.Errorf("Relays() sets %v, want %v", got.Sets, want)
	}
}

func TestBlockTopologyErrors(t *testing.T) {
	elsewhere := block("b-1", 1000, 16400, 1024)
	elsewhere.AdvertisedIP = "10.77.0.99"
	list := func(blocks ...v1alpha1.BlockEntry) string {
		b, err := json.Marshal(v1alpha1.EndpointOwnershipList{Items: []v1alpha1.EndpointOwnership{{Spec: v1alpha1.EndpointOwnershipSpec{Blocks: blocks}}}})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for content, want := range map[string]string{"": "no such file", "{": "unexpected end", list(): "has no block", list(elsewhere): "has no relay"} {
		file := filepath.Join(t.TempDir(), "eos.json")
		if content != "" {
			if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := BlockTopology(file); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("BlockTopology() of %q = %v, %v; want an error with %q", content, got.Relays, err, want)
		}
	}
}

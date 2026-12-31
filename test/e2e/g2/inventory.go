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

// Package g2 checks the G2 path on a kind cluster.
package g2

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Drawn returns an error unless each of eos has more than one block and
// none of their blocks has the Kamailio set, gate port, backend port or
// media ports of the fixed inventory's first block, the ones other tests
// use. It does not draw the inventory again from the run's seed.
func Drawn(eos []v1alpha1.EndpointOwnership) error {
	if len(eos) == 0 {
		return errors.New("no EndpointOwnership")
	}
	var errs []error
	for _, eo := range eos {
		if len(eo.Spec.Blocks) < 2 {
			errs = append(errs, fmt.Errorf("%s has %d blocks, want more than one", eo.Name, len(eo.Spec.Blocks)))
		}
		for _, b := range eo.Spec.Blocks {
			if b.KamailioSetID == 1 || b.GateIngress.Port == 25001 || b.RelayBackend.Port == 26001 || b.MediaFirst <= 20255 && b.MediaLast >= 20000 {
				errs = append(errs, fmt.Errorf("%s block %s has set %d, gate port %d, backend port %d and media ports %d to %d: a fixed value",
					eo.Name, b.Name, b.KamailioSetID, b.GateIngress.Port, b.RelayBackend.Port, b.MediaFirst, b.MediaLast))
			}
		}
	}
	return errors.Join(errs...)
}

// OfOwner returns the epochs but those that began under an owner before
// the last one of their block's record, on the same machine too.
func OfOwner(eos []v1alpha1.EndpointOwnership, epochs []v1alpha1.RelayEpoch) []v1alpha1.RelayEpoch {
	return slices.DeleteFunc(slices.Clone(epochs), func(re v1alpha1.RelayEpoch) bool {
		return slices.ContainsFunc(eos, func(eo v1alpha1.EndpointOwnership) bool {
			n := len(eo.Spec.Owners)
			return n > 0 && re.Spec.Incarnation < eo.Spec.Owners[n-1].Incarnation &&
				slices.ContainsFunc(eo.Spec.Blocks, func(b v1alpha1.BlockEntry) bool { return b.Name == re.Spec.Block })
		})
	})
}

// InService returns the epochs but those of a retired block whose Pod is not
// among pods.
func InService(eos []v1alpha1.EndpointOwnership, epochs []v1alpha1.RelayEpoch, pods []corev1.Pod) []v1alpha1.RelayEpoch {
	return slices.DeleteFunc(slices.Clone(epochs), func(re v1alpha1.RelayEpoch) bool {
		retired := slices.ContainsFunc(eos, func(eo v1alpha1.EndpointOwnership) bool {
			return slices.ContainsFunc(eo.Spec.Blocks, func(b v1alpha1.BlockEntry) bool { return b.Name == re.Spec.Block && b.Retired })
		})
		return retired && !slices.ContainsFunc(pods, func(p corev1.Pod) bool { return string(p.UID) == re.Spec.PodUID })
	})
}

// Relays returns t with a relay for each of epochs in place of its own:
// at its block's address in eos, with the gate's port as its NG port and
// the block's media ports, backend port and set and the epoch's Pod UID,
// named as t's relay of that address, the oldest epoch's first; each later
// one there has "-set-" and its set after the name, as in relay-1-set-1101.
// Each UA keeps the relay of its name, with the new set, until a run's
// capture shows the relay Kamailio picked.
func Relays(t topology.Topology, eos []v1alpha1.EndpointOwnership, epochs []v1alpha1.RelayEpoch) (topology.Topology, error) {
	epochs = slices.Clone(epochs)
	slices.SortStableFunc(epochs, func(a, b v1alpha1.RelayEpoch) int { return a.CreationTimestamp.Compare(b.CreationTimestamp.Time) })
	var relays []topology.Relay
	for _, re := range epochs {
		b, err := BlockOf(eos, re)
		if err != nil {
			return topology.Topology{}, err
		}
		ip, err := netip.ParseAddr(b.AdvertisedIP)
		if err != nil {
			return topology.Topology{}, fmt.Errorf("block %s: %w", b.Name, err)
		}
		i := slices.IndexFunc(t.Relays, func(r topology.Relay) bool { return r.IP == ip })
		if i < 0 {
			return topology.Topology{}, fmt.Errorf("block %s is on %v, where %s has no relay", b.Name, ip, t.Network)
		}
		name := t.Relays[i].Name
		if slices.ContainsFunc(relays, func(r topology.Relay) bool { return r.Name == name }) {
			name = fmt.Sprintf("%s-set-%d", name, b.KamailioSetID)
		}
		relays = append(relays, topology.Relay{Host: topology.Host{Name: name, IP: ip}, SetID: int(b.KamailioSetID),
			NGPort: uint16(b.GateIngress.Port), MediaMin: uint16(b.MediaFirst), MediaMax: uint16(b.MediaLast), Backend: uint16(b.RelayBackend.Port), PodUID: re.Spec.PodUID})
	}
	sets := map[string]int{}
	for ua, set := range t.Sets {
		old, err := t.Relay(set)
		if err != nil {
			continue
		}
		if i := slices.IndexFunc(relays, func(r topology.Relay) bool { return r.Name == old.Name }); i >= 0 {
			sets[ua] = relays[i].SetID
		}
	}
	t.Relays, t.Sets, t.G2 = relays, sets, true
	return t, nil
}

// BlockTopology returns the lab's topology with a relay for each block of
// the EndpointOwnerships in file.
func BlockTopology(file string) (topology.Topology, error) {
	var eos v1alpha1.EndpointOwnershipList
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &eos)
	}
	if err != nil {
		return topology.Topology{}, fmt.Errorf("%s: %w", file, err)
	}
	var epochs []v1alpha1.RelayEpoch
	for _, eo := range eos.Items {
		for _, b := range eo.Spec.Blocks {
			epochs = append(epochs, v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Block: b.Name}})
		}
	}
	if len(epochs) == 0 {
		return topology.Topology{}, fmt.Errorf("%s has no block", file)
	}
	return Relays(topology.G0b(), eos.Items, epochs)
}

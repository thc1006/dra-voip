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
	"errors"
	"fmt"
	"path/filepath"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// OfferedKeys returns an error unless relay, which got Kamailio's first
// offer for the call that got an ok reply, is in the set of re and offer,
// that offer's string keys, carries re's Claim UID and epoch. The gate removes the dra-* keys
// before RTPengine, so only Kamailio's side of the gate shows them.
func OfferedKeys(relay topology.Relay, offer map[string]string, re v1alpha1.RelayEpoch) error {
	var errs []error
	if relay.SetID != int(re.Spec.SetID) {
		errs = append(errs, fmt.Errorf("the offer went to %s of set %d, not to set %d of RelayEpoch %s", relay.Name, relay.SetID, re.Spec.SetID, re.Name))
	}
	for _, k := range [][2]string{{"dra-claim-uid", re.Spec.ClaimUID}, {"dra-relay-epoch", re.Spec.Epoch}} {
		if offer[k[0]] != k[1] {
			errs = append(errs, fmt.Errorf("the offer to %s has %s %q, not %q", relay.Name, k[0], offer[k[0]], k[1]))
		}
	}
	return errors.Join(errs...)
}

// chosenOffer returns the topology of the formal run in call, the relay
// of the first offer for PathCall that got an ok reply in its bridge
// capture, and that offer's keys. Its error leaves out the run's path.
func chosenOffer(call string) (topology.Topology, topology.Relay, map[string]string, error) {
	var t topology.Topology
	err := readJSON(call, "topology.json", &t)
	var udps []capture.UDP
	if err == nil {
		udps, _, err = capture.ReadUDP(filepath.Join(call, "capture", "bridge.pcap"))
	}
	if err != nil {
		return t, topology.Relay{}, nil, errors.New(g0a.MaskText(call, err.Error()))
	}
	r, offer, err := g0a.ChosenRelay(udps, t, PathCall)
	return t, r, offer, err
}

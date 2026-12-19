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
	"fmt"
	"net/netip"
	"strings"
	"testing"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// allocation is the cluster of a lab check run at its call, which
// testdata/m21 holds: relay-1 of set 390960 took the offer.
type allocation struct {
	relay  topology.Relay
	offer  map[string]string
	eos    v1alpha1.EndpointOwnershipList
	epochs v1alpha1.RelayEpochList
	sas    v1alpha1.SetAuthorityList
	claims resourceapi.ResourceClaimList
}

func lab5aAllocation(t *testing.T) allocation {
	t.Helper()
	a := allocation{
		relay: topology.Relay{Host: topology.Host{Name: "relay-1", IP: netip.MustParseAddr("10.77.0.11")}, SetID: 390960, NGPort: 16450},
		offer: map[string]string{"dra-claim-uid": "2b56ae6c-a273-4b82-a384-a0d5e5449128", "dra-relay-epoch": "bd84b48c13d892e0dfbd4010cffde4df"},
	}
	for name, v := range map[string]any{"endpointownerships.json": &a.eos, "relayepochs-at-call.json": &a.epochs,
		"setauthorities-at-call.json": &a.sas, "resourceclaims-at-call.json": &a.claims} {
		if err := readJSON("testdata/m21", name, v); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

func TestAllocatedAndRegistered(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*allocation)
		want   string // in the error of allocated or else of registered
	}{
		{"holds", func(*allocation) {}, ""},
		{"no RelayEpoch of the claim", func(a *allocation) { a.offer["dra-claim-uid"] = "u2" }, `0 RelayEpochs have the offer's claim "u2"`},
		{"two RelayEpochs of the claim", func(a *allocation) { a.epochs.Items[0].Spec.ClaimUID = a.offer["dra-claim-uid"] }, "2 RelayEpochs"},
		{"another epoch", func(a *allocation) { a.offer["dra-relay-epoch"] = "e2" }, `the offer has epoch "e2"`},
		{"no block", func(a *allocation) { a.eos.Items = a.eos.Items[1:] }, "no EndpointOwnership has block"},
		{"no ResourceClaim", func(a *allocation) { a.claims.Items = a.claims.Items[:1] }, `not one ResourceClaim has UID "2b56ae6c`},
		{"two ResourceClaims of the UID", func(a *allocation) { a.claims.Items[0].UID = a.claims.Items[1].UID }, "not one ResourceClaim"},
		{"not allocated", func(a *allocation) { a.claims.Items[1].Status.Allocation = nil }, "was allocated [] of dra.voip"},
		{"another block allocated", func(a *allocation) { a.claims.Items[1].Status.Allocation.Devices.Results[0].Device = "ep-x" }, `allocated ["ep-x"]`},
		{"a device of another driver", func(a *allocation) { a.claims.Items[1].Status.Allocation.Devices.Results[0].Driver = "gpu.example.com" }, "allocated []"},
		{"a second block allocated", func(a *allocation) {
			r := &a.claims.Items[1].Status.Allocation.Devices.Results
			*r = append(*r, resourceapi.DeviceRequestAllocationResult{Driver: "dra.voip", Device: "ep-x"})
		}, `allocated ["ep-2dd21ac7c0c2b2878d6eb960" "ep-x"]`},
		{"the other relay's gate", func(a *allocation) { a.relay.IP = netip.MustParseAddr("10.77.0.12") }, "not to 10.77.0.11:16450, the gate of block"},
		{"another gate port", func(a *allocation) { a.relay.NGPort = 16424 }, "not to 10.77.0.11:16450"},
		{"another set", func(a *allocation) { a.relay.SetID = 382159 }, "the offer went to set 382159"},
		{"the epoch of another set", func(a *allocation) { a.epochs.Items[1].Spec.SetID = 382159 }, "RelayEpoch re-6b58d21a5e0975c2c0b0d080234dbbe5de58c2e7 has set 382159"},
		{"no SetAuthority", func(a *allocation) { a.sas.Items = a.sas.Items[2:] }, "no SetAuthority has set 390960"},
		{"another member", func(a *allocation) { a.sas.Items[1].Spec.Member = "udp:10.77.0.11:16424" }, `set-390960 has member "udp:10.77.0.11:16424"`},
		{"another claim", func(a *allocation) { a.sas.Items[1].Spec.ClaimUID = "u2" }, `set-390960 has claim "u2"`},
		{"another epoch registered", func(a *allocation) { a.sas.Items[1].Spec.Epoch = "e2" }, `epoch "e2"`},
		{"not a candidate", func(a *allocation) { a.sas.Items[1].Spec.Candidate = false }, "candidate false"},
		{"two sets of the claim", func(a *allocation) { a.sas.Items[0].Spec.ClaimUID = a.offer["dra-claim-uid"] }, "set-382159 of set 382159 has claim"},
		{"not read back", func(a *allocation) { a.sas.Items[1].Status.ReadBack = "Mismatched" }, `read back "Mismatched"`},
		{"an older term read back", func(a *allocation) { a.sas.Items[1].Status.Term = 1 }, "at term 1, revision 3"},
		{"an older revision read back", func(a *allocation) { a.sas.Items[1].Status.Revision = 2 }, "at term 2, revision 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := lab5aAllocation(t)
			tc.change(&a)
			re, b, err := allocated(a.relay, a.offer, a.eos.Items, a.epochs.Items, a.claims.Items)
			if err == nil {
				err = registered(re, b, a.sas.Items)
			}
			if got := fmt.Sprint(err); tc.want == "" && err != nil || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("error %q, want %q", got, tc.want)
			}
		})
	}
}

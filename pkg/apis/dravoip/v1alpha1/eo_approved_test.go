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

package v1alpha1

import (
	"testing"

	"k8s.io/apimachinery/pkg/util/validation/field"
)

const msgAdvertised = "advertisedIP must be a canonical IPv4 address other than 0.0.0.0"

func TestEOApprovedFields(t *testing.T) {
	invalid, ok := field.ErrorTypeInvalid, field.ErrorType("")
	checkFields(t, eoCRD, lab, []fieldCase{
		{"realm with a hyphen", "spec.realm", "lab-1", ok, ""},
		{"realm in upper case", "spec.realm", "Lab", invalid, ""},
		{"realm with a space", "spec.realm", "la b", invalid, ""},
		{"realm with an underscore", "spec.realm", "la_b", invalid, ""},
		{"realm starting with a hyphen", "spec.realm", "-lab", invalid, ""},
		{"realm ending with a hyphen", "spec.realm", "lab-", invalid, ""},
		{"set id 2147483647", "spec.blocks.0.kamailioSetID", int64(2147483647), ok, ""},
		{"set id 2147483648", "spec.blocks.0.kamailioSetID", int64(2147483648), invalid, ""},
		{"gate port 0", "spec.blocks.0.gateIngress.port", int64(0), invalid, ""},
		{"gate port 1", "spec.blocks.0.gateIngress.port", int64(1), ok, ""},
		{"gate port 65535", "spec.blocks.0.gateIngress.port", int64(65535), ok, ""},
		{"gate port 65536", "spec.blocks.0.gateIngress.port", int64(65536), invalid, ""},
		{"backend port 0", "spec.blocks.0.relayBackend.port", int64(0), invalid, ""},
		{"backend port 1", "spec.blocks.0.relayBackend.port", int64(1), ok, ""},
		{"backend port 65535", "spec.blocks.0.relayBackend.port", int64(65535), ok, ""},
		{"backend port 65536", "spec.blocks.0.relayBackend.port", int64(65536), invalid, ""},
	})
}

func TestEOApprovedAddresses(t *testing.T) {
	adv := func(ip string) func(*EndpointOwnership) {
		return func(e *EndpointOwnership) { e.Spec.Blocks[0].AdvertisedIP = ip }
	}
	cases := []ruleCase[EndpointOwnership]{
		{"public advertisedIP", nil, adv("192.0.2.11"), msgAdvertised, false},
		{"no blocks", nil, func(e *EndpointOwnership) { e.Spec.Blocks = nil }, msgAdvertised, false},
		{"unspecified localIP", nil, func(e *EndpointOwnership) { e.Spec.LocalIP = "0.0.0.0" }, msgLocalIP, true},
	}
	for _, ip := range []string{"0.0.0.0", "2001:db8::1", "::ffff:1.2.3.4", "10.77.0.011", "not-an-ip"} {
		cases = append(cases, ruleCase[EndpointOwnership]{"advertisedIP " + ip, nil, adv(ip), msgAdvertised, true})
	}
	runRules(t, eoCRD, lab, cases)
}

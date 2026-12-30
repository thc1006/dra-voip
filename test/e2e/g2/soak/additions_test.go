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

package soak

import (
	"strings"
	"testing"
)

// record is a list of node w1's EndpointOwnership with blocks.
func record(blocks ...string) string {
	return `{"items":[{"metadata":{"name":"demo.w1"},"spec":{"owners":[{"nodeName":"w1"}],"blocks":[` + strings.Join(blocks, ",") + `]}}]}`
}

const (
	b1 = `{"name":"b1","mediaFirst":2000,"mediaLast":2063,"gateIngress":{"port":3001},"relayBackend":{"port":3002}}`
	b2 = `{"name":"b2","mediaFirst":2064,"mediaLast":2127}`
)

func additionFiles(_ *testing.T, f files) {
	device := func(names string) string {
		return `{"items":[{"spec":{"driver":"dra.voip","nodeName":"w1","devices":[` + names + `]}}]}`
	}
	f["additions/1/block.txt"] = "b2\n"
	for _, when := range []string{"before", "after"} {
		d := "additions/1/" + when + "/"
		f[d+"endpointownerships.json"], f[d+"resourceslices.json"] = record(b1), device(`{"name":"b1"}`)
		f[d+"relayepochs.json"] = `{"items":[{"metadata":{"name":"re-u1"},"spec":{"node":"w1","block":"b1","claimUID":"u1","epoch":"e-u1"},"status":{"node":{"phase":"Registrable"}}}]}`
		f[d+"pods.json"] = `{"items":[{"metadata":{"name":"relay-1","uid":"p"},"status":{"containerStatuses":[{"name":"relay","containerID":"c1"}]}}]}`
		f[d+"endpoints.txt"] = "aa  /var/lib/dra-voip/claims/u1/endpoint.json\n"
	}
	f["additions/1/after/endpointownerships.json"] = record(b1, b2)
	f["additions/1/after/resourceslices.json"] = device(`{"name":"b1"},{"name":"b2"}`)
}

func TestAdditions(t *testing.T) {
	for _, tc := range []runCase{
		{name: "an old block changed", change: replace("additions/1/after/endpointownerships.json", `"mediaFirst":2000`, `"mediaFirst":2001`),
			kind: "soak-additions", result: "fail", want: "addition 1 changed the blocks of record demo.w1"},
		{name: "an old device gone", change: replace("additions/1/after/resourceslices.json", `{"name":"b1"},`, ""),
			kind: "soak-additions", result: "fail", want: "device b1 is gone"},
		{name: "a serving block's device tainted", change: replace("additions/1/after/resourceslices.json", `{"name":"b1"}`, `{"name":"b1","taints":[{"key":"k","effect":"NoSchedule"}]}`),
			kind: "soak-additions", result: "fail", want: "device b1 had taints"},
		{name: "an epoch replaced", change: replace("additions/1/after/relayepochs.json", `"epoch":"e-u1"`, `"epoch":"e-x"`),
			kind: "soak-additions", result: "fail", want: "changed RelayEpoch re-u1"},
		{name: "an endpoint file changed", change: replace("additions/1/after/endpoints.txt", "aa", "bb"),
			kind: "soak-additions", result: "fail", want: "changed the endpoint file"},
		{name: "a relay restarted", change: replace("additions/1/after/pods.json", "c1", "c2"),
			kind: "soak-additions", result: "fail", want: "restarted or removed Pod relay-1"},
		{name: "no endpoint file read before", change: func(f files) { f["additions/1/before/endpoints.txt"] = "" },
			kind: "soak-additions", result: "void", want: "no endpoint file of RelayEpoch re-u1 before it"},
		{name: "a snapshot missing", change: remove("additions/1/after/pods.json"), kind: "soak-additions", result: "void", want: "after/pods.json"},
	} {
		t.Run(tc.name, tc.run)
	}
}

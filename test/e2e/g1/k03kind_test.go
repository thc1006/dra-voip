//go:build e2e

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

import "time"

// k03 runs K03: relay-1 and relay-2 are listed in voip-ns1 without an
// affinity, so each needs a claim of its own and a worker's block.
func (k *caseRun) k03(string) []Observation {
	k.inventory()
	if _, err := k.c.kubectl("create", "configmap", "voip-relays", "-n", "voip-ns1"); err != nil {
		k.t.Fatal(err)
	}
	made := []Made{k.list("voip-ns1", "relay-1", "", map[string]string{"relay-1": ""})}
	made = append(made, k.list("voip-ns1", "relay-2", "", map[string]string{"relay-1": "", "relay-2": ""}))
	var relays []Relay
	for _, m := range made {
		if m.Pod == nil {
			continue
		}
		var r Relay
		claimed := false
		waitFor(60*time.Second, func() bool { r, claimed = k.relay("voip-ns1", m.Name); return claimed })
		if !claimed {
			relays = append(relays, Relay{Pod: *m.Pod})
			continue
		}
		waitFor(300*time.Second, func() bool { r, _ = k.relay("voip-ns1", m.Name); return r.Claim.Status.Allocation != nil })
		relays = append(relays, r)
	}
	k.snapshot("1-claimed")
	k.logs()
	return []Observation{Distinct(made, relays)}
}

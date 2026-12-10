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

package main

import (
	"slices"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// itemTopology is the G0a topology a run of it is judged on: in
// crosstalk same-relay both calls use relay-1, and in the wrong
// advertised IP variants relay-1 has the address it put in the SDP.
func itemTopology(it baseline.Item) topology.Topology {
	t := topology.G0a()
	switch it.Variant {
	case "same-relay":
		return kamailiocfg.Variant{SameRelay: true}.Topology(t)
	case "wrong-advertised-ip", "wrong-ip-no-auto-rec":
		i := slices.IndexFunc(t.Relays, func(x topology.Relay) bool { return x.Name == "relay-1" })
		t.Relays[i].IP = g0a.WrongAdvertisedIP
	}
	return t
}

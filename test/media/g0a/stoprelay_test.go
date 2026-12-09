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

package g0a

import (
	"testing"
)

// relayMAC answers the inspect of relay-1's MAC address.
const relayMAC = `container inspect --format {{(index .NetworkSettings.Networks "dravoip-g0a").MacAddress}} dravoip-g0a-relay-1`

func TestRunPinsRelay(t *testing.T) {
	f := m01Host(t).on(relayMAC, fixed("8a:1f:00:00:00:0b\n", nil)).
		on("run --pull=never --name dravoip-g0a-inputs-nft-helper", fixed(tarOf(t, map[string]string{"sbom.txt": nftHelperSBOM}), nil))
	d := m01Deps(t, f)
	d.nft, d.pin = true, true
	if err := runM01(t.Context(), d, runDir(t), "r1", m01); err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	pin := "run --rm --pull=never --name dravoip-g0a-neigh-"
	callsInOrder(t, c, run("ua-b "), "exec dravoip-g0a-ua-b sh -c kill -0", pin+"ua-b ", run("ua-a "), pin+"ua-a ", "call ended")
	for _, ua := range []string{"ua-a", "ua-b"} {
		argvHas(t, c, pin+ua+" ", "--network container:dravoip-g0a-"+ua+" --cap-add NET_ADMIN ",
			" ip neigh replace 10.77.10.11 lladdr 8a:1f:00:00:00:0b nud permanent dev eth0")
	}
}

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

package lab

import (
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// A UA VM has nf_conntrack's sysctls only once the NAT table loaded it.
func TestUANatUpOrder(t *testing.T) {
	n, ua, err := nat.Behind(topology.G0b(), "ua-a", nat.Preserve)
	if err != nil {
		t.Fatal(err)
	}
	cmds, err := UANatUp(n, ua.IP)
	if err != nil {
		t.Fatal(err)
	}
	table := slices.IndexFunc(cmds, func(c []string) bool { return c[0] == "nft" })
	if table < 0 {
		t.Fatalf("no nft command in %q", cmds)
	}
	for _, c := range cmds[:table] {
		if c[0] == "sysctl" && strings.Contains(c[2], "net.netfilter.") {
			t.Errorf("%q comes before the nft table", c)
		}
	}
}

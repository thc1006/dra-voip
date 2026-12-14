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

package nat

import (
	"net/netip"
	"strings"
	"testing"
)

func g0aNAT(m Mode) NAT {
	return NAT{Mode: m, Inside: netip.MustParsePrefix("10.77.11.0/24"), Outside: netip.MustParseAddr("10.77.10.21")}
}

func TestRuleset(t *testing.T) {
	want := `table ip dravoip_nat {
	chain post {
		type nat hook postrouting priority srcnat; policy accept;
		ip saddr 10.77.11.0/24 ip daddr != 10.77.11.0/24 meta l4proto udp snat to 10.77.10.21
	}
}
`
	if got, err := g0aNAT(Preserve).Ruleset(); err != nil || got != want {
		t.Errorf("preserve: %v\n%s\nwant\n%s", err, got, want)
	}
	want = strings.Replace(want, "10.77.10.21\n", "10.77.10.21:40000-40999\n", 1)
	if got, err := g0aNAT(Rewrite).Ruleset(); err != nil || got != want {
		t.Errorf("rewrite: %v\n%s\nwant\n%s", err, got, want)
	}
	n := g0aNAT(Rewrite)
	n.DropReturn = netip.MustParseAddrPort("10.77.11.21:4000")
	want = strings.Replace(want, "\t}\n}\n", `	}
	chain inbound {
		type filter hook forward priority filter; policy accept;
		ip daddr 10.77.11.21 udp dport 4000 counter drop
	}
}
`, 1)
	if got, err := n.Ruleset(); err != nil || got != want {
		t.Errorf("rewrite, dropping the return: %v\n%s\nwant\n%s", err, got, want)
	}
	if got, err := g0aNAT("masquerade").Ruleset(); err == nil || err.Error() != `no NAT mode "masquerade"` {
		t.Errorf("unknown mode: %q, %v; want no NAT mode \"masquerade\"", got, err)
	}
}

func TestCheck(t *testing.T) {
	inner := netip.MustParseAddrPort("10.77.11.21:4000")
	for _, c := range []struct {
		mode  Mode
		outer string
		ok    bool
	}{
		{mode: Preserve, outer: "10.77.10.21:4000", ok: true},
		{mode: Preserve, outer: "10.77.10.21:4001"},
		{mode: Preserve, outer: "10.77.10.22:4000"},
		{mode: Rewrite, outer: "10.77.10.21:40000", ok: true},
		{mode: Rewrite, outer: "10.77.10.21:40999", ok: true},
		{mode: Rewrite, outer: "10.77.10.21:4000"},
		{mode: Rewrite, outer: "10.77.10.21:41000"},
		{mode: Rewrite, outer: "10.77.10.22:40000"},
		{mode: "masquerade", outer: "10.77.10.21:4000"},
	} {
		t.Run(string(c.mode)+" "+c.outer, func(t *testing.T) {
			err := g0aNAT(c.mode).Check(inner, netip.MustParseAddrPort(c.outer))
			if (err == nil) != c.ok {
				t.Errorf("Check = %v; want ok %v", err, c.ok)
			}
		})
	}
}

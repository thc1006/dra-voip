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
	"reflect"
	"strings"
	"testing"
)

func TestIngressRuleset(t *testing.T) {
	a := netip.MustParseAddr("10.0.3.2")
	in := Ingress{Public: netip.MustParseAddr("10.0.2.1"), Forwards: []Forward{{20000, 20255, a}, {20256, 20511, netip.Addr{}}}}
	rules, err := in.Ruleset()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ip daddr 10.0.2.1 udp dport 20000-20255 dnat to 10.0.3.2\n",
		"ip saddr 10.0.3.2 udp sport 20000-20255 snat to 10.0.2.1\n", "ip daddr 10.0.2.1 udp dport 20256-20511 counter drop\n"} {
		if strings.Count(rules, want) != 1 {
			t.Errorf("rules %s\nwant one %q", rules, want)
		}
	}
	for _, f := range []Forward{{20255, 20256, a}, {0, 5, a}, {30001, 30000, a}} {
		in.Forwards[1] = f
		if _, err := in.Ruleset(); err == nil {
			t.Errorf("forwards %+v: no error", in.Forwards)
		}
	}
}

func TestIngressTracked(t *testing.T) {
	flow := func(remote string) Mapping {
		return Mapping{Inner: netip.MustParseAddrPort("10.0.2.2:4000"), Remote: netip.MustParseAddrPort(remote)}
	}
	// relay is a flow that a relay sent first.
	relay := func(outer string) Mapping {
		return Mapping{Inner: netip.MustParseAddrPort("10.0.3.2:20001"), Remote: netip.MustParseAddrPort("10.0.2.2:4000"), Outer: netip.MustParseAddrPort(outer)}
	}
	ms := []Mapping{flow("10.0.2.1:19999"), flow("10.0.2.1:20000"), flow("10.0.2.1:20255"), relay("10.0.2.1:20001"),
		flow("10.0.2.1:20256"), flow("10.0.2.9:20000"), relay("10.0.3.2:20001"), relay("10.0.2.1:20256")}
	in := Ingress{Public: netip.MustParseAddr("10.0.2.1")}
	if got, want := in.Tracked(ms, 20000, 20255), ms[1:4]; !reflect.DeepEqual(got, want) {
		t.Errorf("tracked %+v, want %+v", got, want)
	}
}

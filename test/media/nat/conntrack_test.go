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
	"slices"
	"strings"
	"testing"
)

func TestParseConntrack(t *testing.T) {
	text := `ipv4     2 udp      17 117 src=10.77.11.21 dst=10.77.10.11 sport=4000 dport=20002 src=10.77.10.11 dst=10.77.10.21 sport=20002 dport=40123 [ASSURED] mark=0 zone=0 use=2
ipv4     2 udp      17 27 src=10.77.11.21 dst=10.77.10.5 sport=5060 dport=5060 [UNREPLIED] src=10.77.10.5 dst=10.77.10.21 sport=5060 dport=5060 mark=0 zone=0 use=2
ipv4     2 tcp      6 431999 ESTABLISHED src=10.77.11.21 dst=10.77.10.5 sport=40000 dport=5060 src=10.77.10.5 dst=10.77.10.21 sport=5060 dport=40000 [ASSURED] mark=0 zone=0 use=2
ipv6     10 udp      17 20 src=fd00::2 dst=fd00::1 sport=4000 dport=5000 src=fd00::1 dst=fd00::2 sport=5000 dport=4000 mark=0 zone=0 use=2
ipv4     2 udp      17
`
	ap := netip.MustParseAddrPort
	want := []Mapping{
		{Inner: ap("10.77.11.21:4000"), Remote: ap("10.77.10.11:20002"), Outer: ap("10.77.10.21:40123"), Timeout: 117, Assured: true},
		{Inner: ap("10.77.11.21:5060"), Remote: ap("10.77.10.5:5060"), Outer: ap("10.77.10.21:5060"), Timeout: 27},
	}
	if got, err := ParseConntrack(text); err != nil || !slices.Equal(got, want) {
		t.Errorf("got %+v, %v\nwant %+v", got, err, want)
	}
	for _, bad := range []string{
		"ipv4     2 udp      17 x src=10.0.1.2 dst=10.0.2.2 sport=4000 dport=5000 src=10.0.2.2 dst=10.0.2.1 sport=5000 dport=4000\n",
		"ipv4     2 udp      17 20 src=10.0.1.2 dst=10.0.2.2 sport=4000 dport=5000\n",
	} {
		if got, err := ParseConntrack(bad); err == nil || !strings.HasPrefix(err.Error(), "conntrack line ") {
			t.Errorf("%q: %+v, %v; want an error naming the line", bad, got, err)
		}
	}
}

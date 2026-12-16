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
	"testing"

	"github.com/thc1006/dra-voip/test/media/capture"
)

func udp(src, dst, payload string) capture.UDP {
	return capture.UDP{Src: netip.MustParseAddrPort(src), Dst: netip.MustParseAddrPort(dst), Payload: []byte(payload)}
}

func TestAlign(t *testing.T) {
	const ua, kam, relay = "10.77.11.21:5060", "10.77.10.5:5060", "10.77.10.11:20000"
	const rtp = "10.77.11.21:4000"
	inside := []capture.UDP{
		udp(ua, kam, "INVITE"), udp(ua, kam, "INVITE"), udp(kam, ua, "200"),
		udp(rtp, relay, "a1"), udp(relay, rtp, "b1"), udp(rtp, relay, "a2"),
		udp(relay, "10.77.11.22:4000", "b2"),
		// Neither crosses the NAT.
		udp("10.77.11.2:9", rtp, "local"), udp(rtp, relay, "lost"),
	}
	outside := []capture.UDP{
		udp("10.77.10.21:40001", kam, "INVITE"), udp("10.77.10.21:40001", kam, "INVITE"),
		// The second copy did not reach the UA.
		udp(kam, "10.77.10.21:40001", "200"), udp(kam, "10.77.10.21:40001", "200"),
		udp("10.77.10.21:40002", relay, "a1"), udp(relay, "10.77.10.21:40002", "b1"),
		// One the NAT forwarded to another host, and one it did not forward.
		udp(relay, "10.77.10.21:40002", "b2"), udp(relay, "10.77.10.21:40002", "b3"),
		// The mapping expired, and the NAT made a new one.
		udp("10.77.10.21:40003", relay, "a2"),
		// The NAT's own, to a flow of no datagram from inside, and of another host.
		udp("10.77.10.21:7", relay, "a1"), udp(relay, "10.77.10.21:40009", "b1"), udp("10.77.10.22:4000", relay, "a2"),
	}
	want := []Flow{
		{Inner: netip.MustParseAddrPort(ua), Outer: netip.MustParseAddrPort("10.77.10.21:40001"), Remote: netip.MustParseAddrPort(kam), Out: 2, In: 1, Dropped: 1},
		{Inner: netip.MustParseAddrPort(rtp), Outer: netip.MustParseAddrPort("10.77.10.21:40002"), Remote: netip.MustParseAddrPort(relay), Out: 1, In: 1, Dropped: 2},
		{Inner: netip.MustParseAddrPort(rtp), Outer: netip.MustParseAddrPort("10.77.10.21:40003"), Remote: netip.MustParseAddrPort(relay), Out: 1},
	}
	if got := g0aNAT(Rewrite).Align(inside, outside); !slices.Equal(got, want) {
		t.Errorf("Align =\n%+v\nwant\n%+v", got, want)
	}
}

func TestUnmap(t *testing.T) {
	const relay = "10.77.10.11:20000"
	flows := []Flow{{Inner: netip.MustParseAddrPort("10.77.11.21:4000"), Outer: netip.MustParseAddrPort("10.77.10.21:40002"),
		Remote: netip.MustParseAddrPort(relay)}}
	outside := []capture.UDP{
		udp("10.77.10.21:40002", relay, "a1"), udp(relay, "10.77.10.21:40002", "b1"),
		// The same outer end toward another remote end is another flow.
		udp("10.77.10.21:40002", "10.77.10.5:5060", "INVITE"), udp("10.77.10.22:4000", relay, "c1"),
	}
	want := []capture.UDP{
		udp("10.77.11.21:4000", relay, "a1"), udp(relay, "10.77.11.21:4000", "b1"),
		outside[2], outside[3],
	}
	got := Unmap(outside, flows)
	if !slices.EqualFunc(got, want, func(a, b capture.UDP) bool { return a.Src == b.Src && a.Dst == b.Dst }) {
		t.Errorf("Unmap =\n%v\nwant\n%v", got, want)
	}
	if outside[0].Src.Port() != 40002 {
		t.Errorf("Unmap changed its input: %v", outside[0])
	}
}

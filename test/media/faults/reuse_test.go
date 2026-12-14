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

package faults

import (
	"fmt"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
)

var (
	t0    = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	relay = netip.MustParseAddr("10.77.0.11")
)

// sipAt is a SIP datagram of call id, s seconds after t0, starting with
// start and, unless addr is empty, with an SDP of addr and port.
func sipAt(s int, id, start, addr string, port int) capture.UDP {
	body := ""
	if addr != "" {
		body = fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %s\r\ns=-\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\n", addr, addr, port)
	}
	msg := fmt.Sprintf("%s\r\nCall-ID: %s\r\nCSeq: 1 INVITE\r\nFrom: <sip:a@x>;tag=1\r\nTo: <sip:b@x>\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s",
		start, id, len(body), body)
	return capture.UDP{At: t0.Add(time.Duration(s) * time.Second), Payload: []byte(msg)}
}

func TestRelayPortsAndReuse(t *testing.T) {
	invite, ok := "INVITE sip:b@x SIP/2.0", "SIP/2.0 200 OK"
	sip := []capture.UDP{
		sipAt(0, "c0", invite, "10.77.0.11", 20008),
		sipAt(1, "c1", invite, "10.77.0.21", 4000), // the caller's own SDP
		sipAt(1, "c1", invite, "10.77.0.11", 20000),
		sipAt(2, "c1", ok, "10.77.0.11", 20002),
		sipAt(3, "c1", ok, "10.77.0.11", 20002), // a retransmit
		sipAt(4, "c1", "BYE sip:b@x SIP/2.0", "", 0),
		{At: t0.Add(4 * time.Second), Payload: []byte("\r\n\r\n")},
		sipAt(5, "c2", invite, "10.77.0.11", 20004),
		sipAt(6, "c3", invite, "10.77.0.11", 20008),
		sipAt(7, "c3", ok, "10.77.0.11", 20000),
	}
	uses := RelayPorts(sip, []netip.Addr{relay})
	var got []string
	for _, u := range uses {
		got = append(got, fmt.Sprintf("%s %v %v", u.CallID, u.Port, u.At.Sub(t0)))
	}
	want := []string{"c0 10.77.0.11:20008 0s", "c1 10.77.0.11:20000 1s", "c1 10.77.0.11:20002 2s",
		"c2 10.77.0.11:20004 5s", "c3 10.77.0.11:20008 6s", "c3 10.77.0.11:20000 7s"}
	if !slices.Equal(got, want) {
		t.Fatalf("RelayPorts = %q, want %q", got, want)
	}
	r, found := FirstReuse(uses, "c1")
	if !found || r.First != uses[1] || r.Later != uses[5] {
		t.Errorf("FirstReuse of c1 = %+v, %t; want c3's 20000 after c1's", r, found)
	}
	// c3 took c0's 20008 too, but c0 is not the call asked about, and no
	// call took c2's port.
	for _, first := range []string{"c2", "c3"} {
		if r, found := FirstReuse(uses, first); found {
			t.Errorf("FirstReuse of %s = %+v, want none", first, r)
		}
	}
}

func TestStale(t *testing.T) {
	old := netip.MustParseAddrPort("10.77.0.22:4000")
	port := netip.AddrPortFrom(relay, 20000)
	r := Reuse{Later: PortUse{CallID: "c3", Port: port, At: t0.Add(10 * time.Second)}}
	at := func(s int, src netip.AddrPort, dst netip.AddrPort) capture.UDP {
		return capture.UDP{At: t0.Add(time.Duration(s) * time.Second), Src: src, Dst: dst}
	}
	media := []capture.UDP{
		at(9, old, port), // before the reuse
		at(10, old, port),
		at(11, netip.MustParseAddrPort("10.77.0.21:4000"), port),
		at(12, old, netip.AddrPortFrom(relay, 20002)),
		at(20, old, port),
		at(21, old, port), // after the window
	}
	s := Stale(media, old, r, t0.Add(20*time.Second))
	if len(s) != 2 || !s[0].At.Equal(media[1].At) || !s[1].At.Equal(media[4].At) {
		t.Errorf("Stale = %+v, want the datagrams at 10 s and 20 s", s)
	}
}

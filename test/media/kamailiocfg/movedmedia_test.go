//go:build g0a && linux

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

package kamailiocfg_test

import (
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

func TestPortLatchingMedia(t *testing.T) { portLatching(t, g0a.RTPengineImage) }

func TestG2MovedMedia(t *testing.T) { movedMedia(t, g0a.RTPengineImage) }

func listenMedia(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// portLatching checks that with port-latching in the offer and the answer,
// the relay that image runs keeps a call's four media sockets when either
// side's SDP names another port, and sends the media there. With it in the
// offer only, the callee's side takes two more.
func portLatching(t *testing.T, image string) {
	r := startRTPengine(t, image)
	for _, tc := range []struct {
		name    string
		answer  []string
		sockets int
	}{
		{"both", []string{"strict-source", "port-latching"}, 4},
		{"offer-only", []string{"strict-source"}, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := "latch-" + tc.name
			before := r.sockets(t)
			a, b := listenMedia(t), listenMedia(t)
			r.ng(t, "offer", call, mediaSDP(a), "strict-source", "port-latching")
			r.ng(t, "answer", call, mediaSDP(b), tc.answer...)
			a, b = listenMedia(t), listenMedia(t)
			fromB := r.ng(t, "re-offer", call, mediaSDP(a), "strict-source", "port-latching")
			fromA := r.ng(t, "answer", call, mediaSDP(b), tc.answer...)
			if n := r.sockets(t) - before; n != tc.sockets {
				t.Errorf("the call has %d media sockets, want %d", n, tc.sockets)
			}
			flows(t, a, fromA, b, 'a')
			flows(t, b, fromB, a, 'b')
		})
	}
}

// movedMedia checks that no call has more than four media sockets at the
// relay that image runs: one whose callee rings with another port than it
// answers with, over a hold in either form and a re-INVITE with port 0,
// which gets 488, with its media after them, and one whose re-INVITE's 2xx
// moves the callee's or the caller's port, which gets 500 and ends it.
func movedMedia(t *testing.T, image string) {
	r := startRTPengine(t, image)
	k := startCfg(t, strict(kamailio.G2), uaList, fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s:%d');\n", r.IP, r.NGPort))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	calls := 0
	check := func(what string) {
		t.Helper()
		if n := r.sockets(t); n > 4*calls {
			t.Errorf("%s: %d media sockets for %d calls", what, n, calls)
		}
	}
	a, b := listenMedia(t), listenMedia(t)
	// place places a call whose callee's 183 has the SDP of another port.
	place := func(id string) (*call, *ua, *rawUA) {
		t.Helper()
		calls++
		caller, callee := newUA(t, "f-"+id, ""), newRawUA(t)
		caller.re.Store(200)
		caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, mediaSDP(a)))
		inv := callee.next(t, "INVITE ")
		callee.reply(inv, "183 Session Progress", mediaSDP(listenMedia(t)))
		caller.next(t, "SIP/2.0 183")
		callee.reply(inv, "200 OK", mediaSDP(b))
		resp := caller.next(t, "SIP/2.0 200")
		c := &call{k: k, id: id, u: &ua{c: callee.c, addr: callee.addr, tag: "callee"}, from: caller.c, route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
		c.ack()
		check(id)
		flows(t, a, mediaAddr(t, resp), b, 'a')
		flows(t, b, mediaAddr(t, inv.b), a, 'b')
		return c, caller, callee
	}
	// reinvite has the caller send sdp and the callee, if it gets it, answer.
	reinvite := func(c *call, caller *ua, callee *rawUA, sdp, answer, want string) {
		t.Helper()
		c.cseq++
		caller.send(k, c.in("INVITE", caller.addr, sdp))
		if answer != "" {
			callee.reply(callee.next(t, "INVITE "), "200 OK", answer)
		}
		caller.next(t, "SIP/2.0 "+want)
		if want == "200" {
			c.ack()
		}
	}

	c, caller, callee := place("holds")
	hold := strings.NewReplacer("a=sendrecv", "a=sendonly")
	zero := strings.NewReplacer("c=IN IP4 127.0.0.1", "c=IN IP4 0.0.0.0")
	for _, x := range [][2]string{
		{hold.Replace(mediaSDP(a)), strings.Replace(mediaSDP(b), "a=sendrecv", "a=recvonly", 1)},
		{zero.Replace(mediaSDP(a)), mediaSDP(b)},
		{mediaSDP(a), zero.Replace(mediaSDP(b))},
		{mediaSDP(a), mediaSDP(b)},
	} {
		reinvite(c, caller, callee, x[0], x[1], "200")
		check("holds")
	}
	port := fmt.Sprintf("m=audio %d ", a.LocalAddr().(*net.UDPAddr).Port)
	reinvite(c, caller, callee, strings.Replace(mediaSDP(a), port, "m=audio 0 ", 1), "", "488")
	c.cseq++
	caller.send(k, c.in("INVITE", caller.addr, mediaSDP(a)))
	inv := callee.next(t, "INVITE ")
	callee.reply(inv, "200 OK", mediaSDP(b))
	flows(t, a, mediaAddr(t, caller.next(t, "SIP/2.0 200")), b, 'a')
	flows(t, b, mediaAddr(t, inv.b), a, 'b')
	c.ack()
	check("after the holds")

	c, caller, callee = place("callee-moves")
	reinvite(c, caller, callee, mediaSDP(a), mediaSDP(listenMedia(t)), "500")
	callee.next(t, "BYE ")
	check("callee-moves")

	c, caller, callee = place("caller-moves")
	caller.reSDP.Store(new(mediaSDP(listenMedia(t))))
	if _, err := callee.c.WriteToUDP([]byte(c.fromCalleeAt(caller, 1, mediaSDP(b))), net.UDPAddrFromAddrPort(k.sip)); err != nil {
		t.Fatal(err)
	}
	callee.next(t, "SIP/2.0 500")
	callee.next(t, "BYE ")
	check("caller-moves")
}

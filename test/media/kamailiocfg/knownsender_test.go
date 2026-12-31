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
	"net"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// A request with a To tag goes on only from a listed UA or in a call that
// Kamailio has: an ACK of any other sender is dropped, and the rest get 481.
func TestG2InDialogSender(t *testing.T) {
	b := newNGBackend(t, false)
	cfg := append([]byte("#!define WITH_UPDATE_REFRESH\n"), kamailio.G2...)
	k := startCfg(t, cfg, "1 127.0.0.2 32 0\n1 127.0.0.3 32 9\n2 127.0.0.3 32 0\n", b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	listed := net.IPv4(127, 0, 0, 2)

	u, other := newUAOn(t, listed, "callee", answerSDP), newUA(t, "", "")
	c := k.dialFrom(newUAOn(t, listed, "", ""), "sender-known", u)
	c.ack()
	u.next(t, "ACK")
	none := *c
	none.id = "sender-none"
	for _, method := range []string{"ACK", "BYE", "UPDATE", "INVITE"} {
		none.cseq++
		sdp := ""
		if method == "INVITE" {
			sdp = offer
		}
		other.send(k, none.in(method, other.addr, sdp))
		if method != "ACK" {
			other.next(t, "SIP/2.0 481")
		}
		if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-NO-CALL rm="+method+" src=udp:"+other.addr+" ci=sender-none", 10*time.Second); err != nil {
			t.Error(err)
		}
	}
	// The Call-ID of the call with another From or To tag is not its dialog.
	for _, tag := range []string{";tag=f-sender-known", ";tag=callee"} {
		c.cseq++
		other.send(k, strings.Replace(c.in("BYE", other.addr, ""), tag, tag+"-other", 1))
		other.next(t, "SIP/2.0 481")
	}
	if len(u.got) != 0 {
		t.Errorf("the callee got\n%s", <-u.got)
	}

	// One from an address on group 2, of a call Kamailio does not have.
	ip := newUAOn(t, net.IPv4(127, 0, 0, 3), "", "")
	none.cseq++
	ip.send(k, none.in("BYE", ip.addr, ""))
	u.next(t, "BYE")
	ip.next(t, "SIP/2.0 200")

	c.cseq++
	other.send(k, c.in("BYE", other.addr, ""))
	u.next(t, "BYE")
	other.next(t, "SIP/2.0 200")
}

// A reply without a transaction goes to its second Via only from a listed
// UA or in a call that Kamailio has.
func TestG2ReplySender(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, kamailio.G2, "1 127.0.0.2 32 0\n", b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	listed := net.IPv4(127, 0, 0, 2)
	u, caller, other := newUAOn(t, listed, "callee", answerSDP), newUAOn(t, listed, "", ""), newUA(t, "", "")
	c := k.dialFrom(caller, "reply-known", u)
	c.ack()
	reply := func(id string) string {
		return "SIP/2.0 200 " + id + "\r\nVia: SIP/2.0/UDP " + k.sip.String() + ";branch=z9hG4bK-none\r\n" +
			"Via: SIP/2.0/UDP " + caller.addr + ";branch=z9hG4bK-" + id + "\r\n" +
			"From: <sip:caller@127.0.0.1>;tag=f-" + c.id + "\r\nTo: <sip:callee@127.0.0.1>;tag=callee\r\n" +
			"Call-ID: " + id + "\r\nCSeq: 7 BYE\r\nContent-Length: 0\r\n\r\n"
	}
	for _, id := range []string{"reply-none", "reply-listed"} {
		caller.calls.Store(id, true) // so that it takes them
	}
	other.send(k, reply("reply-none"))
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP reply-no-call rm=BYE rs=200 src=udp:"+other.addr, 10*time.Second); err != nil {
		t.Error(err)
	}
	other.send(k, reply(c.id))
	if raw := string(caller.next(t, "SIP/2.0 200")); !strings.HasPrefix(raw, "SIP/2.0 200 "+c.id+"\r\n") {
		t.Errorf("the caller got\n%s\nwant the reply of its call alone", raw)
	}
	u.send(k, reply("reply-listed"))
	if raw := string(caller.next(t, "SIP/2.0 200")); !strings.HasPrefix(raw, "SIP/2.0 200 reply-listed\r\n") {
		t.Errorf("the caller got\n%s\nwant the listed UA's reply", raw)
	}
}

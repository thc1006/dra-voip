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
	"bytes"
	"fmt"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// dropReply has callee answer call's INVITE inv with a reliable 183, which
// onreply_route drops, and leaves the INVITE ringing.
func dropReply(k *g2, call string, callee *rawUA, inv rawMsg) {
	k.t.Helper()
	callee.reply(inv, "183 Session Progress\r\nRequire: 100rel\r\nRSeq: 1", answerSDP)
	if err := g0a.WaitLog(k.t.Context(), k.rt, k.name, "G2-DROP reliable-18x rs=183 ci="+call+"\n", 10*time.Second); err != nil {
		k.t.Fatal(err)
	}
}

// With one SIP worker, the CANCEL comes to the worker whose onreply_route
// dropped a reply of the callee. The caller still gets the callee's 487, also
// when it sends its CANCEL again.
func TestG2CancelAfterDroppedReply(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		call  string
		again bool
	}{
		{"dropped-once", false},
		{"dropped-again", true},
	} {
		t.Run(tc.call, func(t *testing.T) {
			m := newNGModel(t)
			k := startCfg(t, kamailio.G2, uaList, m.sock(1)+"children=1\n")
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			callee, caller := newRawUA(t), newUA(t, "", "")
			inv := ringing(t, k, tc.call, caller, callee)
			dropReply(k, tc.call, callee, inv)

			// Every message the caller gets from here on, in order.
			next := func(want string) []byte {
				t.Helper()
				msg := recv(t, caller.got, want+" at the caller")
				if !bytes.HasPrefix(msg, []byte(want)) {
					t.Fatalf("the caller got %.300q, want %s", msg, want)
				}
				return msg
			}
			cancel := cancelRequest(caller.addr, tc.call, "callee@"+callee.addr)
			caller.send(k, cancel)
			callee.reply(callee.next(t, "CANCEL "), "200 OK", "")
			next("SIP/2.0 200 ")
			if tc.again {
				caller.send(k, cancel)
				next("SIP/2.0 200 ")
			}
			callee.reply(inv, "487 Request Terminated", "")
			if msg := next("SIP/2.0 487 "); !bytes.Contains(msg, []byte(";tag=callee")) {
				t.Errorf("the caller's 487 is not the callee's:\n%s", msg)
			}
		})
	}
}

// A request answered statelessly after a dropped reply releases no other
// transaction: the ringing INVITE still ends with 408 at fr_inv_timer.
// That holds for an initial request and for one in a dialog.
func TestG2StatelessAfterDroppedReply(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, req, want string
	}{
		{"options", "OPTIONS sip:x@127.0.0.1 SIP/2.0\r\nVia: SIP/2.0/UDP %s;branch=z9hG4bK-options\r\nMax-Forwards: 70\r\n" +
			"From: <sip:o@127.0.0.1>;tag=o\r\nTo: <sip:x@127.0.0.1>\r\nCall-ID: options-1\r\nCSeq: 1 OPTIONS\r\nContent-Length: 0\r\n\r\n",
			"SIP/2.0 405 "},
		{"in-dialog update", "UPDATE sip:x@127.0.0.1 SIP/2.0\r\nVia: SIP/2.0/UDP %s;branch=z9hG4bK-update\r\nMax-Forwards: 70\r\n" +
			"From: <sip:o@127.0.0.1>;tag=o\r\nTo: <sip:x@127.0.0.1>;tag=x\r\nCall-ID: update-1\r\nCSeq: 2 UPDATE\r\n" +
			"Content-Type: application/sdp\r\nContent-Length: " + fmt.Sprint(len(offer)) + "\r\n\r\n" + offer,
			"SIP/2.0 488 "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newNGModel(t)
			k := startCfg(t, kamailio.G2, uaList, m.sock(1)+"children=1\nmodparam(\"tm\", \"fr_inv_timer\", 3000)\n")
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			callee, caller := newRawUA(t), newUA(t, "", "")
			inv := ringing(t, k, "stale-request", caller, callee)
			dropReply(k, "stale-request", callee, inv)
			other := newUA(t, "", "")
			other.send(k, fmt.Sprintf(tc.req, other.addr))
			if r := recv(t, other.got, "reply to the request"); !bytes.HasPrefix(r, []byte(tc.want)) {
				t.Fatalf("got %.100q, want %s", r, tc.want)
			}
			deadline := time.After(8 * time.Second)
			for got := false; !got; {
				select {
				case msg := <-caller.got:
					got = bytes.HasPrefix(msg, []byte("SIP/2.0 408 "))
				case <-deadline:
					t.Fatal("the ringing INVITE got no 408 within 8 s")
				}
			}
			if log := k.settledLog("didn't release transaction"); log != "" {
				t.Errorf("Kamailio released a transaction the script did not:\n%s", log)
			}
		})
	}
}

// A BYE sent again with the same branch is a retransmission: the caller's
// BYE time stays the first one's, and the call gets one delete.
func TestG2ByeRetransmitted(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	// The callee answers the BYE only with 100, so the call is not settled
	// and its record stays to be read.
	u := newUA(t, "callee", answerSDP)
	u.bye.Store(100)
	c := k.dial("bye-again", offer, u)
	c.cseq++
	bye := c.in("BYE", c.from.LocalAddr().String(), "")
	c.post(bye)
	m.next(t, "delete", "9:bye-again")
	var first string
	if !eventually(func() bool { first = k.record("bye-again")["cb"]; return first != "" }) {
		t.Fatal("no BYE time of the caller")
	}
	// Reading the record took longer than a millisecond, the resolution
	// of the BYE time, so a second BYE time would differ.
	c.post(bye)
	deadline := time.After(2 * time.Second)
	for done := false; !done; {
		select {
		case r := <-m.got:
			if ngField(r, "command") == "delete" && bytes.Contains(r, []byte("9:bye-again")) {
				t.Errorf("a second delete: %.200q", r)
			}
		case <-deadline:
			done = true
		}
	}
	if cb := k.record("bye-again")["cb"]; cb != first {
		t.Errorf("the caller's BYE time is %s after the retransmission, want the first BYE's %s", cb, first)
	}
}

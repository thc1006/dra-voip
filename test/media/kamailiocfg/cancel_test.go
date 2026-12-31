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
	"net"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// cancelRequest is the CANCEL of the initial INVITE of callID for callee,
// sent from me.
func cancelRequest(me, callID, callee string) string {
	return strings.NewReplacer("INVITE sip:", "CANCEL sip:", "1 INVITE", "1 CANCEL").Replace(inviteRequest(me, callID, callee, ""))
}

// send sends msg to k from u's socket.
func (u *ua) send(k *g2, msg string) {
	k.t.Helper()
	if m, err := sipmsg.Parse([]byte(msg)); err == nil {
		u.calls.Store(m.CallID, true)
	}
	if _, err := u.c.WriteToUDP([]byte(msg), net.UDPAddrFromAddrPort(k.sip)); err != nil {
		k.t.Fatal(err)
	}
}

// A callee that rang for a canceled call does not get its INVITE again
// beside that of the next call: M20's stop-relay places calls so.
func TestG2CancelRingingThenCall(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, first, second := newRawUA(t), newUA(t, "", ""), newUA(t, "", "")
	inv := ringing(t, k, "try-1", first, callee)
	first.send(k, cancelRequest(first.addr, "try-1", "callee@"+callee.addr))
	callee.reply(callee.next(t, "CANCEL "), "200 OK", "")
	callee.reply(inv, "487 Request Terminated", "")
	first.next(t, "SIP/2.0 487")
	inv = ringing(t, k, "try-2", second, callee)
	// tm retransmits an INVITE at least every 4 s.
	for end := time.After(5 * time.Second); end != nil; {
		select {
		case m := <-callee.got:
			if bytes.HasPrefix(m.b, []byte("INVITE ")) && bytes.Contains(m.b, []byte("Call-ID: try-1\r\n")) {
				t.Errorf("the callee got the INVITE of the canceled call:\n%s", m.b)
			}
		case <-end:
			end = nil
		}
	}
	callee.reply(inv, "200 OK", answerSDP)
	second.next(t, "SIP/2.0 200")
}

// wantCanceled checks that the callee got the INVITE and then the CANCEL,
// and that the call's delete is recorded.
func wantCanceled(t *testing.T, k *g2, got chan []byte, call string) {
	t.Helper()
	for _, m := range []string{"INVITE", "CANCEL"} {
		if req := recv(t, got, m+" at the callee"); !bytes.HasPrefix(req, []byte(m+" ")) {
			t.Errorf("the callee got\n%s\nwant the %s", req, m)
		}
	}
	wantDelete(t, k.deletes(), call, 1)
}

// A final failure of the INVITE records the delete of the call's session.
func TestG2InviteFailureDelete(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 486)
	k.invite("failure-delete", "callee@"+callee)
	wantDelete(t, k.deletes(), "failure-delete", 1)
}

// A CANCEL after the callee's 180 reaches the callee, whose 487 is its
// evidence and settles the record, and the call's delete is recorded.
func TestG2CancelRinging(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, got := newCallee(t, "", 180)
	caller := newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "cancel-ringing", "callee@"+callee, offer))
	caller.next(t, "SIP/2.0 180")
	caller.send(k, cancelRequest(caller.addr, "cancel-ringing", "callee@"+callee))
	caller.next(t, "SIP/2.0 487")
	wantCanceled(t, k, got, "cancel-ringing")
	k.settled("cancel-ringing")
}

// The route lock keeps a CANCEL out of the request route until the INVITE
// has gone out, so a CANCEL sent while the offer is out still reaches the
// callee after the INVITE.
func TestG2CancelDuringOffer(t *testing.T) {
	b := newNGBackend(t, false)
	b.slowOn.Store(new("7:command5:offer"))
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, got := newCallee(t, "", 180)
	caller := newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "cancel-offer", "callee@"+callee, offer))
	recv(t, b.got, "offer")
	caller.send(k, cancelRequest(caller.addr, "cancel-offer", "callee@"+callee))
	caller.next(t, "SIP/2.0 487")
	wantCanceled(t, k, got, "cancel-offer")
}

// Without the route lock a CANCEL taken while the offer is out gets 487
// from tm. The route stops once the offer is back: no record, no INVITE,
// and the call's delete goes after the offer.
func TestG2CancelBeforeRelay(t *testing.T) {
	m := newNGModel(t)
	m.hold("7:command5:offer", 3*time.Second)
	// The last value set wins.
	k := startG2(t, m.sock(1)+"route_locks_size=0\n")
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, got := newCallee(t, "", 180)
	caller := newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "cancel-first", "callee@"+callee, offer))
	recv(t, m.got, "offer")
	caller.send(k, cancelRequest(caller.addr, "cancel-first", "callee@"+callee))
	caller.next(t, "SIP/2.0 487")
	wantEnded(t, k, m, "cancel-first")
	if len(got) != 0 {
		t.Errorf("the callee got\n%s", <-got)
	}
}

// wantEnded checks that the route stopped call once its offer came back:
// no record, the call's delete recorded, and the session gone.
func wantEnded(t *testing.T, k *g2, m *ngModel, call string) {
	t.Helper()
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-ENDED-DURING-OFFER set=1 ci="+call, 10*time.Second); err != nil {
		t.Error(err)
	}
	if rec := k.record(call); len(rec) != 0 {
		t.Errorf("record of %s: %v, want none", call, rec)
	}
	wantDelete(t, k.deletes(), call, 1)
	m.noSession(t, call, 3*time.Second)
}

// An RPC that ends a call while its offer is out gets the caller a 480, and
// the INVITE does not go out once the offer is back.
func TestG2EndDuringOffer(t *testing.T) {
	m := newNGModel(t)
	release := m.hold("7:command5:offer", 0)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, got := newCallee(t, "", 486)
	caller := newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "end-offer", "callee@"+callee, offer))
	recv(t, m.got, "offer")
	k.endDialog("end-offer")
	release()
	caller.next(t, "SIP/2.0 480")
	wantEnded(t, k, m, "end-offer")
	if len(got) != 0 {
		t.Errorf("the callee got\n%s", <-got)
	}
}

// A call ended while an offer that then fails is out tries no other set.
func TestG2EndDuringOfferFails(t *testing.T) {
	held, other := newNGModel(t), newNGModel(t)
	release := held.hold("7:command5:offer", 0)
	held.failOn.Store(new("7:command5:offer"))
	k := startG2(t, held.sock(1)+other.sock(2))
	k.open(map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2"})
	callee, _ := newCallee(t, "", 486)
	caller := newUA(t, "", "")
	// The Call-ID picks the first set to try; find one that starts at set 1.
	for i := range 20 {
		call := fmt.Sprintf("end-fails-%d", i)
		caller.send(k, inviteRequest(caller.addr, call, "callee@"+callee, offer))
		if firstOffer(t, call, held, other) == other {
			caller.next(t, "SIP/2.0 486")
			continue
		}
		k.endDialog(call)
		release()
		caller.next(t, "SIP/2.0 480")
		wantEnded(t, k, held, call)
		for len(other.got) > 0 {
			if r := <-other.got; isOffer(r, call) {
				t.Errorf("set 2 got an offer of %s after the call ended:\n%s", call, r)
			}
		}
		return
	}
	t.Fatal("no Call-ID started at set 1")
}

// An INVITE that tm cannot send gets tm's error reply, and the call's
// delete is recorded; nothing says it was never sent.
func TestG2NotRelayed(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	// Kamailio has no IPv6 socket to send from.
	if _, m := k.invite("not-relayed", "callee@[::1]:9"); m.Status < 400 {
		t.Errorf("INVITE that cannot go out: final response %d, want an error", m.Status)
	}
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-NOT-RELAYED ci=not-relayed", 10*time.Second); err != nil {
		t.Error(err)
	}
	wantDelete(t, k.deletes(), "not-relayed", 1)
	if rec := k.record("not-relayed"); rec["ns"] != "" {
		t.Errorf("record of an INVITE that failed to go out: %v, want no ns", rec)
	}
	if open, _, _ := k.tuple(); open != "1" {
		t.Errorf("evo after an INVITE that may have gone out: %s, want 1", open)
	}
}

// isOffer reports whether NG request r is an offer of call.
func isOffer(r []byte, call string) bool {
	return ngField(r, "command") == "offer" && ngField(r, "call-id") == call
}

// firstOffer returns the model of ms that gets an offer of call first.
func firstOffer(t *testing.T, call string, ms ...*ngModel) *ngModel {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		for _, m := range ms {
			select {
			case r := <-m.got:
				if isOffer(r, call) {
					return m
				}
			default:
			}
		}
		select {
		case <-timeout:
			t.Fatalf("no offer of %s", call)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

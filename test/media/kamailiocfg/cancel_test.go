//go:build g0a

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
	"net"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// cancelRequest is the CANCEL of the initial INVITE of callID for callee,
// sent from me.
func cancelRequest(me, callID, callee string) string {
	return strings.NewReplacer("INVITE sip:", "CANCEL sip:", "1 INVITE", "1 CANCEL").Replace(inviteRequest(me, callID, callee, ""))
}

// send sends msg to k from u's socket.
func (u *ua) send(k *g2, msg string) {
	k.t.Helper()
	if _, err := u.c.WriteToUDP([]byte(msg), net.UDPAddrFromAddrPort(k.sip)); err != nil {
		k.t.Fatal(err)
	}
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
// from tm, and the INVITE never goes out: that settles the record, and the
// call's delete, recorded after the offer, ends the session.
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
	k.settled("cancel-first")
	if open, bye, reply := k.tuple(); open != "0" || bye != "0" || reply != "0" {
		t.Errorf("after an INVITE never sent: evo %s, evt b %s, r %s; want 0, 0 and 0", open, bye, reply)
	}
	wantDelete(t, k.deletesWith("cancel-first", 1), "cancel-first", 1)
	m.noSession(t, "cancel-first", 3*time.Second)
	if len(got) != 0 {
		t.Errorf("the callee got\n%s", <-got)
	}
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
	wantDelete(t, k.deletesWith("not-relayed", 1), "not-relayed", 1)
	if rec := k.record("not-relayed"); rec["ns"] != "" {
		t.Errorf("record of an INVITE that failed to go out: %v, want no ns", rec)
	}
	if open, _, _ := k.tuple(); open != "1" {
		t.Errorf("evo after an INVITE that may have gone out: %s, want 1", open)
	}
}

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
	"crypto/md5"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
)

// stray waits until Kamailio has dropped n replies of c without a transaction,
// and has done what they lead to.
func (c *call) stray(n int) {
	c.k.t.Helper()
	var got int
	if !eventually(func() bool {
		got = strings.Count(c.k.logLines("G2-DROP reply-no-transaction "), "\n")
		return got >= n
	}) {
		c.k.t.Fatalf("%d replies without a transaction in the log, want %d", got, n)
	}
	// The Call-ID's route lock keeps it out until the reply route has ended.
	c.send("UPDATE", offer)
}

// A re-INVITE refused after Kamailio restarted has no transaction left, but
// its offer is at the relay: the relay gets the rollback or the restore with
// the call's own claim and epoch, before the executor opens the set again,
// and none for a ringing, a refusal of another INVITE or a copy of the refusal.
func TestG2LostRejection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		cfg      []byte
		byCallee bool
		re       string // the re-INVITE in its request IDs
		undo     []string
	}{
		{"rollback", rollbackCfg, false, "2-c", []string{"rb"}},
		{"restore", kamailio.G2, false, "2-c", []string{"v1-xo", "v1-xa"}},
		{"callee", kamailio.G2, true, "1-e", []string{"v1-xo", "v1-xa"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newNGModel(t)
			k := startCfg(t, tc.cfg, uaList, m.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			id := "lost-" + tc.name
			callee, caller := newUA(t, "callee", answerSDP), newUA(t, "f-"+id, offer)
			c := k.dial(id, offer, callee)
			first := callee.next(t, "INVITE")
			other := callee
			if tc.byCallee {
				other = caller
				k.post(strings.Replace(c.fromCallee(held), "sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, 1))
			} else {
				c.cseq++
				c.post(c.in("INVITE", c.from.LocalAddr().String(), hold))
			}
			rid := fmt.Sprintf("%x-%s-", md5.Sum([]byte(id)), tc.re)
			m.next(t, "offer", rid+"ro")
			refuse := receive(t, other.later, "re-INVITE at the other side")
			k.restart()
			refuse(180)
			(&rawUA{c: callee.c, tag: "callee"}).reply(rawMsg{first, net.UDPAddrFromAddrPort(k.sip)}, "488 Rejected", "")
			c.stray(2)
			if len(m.got) != 0 {
				t.Errorf("before the refusal the relay got\n%s", <-m.got)
			}
			refuse(488)
			for _, step := range tc.undo {
				req := recv(t, m.got, step)
				if got, want := ngField(req, "dra-request-id"), rid+step; got != want {
					t.Errorf("the relay got request %s, want %s", got, want)
				}
				if claim, epoch := ngField(req, "dra-claim-uid"), ngField(req, "dra-relay-epoch"); claim != "claim-1" || epoch != "ep-1" {
					t.Errorf("%s has claim %q and epoch %q, want the call's", step, claim, epoch)
				}
			}
			refuse(488)
			c.stray(4)
			if len(m.got) != 0 {
				t.Errorf("after the undo the relay got\n%s", <-m.got)
			}
		})
	}
}

// After a re-INVITE that succeeded, a refusal of the next one, which a restart
// cut off, restores the exchange of the first.
func TestG2LostRejectionSecond(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	u.re.Store(200)
	c := k.dial("lost-second", offer, u)
	if _, r := c.send("INVITE", hold); r.Status != 200 {
		t.Fatalf("first re-INVITE: final response %d, want 200", r.Status)
	}
	c.ack()
	u.re.Store(0)
	c.cseq++
	c.post(c.in("INVITE", c.from.LocalAddr().String(), offer))
	m.next(t, "offer", "-3-c-ro")
	refuse := receive(t, u.later, "second re-INVITE at the callee")
	k.restart()
	refuse(488)
	rid := fmt.Sprintf("%x-3-c-", md5.Sum([]byte(c.id)))
	for _, step := range []string{"v2-xo", "v2-xa"} {
		if got := ngField(recv(t, m.got, step), "dra-request-id"); got != rid+step {
			t.Errorf("the relay got request %s, want %s", got, rid+step)
		}
	}
}

// Once the callee's own re-INVITE has succeeded after the restart, a refusal
// of the one that the restart cut off undoes nothing.
func TestG2LostRejectionLate(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, caller := newUA(t, "callee", answerSDP), newUA(t, "f-lost-late", offer)
	caller.re.Store(200)
	c := k.dial("lost-late", offer, callee)
	c.cseq++
	c.post(c.in("INVITE", c.from.LocalAddr().String(), hold))
	refuse := receive(t, callee.later, "re-INVITE at the callee")
	k.restart()
	k.post(strings.Replace(c.fromCallee(held), "sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, 1))
	m.next(t, "answer", "-1-f-lost-late-a")
	callee.next(t, "SIP/2.0 200")
	refuse(488)
	c.stray(1)
	if len(m.got) != 0 {
		t.Errorf("after the callee's exchange the relay got\n%s", <-m.got)
	}
}

// Kamailio killed while the relay has the rollback has not acknowledged the
// refusal: the next copy gets the same rollback again.
func TestG2KilledDuringRollback(t *testing.T) {
	m := newNGModel(t)
	k := startCfg(t, rollbackCfg, uaList, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("killed", offer, u)
	c.cseq++
	c.post(c.in("INVITE", c.from.LocalAddr().String(), hold))
	refuse := receive(t, u.later, "re-INVITE at the callee")
	defer m.hold("6:dra-op", 0)()
	refuse(488)
	first := ngField(m.next(t, "query", ""), "dra-request-id")
	k.restart()
	// Copies the first Kamailio sent.
	for len(m.got) > 0 {
		<-m.got
	}
	refuse(488)
	if got := ngField(m.next(t, "query", ""), "dra-request-id"); got != first {
		t.Errorf("after the restart the relay got request %s, want %s again", got, first)
	}
}

// While the re-INVITE's transaction is there, a rejection outside it, with the
// call's IDs and another Via branch, undoes nothing, and the callee's 200 goes
// through.
func TestG2RejectionOutsideTransaction(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("outside", offer, u)
	u.next(t, "INVITE")
	c.cseq++
	c.post(c.in("INVITE", c.from.LocalAddr().String(), hold))
	m.next(t, "offer", "-2-c-ro")
	accept := receive(t, u.later, "re-INVITE at the callee")
	forged := bytes.Replace(u.next(t, "INVITE"), []byte("branch=z9hG4bK"), []byte("branch=z9hG4bKx"), 1)
	(&rawUA{c: u.c, tag: "callee"}).reply(rawMsg{forged, net.UDPAddrFromAddrPort(k.sip)}, "488 Rejected", "")
	c.stray(1)
	accept(200)
	if req := recv(t, m.got, "answer"); !strings.HasSuffix(ngField(req, "dra-request-id"), "-2-callee-a") {
		t.Errorf("after the rejection the relay got\n%s\nwant the callee's answer", req)
	}
}

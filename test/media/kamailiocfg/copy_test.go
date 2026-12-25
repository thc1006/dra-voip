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
	"strings"
	"testing"
	"time"

	kamailio "github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// A copy of the 2xx of a Call-ID's earlier call is dropped, with and
// without that call's transaction, and the 2xx of its present call reaches
// the caller.
func TestG2CopyOfEarlierCall(t *testing.T) {
	for _, c := range []struct {
		name, from string
		cfg        []byte
	}{
		{"same From tag", "tag=f-", kamailio.G2},
		{"other From tag", "tag=g-", kamailio.G2},
		{"transaction gone", "tag=f-", shortWait(t)},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startCfg(t, c.cfg, uaList, b.sock(1)+b.sock(2))
			k.open(map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2"})
			const id = "again"
			caller, first := newUA(t, "", ""), newRawUA(t)
			caller.send(k, inviteRequest(caller.addr, id, "callee@"+first.addr, offer))
			inv := first.next(t, "INVITE ")
			first.reply(inv, "200 OK", answerSDP)
			resp := caller.next(t, "SIP/2.0 200")
			call := &call{k: k, id: id, u: &ua{c: first.c, addr: first.addr, tag: "callee"}, from: caller.c,
				route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
			call.ack()
			first.next(t, "ACK")
			call.cseq++
			caller.send(k, call.in("BYE", caller.addr, ""))
			first.reply(first.next(t, "BYE "), "200 OK", "")
			k.settled(id)
			if c.name == "transaction gone" {
				k.noTransactions()
			}
			relayed(b, time.Second)

			second, next := newRawUA(t), newUA(t, "", "")
			second.tag = "second"
			next.send(k, strings.NewReplacer("branch=z9hG4bK-", "branch=z9hG4bK-new-", "tag=f-", c.from).
				Replace(inviteRequest(next.addr, id, "callee@"+second.addr, offer)))
			inv2 := second.next(t, "INVITE ")
			first.reply(inv, "200 OK", answerSDP)
			if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-earlier-call tt=callee ci="+id, 10*time.Second); err != nil {
				t.Errorf("%v\nKamailio logged:\n%s", err, k.logLines("G2-"))
			}
			second.reply(inv2, "200 OK", answerSDP)
			if m := next.next(t, "SIP/2.0 200"); !bytes.Contains(m, []byte(";tag=second\r\n")) {
				t.Errorf("the new caller got\n%s\nwant the 200 of its callee", m)
			}
			for _, r := range relayed(b, time.Second) {
				if bytes.Contains(r, []byte("7:command6:answer")) && !bytes.Contains(r, []byte("6:to-tag6:second")) {
					t.Errorf("the relay got an answer that is not the new callee's:\n%s", r)
				}
			}
		})
	}
}

// Once the transactions of a call are gone, copies of the 2xx of its INVITE
// and of the callee's re-INVITE still reach the side that sent the INVITE,
// with the answer of the relay.
func TestG2CopyAfterTransaction(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, shortWait(t), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller, callee := newRawUA(t), newRawUA(t)
	caller.tag = "f-copy"
	post := func(u *rawUA, msg string) {
		t.Helper()
		(&call{k: k, from: u.c}).post(msg)
	}
	post(caller, inviteRequest(caller.addr, "copy", "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	callee.reply(inv, "200 OK", answerSDP)
	resp := caller.next(t, "SIP/2.0 200")
	c := &call{k: k, id: "copy", u: &ua{c: callee.c, addr: callee.addr, tag: "callee"}, from: caller.c,
		route: string(recordRoute.FindSubmatch(resp.b)[1]), cseq: 1}
	c.ack()
	post(callee, c.fromCalleeAt(&ua{addr: caller.addr}, 1, answerSDP))
	re := caller.next(t, "INVITE ")
	caller.reply(re, "200 OK", offer)
	callee.next(t, "SIP/2.0 200")
	k.noTransactions()
	relayed(b, time.Second)

	callee.reply(inv, "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
	caller.reply(re, "200 OK", offer)
	callee.next(t, "SIP/2.0 200")
	answers := 0
	for _, r := range relayed(b, time.Second) {
		answers += bytes.Count(r, []byte("7:command6:answer"))
	}
	if answers != 2 {
		t.Errorf("the relay got %d answers for the two copies, want 2", answers)
	}
}

// After a restart of Kamailio in a call, a copy of the 2xx of either
// side's re-INVITE still reaches the side that sent it.
func TestG2CopyAfterRestart(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, shortWait(t), uaList, b.sock(1))
	cands := map[int]string{1: "1:1:claim-1:ep-1"}
	k.open(cands)
	caller, callee := newRawUA(t), newRawUA(t)
	caller.tag = "f-copy"
	post := func(u *rawUA, msg string) {
		t.Helper()
		(&call{k: k, from: u.c}).post(msg)
	}
	post(caller, inviteRequest(caller.addr, "copy", "callee@"+callee.addr, offer))
	callee.reply(callee.next(t, "INVITE "), "200 OK", answerSDP)
	resp := caller.next(t, "SIP/2.0 200")
	c := &call{k: k, id: "copy", u: &ua{c: callee.c, addr: callee.addr, tag: "callee"}, from: caller.c,
		route: string(recordRoute.FindSubmatch(resp.b)[1]), cseq: 1}
	c.ack()
	callee.next(t, "ACK ")
	k.restart()
	k.open(cands)

	post(callee, c.fromCalleeAt(&ua{addr: caller.addr}, 1, answerSDP))
	re := caller.next(t, "INVITE ")
	caller.reply(re, "200 OK", offer)
	callee.next(t, "SIP/2.0 200")
	k.noTransactions()
	caller.reply(re, "200 OK", offer)
	callee.next(t, "SIP/2.0 200")
	post(callee, strings.NewReplacer("INVITE sip:", "ACK sip:", "1 INVITE", "1 ACK", ";branch=z9hG4bK-", ";branch=z9hG4bK-ack-").
		Replace(c.fromCalleeAt(&ua{addr: caller.addr}, 1, "")))
	caller.next(t, "ACK ")
	c.cseq++
	post(caller, c.in("INVITE", caller.addr, offer))
	re = callee.next(t, "INVITE ")
	callee.reply(re, "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
	k.noTransactions()
	callee.reply(re, "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
}

// shortWait returns g2.cfg with a wait of 1 s before tm drops a
// transaction.
func shortWait(t *testing.T) []byte {
	t.Helper()
	cfg := bytes.Replace(kamailio.G2, []byte(`modparam("tm", "wt_timer", 32000)`), []byte(`modparam("tm", "wt_timer", 1000)`), 1)
	if bytes.Equal(cfg, kamailio.G2) {
		t.Fatal("g2.cfg has no wt_timer of 32 s")
	}
	return cfg
}

// noTransactions waits until tm holds no transaction.
func (k *g2) noTransactions() {
	k.t.Helper()
	if !eventually(func() bool {
		s := rpcStructs(k.kamcmd("tm.stats"))
		return len(s) == 1 && s[0]["current"] == "0"
	}) {
		k.t.Fatalf("tm still holds transactions:\n%s", k.kamcmd("tm.stats"))
	}
}

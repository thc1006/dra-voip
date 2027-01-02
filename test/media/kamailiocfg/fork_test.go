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
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// forkCfg is g2.cfg with WITH_FORK defined.
var forkCfg = append([]byte("#!define WITH_FORK\n"), kamailio.G2...)

// With WITH_FORK, an INVITE whose R-URI has an entry in fork goes to that
// second UA too. When the second answers, the first, which rang, gets a
// CANCEL.
func TestG2Fork(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, forkCfg, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	first, second := newRawUA(t), newRawUA(t)
	k.kamcmd("htable.sets", "fork", "s:sip:callee@"+first.addr, "s:sip:callee@"+second.addr)
	caller := newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "fork", "callee@"+first.addr, offer))
	first.reply(first.next(t, "INVITE "), "180 Ringing", "")
	second.reply(second.next(t, "INVITE "), "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
	first.next(t, "CANCEL ")
}

// topVia reads the branch of the first Via header of a SIP message.
var topVia = regexp.MustCompile(`(?m)^Via: [^;\r]*;branch=([^;\r]+)`)

// Each branch of a forked INVITE has an offer of its own, under a request
// ID of its own and named by the Via branch its UA got, so that the relay
// gives each branch a callee side of its own.
func TestG2ForkOffers(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, forkCfg, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	first, second := newRawUA(t), newRawUA(t)
	k.kamcmd("htable.sets", "fork", "s:sip:callee@"+first.addr, "s:sip:callee@"+second.addr)
	caller := newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "fork-offers", "callee@"+first.addr, offer))
	ids := map[string]string{} // by via-branch
	for _, u := range []*rawUA{first, second} {
		inv := u.next(t, "INVITE ")
		m := topVia.FindSubmatch(inv.b)
		msg, err := sipmsg.Parse(inv.b)
		// The datagram ends with the one body Content-Length gives.
		if m == nil || err != nil || string(msg.Body) != relaySDP || !bytes.HasSuffix(inv.b, []byte("\r\n\r\n"+relaySDP)) {
			t.Fatalf("INVITE at %s has no Via branch, or a body other than the relay's SDP (%v):\n%s", u.addr, err, inv.b)
		}
		ids[string(m[1])] = ""
	}
	for range 2 {
		r := recv(t, b.got, "offer")
		if _, ok := ids[ngField(r, "via-branch")]; !ok || ngField(r, "command") != "offer" {
			t.Fatalf("offer %s names no branch sent, want one of %v", r, ids)
		}
		ids[ngField(r, "via-branch")] = ngField(r, "dra-request-id")
	}
	h := fmt.Sprintf("%x", md5.Sum([]byte("fork-offers")))
	if want := []string{h + "-1-1-o", h + "-1-1-o1"}; !slices.Equal(slices.Sorted(maps.Values(ids)), want) {
		t.Errorf("request IDs by via-branch: %v, want %v", ids, want)
	}
}

// forkCall sends an INVITE of call to first, forked to second, whose To
// tags are first and second.
func forkCall(t *testing.T, call string) (k *g2, b *ngBackend, caller *ua, first, second *rawUA) {
	t.Helper()
	b = newNGBackend(t, false)
	k = startCfg(t, forkCfg, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	first, second = newRawUA(t), newRawUA(t)
	first.tag, second.tag = "first", "second"
	k.kamcmd("htable.sets", "fork", "s:sip:callee@"+first.addr, "s:sip:callee@"+second.addr)
	caller = newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, call, "callee@"+first.addr, offer))
	return k, b, caller, first, second
}

// The branch that answers is the callee: its answer names its branch, the
// record's callee address and To tag are its, and its reply to the
// caller's BYE settles the call. The final failure of the other branch,
// canceled, is no evidence.
func TestG2ForkAnswer(t *testing.T) {
	k, b, caller, first, second := forkCall(t, "fork-answer")
	ring := first.next(t, "INVITE ")
	first.reply(ring, "180 Ringing", "")
	inv := second.next(t, "INVITE ")
	second.reply(inv, "200 OK", answerSDP)
	resp := caller.next(t, "SIP/2.0 200")
	first.reply(first.next(t, "CANCEL "), "200 OK", "")
	first.reply(ring, "487 Request Terminated", "")
	first.next(t, "ACK ")
	answer := recv(t, b.got, "answer")
	for ngField(answer, "command") != "answer" {
		answer = recv(t, b.got, "answer")
	}
	if m := topVia.FindSubmatch(inv.b); m == nil || ngField(answer, "via-branch") != string(m[1]) {
		t.Errorf("answer %s, want the Via branch of the INVITE the second UA got:\n%s", answer, inv.b)
	}
	if rec := k.record("fork-answer"); rec["ea"] != "udp:"+second.addr || rec["tt"] != "second" || rec["ee"] != "" {
		t.Errorf("record %v, want ea udp:%s, tt second and no ee", rec, second.addr)
	}
	c := &call{k: k, id: "fork-answer", u: &ua{c: second.c, addr: second.addr, tag: "second"}, from: caller.c,
		route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
	c.ack()
	c.cseq++
	c.post(c.in("BYE", "127.0.0.1:9", ""))
	second.reply(second.next(t, "BYE "), "200 OK", "")
	k.settled("fork-answer")
}

// One branch's final failure does not end a forked call: the other branch
// may still answer, and its 2xx reaches the caller. The failed branch's
// side at the relay is then deleted, not the call's.
func TestG2ForkBranchFails(t *testing.T) {
	k, _, caller, first, second := forkCall(t, "fork-busy")
	first.reply(first.next(t, "INVITE "), "486 Busy Here", "")
	// tm acknowledges the failure once it has passed the reply route.
	first.next(t, "ACK ")
	second.reply(second.next(t, "INVITE "), "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
	branch := fmt.Sprintf("%x:1:ep-1:b", md5.Sum([]byte("fork-busy")))
	if d := k.deletes(); len(d) != 1 || d[branch] == "" {
		t.Errorf("deletes after the 2xx: %v, want only %s", d, branch)
	}
}

// An RPC that ends a forked call while both branches ring, as in
// TestG2DialogFailedDelete, leaves the record to a 2xx of the second
// branch that comes after the 480, and that UA's BYE settles it.
func TestG2ForkDialogFailedDelete(t *testing.T) {
	k, _, caller, first, second := forkCall(t, "fork-failed-200")
	// calleeEnds sends the BYE under To tag callee.
	second.tag = "callee"
	first.reply(first.next(t, "INVITE "), "180 Ringing", "")
	inv := second.next(t, "INVITE ")
	second.reply(inv, "180 Ringing", "")
	// Until tm has a branch's 180, tm.cancel may send it no CANCEL.
	caller.next(t, "SIP/2.0 180")
	caller.next(t, "SIP/2.0 180")
	k.kamcmd("tm.cancel", "s:fork-failed-200", "s:1")
	first.next(t, "CANCEL ")
	second.next(t, "CANCEL ")
	k.endDialog("fork-failed-200")
	caller.next(t, "SIP/2.0 480")
	second.reply(inv, "200 OK", answerSDP)
	k.dropped("fork-failed-200")
	if rec := k.record("fork-failed-200"); rec["cf"] != "1" {
		t.Errorf("record after the second branch's 2xx: %v, want cf 1", rec)
	}
	k.calleeEnds(second.c, inv.b, "fork-failed-200")
	noFinal(t, caller)
}

// finalFailure waits for the caller's final failure, which tm sends only
// once no branch is left pending.
func finalFailure(t *testing.T, caller *ua) {
	t.Helper()
	for {
		if m := recv(t, caller.got, "final failure at the caller"); bytes.HasPrefix(m, []byte("SIP/2.0 4")) {
			return
		}
	}
}

// An answered forked call goes on after Kamailio restarts with WITH_FORK
// off: the caller's BYE reaches the branch that answered, and the call's
// delete goes to the relay under the caller's From tag.
func TestG2ForkRestartOff(t *testing.T) {
	k, b, caller, first, second := forkCall(t, "fork-restart")
	first.reply(first.next(t, "INVITE "), "180 Ringing", "")
	second.reply(second.next(t, "INVITE "), "200 OK", answerSDP)
	resp := caller.next(t, "SIP/2.0 200")
	c := &call{k: k, id: "fork-restart", u: &ua{c: second.c, addr: second.addr, tag: "second"}, from: caller.c,
		route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
	c.ack()
	second.next(t, "ACK ")
	k.restartWithout("WITH_FORK")
	c.cseq++
	c.post(c.in("BYE", "127.0.0.1:9", ""))
	second.reply(second.next(t, "BYE "), "200 OK", "")
	if d := recv(t, b.deleted, "delete"); ngField(d, "call-id") != "fork-restart" || ngField(d, "from-tag") != "f-fork-restart" {
		t.Errorf("delete %s, want one of fork-restart under f-fork-restart", d)
	}
}

// The fork list is an htable without a database table, so a restart of
// Kamailio empties it until the list is written again.
func TestG2ForkListRestart(t *testing.T) {
	k := startCfg(t, forkCfg, uaList, "")
	dest := []byte("sip:callee@127.0.0.1:5070")
	k.kamcmd("htable.sets", "fork", "s:sip:callee@127.0.0.1:5060", "s:"+string(dest))
	if dump := k.kamcmd("htable.dump", "fork"); !bytes.Contains(dump, dest) {
		t.Fatalf("fork before the restart:\n%s\nwant %s", dump, dest)
	}
	k.restart()
	if dump := k.kamcmd("htable.dump", "fork"); bytes.Contains(dump, dest) {
		t.Errorf("fork after the restart:\n%s\nwant no %s", dump, dest)
	}
}

// A second destination off the UA list is not sent, and the call goes on
// with the first; the first's 486 is then the caller's final reply.
func TestG2ForkUnlisted(t *testing.T) {
	b := newNGBackend(t, false)
	first, second, caller := newRawUA(t), newRawUA(t), newUA(t, "", "")
	k := startCfg(t, forkCfg, listLine(caller.addr)+listLine(first.addr), b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	k.kamcmd("htable.sets", "fork", "s:sip:callee@"+first.addr, "s:sip:callee@"+second.addr)
	caller.send(k, inviteRequest(caller.addr, "fork-unlisted", "callee@"+first.addr, offer))
	inv := first.next(t, "INVITE ")
	first.reply(inv, "180 Ringing", "")
	caller.next(t, "SIP/2.0 180")
	// The dropped second branch says nothing about the call: it rings.
	if rec := k.record("fork-unlisted"); rec["ep"] == "" || rec["ns"] != "" {
		t.Errorf("record while the first UA rings: %v, want ep and no ns", rec)
	}
	if open, _, _ := k.tuple(); open != "1" {
		t.Errorf("evo while the first UA rings: %s, want 1", open)
	}
	first.reply(inv, "486 Busy Here", "")
	finalFailure(t, caller)
	if len(second.got) != 0 {
		t.Errorf("the unlisted second destination got\n%s", (<-second.got).b)
	}
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-UNLISTED-DESTINATION ea=udp:"+second.addr+" ci=fork-unlisted", 10*time.Second); err != nil {
		t.Error(err)
	}
}

// A forked INVITE whose first destination is off the UA list goes to the
// second, and the record keeps the call open while that UA rings.
func TestG2ForkFirstUnlisted(t *testing.T) {
	b := newNGBackend(t, false)
	first, second, caller := newRawUA(t), newRawUA(t), newUA(t, "", "")
	k := startCfg(t, forkCfg, listLine(caller.addr)+listLine(second.addr), b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	k.kamcmd("htable.sets", "fork", "s:sip:callee@"+first.addr, "s:sip:callee@"+second.addr)
	caller.send(k, inviteRequest(caller.addr, "fork-first-unlisted", "callee@"+first.addr, offer))
	second.reply(second.next(t, "INVITE "), "180 Ringing", "")
	caller.next(t, "SIP/2.0 180")
	if rec := k.record("fork-first-unlisted"); rec["ep"] == "" || rec["ns"] != "" || rec["ea"] != "udp:"+second.addr {
		t.Errorf("record while the second UA rings: %v, want ep, ea udp:%s and no ns", rec, second.addr)
	}
	if open, _, _ := k.tuple(); open != "1" {
		t.Errorf("evo while the second UA rings: %s, want 1", open)
	}
	if len(first.got) != 0 {
		t.Errorf("the unlisted first destination got\n%s", (<-first.got).b)
	}
}

// A second destination that the rules take for the caller, its own address
// or another port of an IP that list group 2 knows alone, is not sent.
func TestG2ForkSharedAddress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, list string
		ip         net.IP
	}{
		{"caller", "", net.IPv4(127, 0, 0, 1)},
		{"ip-only", "2 127.0.0.2 32 0\n", net.IPv4(127, 0, 0, 2)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startCfg(t, forkCfg, uaList+tc.list, b.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			first, caller, other := newRawUA(t), newUAOn(t, tc.ip, "", ""), newUAOn(t, tc.ip, "", "")
			second := other
			if tc.name == "caller" {
				second = caller
			}
			call := "fork-shared-" + tc.name
			k.kamcmd("htable.sets", "fork", "s:sip:callee@"+first.addr, "s:sip:callee@"+second.addr)
			caller.send(k, inviteRequest(caller.addr, call, "callee@"+first.addr, offer))
			first.reply(first.next(t, "INVITE "), "486 Busy Here", "")
			finalFailure(t, caller)
			for _, u := range []*ua{caller, other} {
				for len(u.got) > 0 {
					if m := <-u.got; bytes.HasPrefix(m, []byte("INVITE ")) {
						t.Errorf("%s got the INVITE:\n%s", u.addr, m)
					}
				}
			}
			if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-SHARED-ADDRESS ea=udp:"+second.addr+" ci="+call, 10*time.Second); err != nil {
				t.Error(err)
			}
		})
	}
}

// A forked call's second To tag, whose 2xx is dropped after the first
// tag's reached the caller, as a second tag or, once tm ended its branch,
// as one of no transaction, leaves ans tc 1: the caller's side owes a BYE.
// Its copy is dropped too, and a copy of the first tag's 2xx still goes on.
func TestG2ForkSecondTag(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, forkCfg, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	first, second := newRawUA(t), newRawUA(t)
	k.kamcmd("htable.sets", "fork", "s:sip:callee@"+first.addr, "s:sip:callee@"+second.addr)
	caller := newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "fork-second-tag", "callee@"+first.addr, offer))
	a, bInv := first.next(t, "INVITE "), second.next(t, "INVITE ")
	first.replyAs(a, "tag-a", "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
	for i := range 2 {
		second.replyAs(bInv, "tag-b", "200 OK", answerSDP)
		if !eventually(func() bool {
			drops := k.logLines("G2-DROP 2xx-second-tag tt=tag-b ci=fork-second-tag", "G2-DROP 2xx-no-transaction ci=fork-second-tag")
			return strings.Count(drops, "\n") == i+1
		}) {
			t.Fatalf("2xx %d of the second To tag was not dropped:\n%s", i+1, k.logLines("G2-"))
		}
	}
	if v := k.dump("ans")[fmt.Sprintf("%x:tc", md5.Sum([]byte("fork-second-tag")))]; v != "1" {
		t.Errorf("ans tc %q after the second To tag's 2xx, want 1", v)
	}
	noFinal(t, caller)
	first.replyAs(a, "tag-a", "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
	if log := k.settledLog("G2-DROP"); strings.Count(log, "\n") != 2 {
		t.Errorf("want one G2-DROP for each 2xx of the second To tag; Kamailio logged:\n%s", log)
	}
}

// endForkCall acknowledges resp, the 2xx of call id that u answered, and ends
// the call with the caller's BYE, both under the From tag and CSeq of resp.
func endForkCall(t *testing.T, k *g2, caller *ua, u *rawUA, id string, resp []byte) {
	t.Helper()
	msg, err := sipmsg.Parse(resp)
	if err != nil {
		t.Fatal(err)
	}
	c := &call{k: k, id: id, u: &ua{c: u.c, addr: u.addr, tag: u.tag}, from: caller.c,
		route: string(recordRoute.FindSubmatch(resp)[1]), cseq: int(msg.CSeqNum)}
	ft := strings.NewReplacer("tag=f-"+id, "tag="+msg.FromTag)
	c.post(ft.Replace(c.in("ACK", "127.0.0.1:9", "")))
	c.cseq++
	c.post(ft.Replace(c.in("BYE", "127.0.0.1:9", "")))
	u.reply(u.next(t, "BYE "), "200 OK", "")
}

// wantBranchDelete reads the relay's deletes up to call's own and checks
// that the one before it deletes the branch whose UA got inv: its
// via-branch, the caller's From tag and no To tag.
func wantBranchDelete(t *testing.T, b *ngBackend, call string, inv rawMsg) {
	t.Helper()
	var got [][]byte
	for {
		d := recv(t, b.deleted, "the delete of "+call)
		if ngField(d, "via-branch") == "" {
			break
		}
		got = append(got, d)
	}
	m := topVia.FindSubmatch(inv.b)
	id := fmt.Sprintf("%x-1-", md5.Sum([]byte(call)))
	if len(got) != 1 || m == nil || ngField(got[0], "via-branch") != string(m[1]) || ngField(got[0], "from-tag") != "f-"+call ||
		ngField(got[0], "to-tag") != "" || !strings.HasPrefix(ngField(got[0], "dra-request-id"), id) ||
		!strings.HasSuffix(ngField(got[0], "dra-request-id"), "-b") {
		t.Errorf("branch deletes before the call's delete: %q; want one, with from-tag f-%s, no to-tag, request ID %s...-b and the Via branch of\n%s",
			got, call, id, inv.b)
	}
}

// Once a branch answers, the relay gets a delete of the other branch's
// callee side alone, before the call's own delete, and once: the 2xx sent
// again deletes nothing.
func TestG2ForkBranchDelete(t *testing.T) {
	k, b, caller, first, second := forkCall(t, "fork-branch-delete")
	ring := first.next(t, "INVITE ")
	first.reply(ring, "180 Ringing", "")
	inv := second.next(t, "INVITE ")
	second.reply(inv, "200 OK", answerSDP)
	resp := caller.next(t, "SIP/2.0 200")
	second.reply(inv, "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
	endForkCall(t, k, caller, second, "fork-branch-delete", resp)
	wantBranchDelete(t, b, "fork-branch-delete", ring)
}

// When both branches answer, the relay gets one branch delete, of the
// second branch: the second 2xx deletes nothing, dropped or answered.
func TestG2ForkBothAnswer(t *testing.T) {
	k, b, caller, first, second := forkCall(t, "fork-both-answer")
	inv, other := first.next(t, "INVITE "), second.next(t, "INVITE ")
	first.reply(inv, "200 OK", answerSDP)
	resp := caller.next(t, "SIP/2.0 200")
	second.reply(other, "200 OK", answerSDP)
	if !eventually(func() bool {
		for len(b.got) > 0 {
			if r := <-b.got; ngField(r, "command") == "answer" && ngField(r, "to-tag") == "second" {
				return true
			}
		}
		return k.logLines("G2-DROP 2xx-second-tag tt=second ci=fork-both-answer", "G2-DROP 2xx-no-transaction ci=fork-both-answer") != ""
	}) {
		t.Fatalf("Kamailio did not take the second 2xx:\n%s", k.logLines("G2-"))
	}
	endForkCall(t, k, caller, first, "fork-both-answer", resp)
	wantBranchDelete(t, b, "fork-both-answer", other)
}

// Another callee's 2xx counts as a BYE's time in evt, during the call and
// after it: that callee gets no ACK, so it may send media until it gives up
// (RFC 3261 13.3.1.4).
func TestG2ForkBothAnswerTime(t *testing.T) {
	k, _, caller, first, second := forkCall(t, "fork-both-time")
	inv, other := first.next(t, "INVITE "), second.next(t, "INVITE ")
	// A 2xx without a Via branch sets no time.
	branch := append([]byte(";branch="), topVia.FindSubmatch(other.b)[1]...)
	second.reply(rawMsg{bytes.Replace(other.b, branch, nil, 1), other.from}, "200 OK", answerSDP)
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-no-transaction ci=fork-both-time\n", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	first.reply(inv, "200 OK", answerSDP)
	resp := caller.next(t, "SIP/2.0 200")
	byeTime := func() string {
		_, bye, _ := k.tuple()
		return bye
	}
	if got := byeTime(); got != "0" {
		t.Fatalf("evt's BYE time after the first 2xx: %s, want 0", got)
	}
	second.reply(other, "200 OK", answerSDP)
	if !eventually(func() bool { return byeTime() != "0" }) {
		t.Errorf("no BYE time in evt after the second 2xx; Kamailio logged:\n%s", k.logLines("G2-"))
	}
	endForkCall(t, k, caller, first, "fork-both-time", resp)
	k.settled("fork-both-time")
	last := byeTime()
	// Sent again until evt's time, in whole seconds, is a later one.
	if !eventually(func() bool {
		second.reply(other, "200 OK", answerSDP)
		return byeTime() != last
	}) {
		t.Errorf("evt's BYE time is still %s after a second 2xx that came after the call; Kamailio logged:\n%s", last, k.logLines("G2-"))
	}
}

// A branch whose offer failed is not sent, and has no side at the relay to
// delete: once the other answers, the relay gets the call's delete alone.
func TestG2ForkBranchNotOffered(t *testing.T) {
	b := newNGBackend(t, false)
	fail := fmt.Sprintf("%x-1-1-o1", md5.Sum([]byte("fork-not-offered")))
	b.failOn.Store(&fail)
	k := startCfg(t, forkCfg, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	first, second := newRawUA(t), newRawUA(t)
	k.kamcmd("htable.sets", "fork", "s:sip:callee@"+first.addr, "s:sip:callee@"+second.addr)
	caller := newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "fork-not-offered", "callee@"+first.addr, offer))
	first.reply(first.next(t, "INVITE "), "200 OK", answerSDP)
	endForkCall(t, k, caller, first, "fork-not-offered", caller.next(t, "SIP/2.0 200"))
	if d := recv(t, b.deleted, "the call's delete"); ngField(d, "via-branch") != "" {
		t.Errorf("first delete %s, want the call's", d)
	}
	// The line may not be in the log yet.
	if !eventuallyWithin(time.Minute, func() bool {
		return strings.Contains(k.logLines("G2-BRANCH-NOT-OFFERED"), "ci=fork-not-offered")
	}) {
		t.Errorf("the second branch was offered:\n%s", k.logLines("G2-"))
	}
}

// The branch delete goes out from the delete route, as the call's: a relay
// that does not answer it holds up no 2xx, and it goes on to be sent
// under its request ID until the relay answers.
func TestG2ForkBranchDeleteQueued(t *testing.T) {
	k, b, caller, first, second := forkCall(t, "fork-branch-queued")
	ring := first.next(t, "INVITE ")
	m := topVia.FindSubmatch(ring.b)
	if m == nil {
		t.Fatalf("no Via branch in\n%s", ring.b)
	}
	// The relay leaves unanswered any delete of the first branch.
	drop := "10:via-branch" + strconv.Itoa(len(m[1])) + ":" + string(m[1])
	b.dropOn.Store(&drop)
	first.reply(ring, "180 Ringing", "")
	second.reply(second.next(t, "INVITE "), "200 OK", answerSDP)
	// Waiting on the relay, the worker would send the 2xx only after
	// rtpengine_tout_ms times rtpengine_retr, 5 s.
	var resp []byte
	for end := time.After(2500 * time.Millisecond); resp == nil; {
		select {
		case m := <-caller.got:
			if bytes.HasPrefix(m, []byte("SIP/2.0 200")) {
				resp = m
			}
		case <-end:
			t.Fatal("no 2xx at the caller while the relay holds the branch delete")
		}
	}
	recv(t, b.deleted, "the branch delete")
	b.dropOn.Store(nil)
	endForkCall(t, k, caller, second, "fork-branch-queued", resp)
	id := fmt.Sprintf("%x-1-1-b", md5.Sum([]byte("fork-branch-queued")))
	for {
		d := recv(t, b.deleted, "the call's delete")
		if ngField(d, "via-branch") == "" {
			break
		}
		if ngField(d, "dra-request-id") != id || ngField(d, "via-branch") != string(m[1]) {
			t.Fatalf("delete %s, want %s for the Via branch of\n%s", d, id, ring.b)
		}
	}
}

// A branch delete whose via-branch is gone is abandoned, not sent as the
// call's delete, and its reclaim leaves the call's state.
func TestG2ForkBranchDeleteNoVia(t *testing.T) {
	k, b, caller, first, second := forkCall(t, "fork-branch-novia")
	ring := first.next(t, "INVITE ")
	m := topVia.FindSubmatch(ring.b)
	if m == nil {
		t.Fatalf("no Via branch in\n%s", ring.b)
	}
	// The relay leaves the first send unanswered, and the via-branch goes
	// meanwhile.
	drop := "10:via-branch" + strconv.Itoa(len(m[1])) + ":" + string(m[1])
	b.dropOn.Store(&drop)
	first.reply(ring, "180 Ringing", "")
	second.reply(second.next(t, "INVITE "), "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
	recv(t, b.deleted, "the branch delete")
	h := fmt.Sprintf("%x", md5.Sum([]byte("fork-branch-novia")))
	k.kamcmd("htable.delete", "delb", "s:"+h+":1:ep-1:b")
	// rtpengine_tout_ms times rtpengine_retr, 5 s, and a round.
	if !eventuallyWithin(15*time.Second, func() bool {
		return k.logLines("G2-DELETE-ABANDONED no-parameters key="+h+":1:ep-1:b") != ""
	}) {
		t.Fatalf("the branch delete was not abandoned:\n%s", k.logLines("G2-"))
	}
	for len(b.deleted) > 0 {
		if d := <-b.deleted; ngField(d, "via-branch") == "" {
			t.Errorf("delete %s, want none of the whole call", d)
		}
	}
	k.kamcmd("pv.shvSet", "delmax", "int", "1000")
	// delmax and three rounds.
	k.rounds(5)
	if v, ok := k.dump("dels")[h+":1:ep-1:b"]; ok {
		t.Fatalf("branch delete not reclaimed: dels %s", v)
	}
	if _, ok := k.dump("callset")[h]; !ok {
		t.Errorf("no callset key of the call after its branch delete was reclaimed")
	}
}

// A branch delete removed delmax after it ended leaves the call's state:
// without its callset key, a 2xx sent again would be dropped.
func TestG2ForkBranchReclaimed(t *testing.T) {
	k, b, caller, first, second := forkCall(t, "fork-branch-reclaimed")
	k.kamcmd("pv.shvSet", "delmax", "int", "1000")
	first.reply(first.next(t, "INVITE "), "180 Ringing", "")
	inv := second.next(t, "INVITE ")
	second.reply(inv, "200 OK", answerSDP)
	resp := caller.next(t, "SIP/2.0 200")
	recv(t, b.deleted, "the branch delete")
	h := fmt.Sprintf("%x", md5.Sum([]byte("fork-branch-reclaimed")))
	// delmax and three rounds.
	k.rounds(5)
	if v, ok := k.dump("dels")[h+":1:ep-1:b"]; ok {
		t.Fatalf("branch delete not reclaimed: dels %s", v)
	}
	if v, ok := k.dump("delb")[h+":1:ep-1:b"]; ok {
		t.Errorf("delb keeps %s after the branch delete was reclaimed", v)
	}
	if _, ok := k.dump("callset")[h]; !ok {
		t.Errorf("no callset key of the call after its branch delete was reclaimed")
	}
	// The 2xx sent again records no second branch delete.
	second.reply(inv, "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
	k.rounds(2)
	if v, ok := k.dump("dels")[h+":1:ep-1:b"]; ok || len(b.deleted) > 0 {
		t.Errorf("after the 2xx was sent again: dels %q, %d deletes at the relay; want neither", v, len(b.deleted))
	}
	endForkCall(t, k, caller, second, "fork-branch-reclaimed", resp)
}

// A Call-ID used again after the reclaim of its forked call's deletes gets
// a branch delete of its own: the reclaim of the call's delete removes the
// fork's bd key.
func TestG2ForkCallIDReuse(t *testing.T) {
	const id = "fork-reuse"
	k, b, caller, first, second := forkCall(t, id)
	k.kamcmd("pv.shvSet", "delmax", "int", "1000")
	first.reply(first.next(t, "INVITE "), "180 Ringing", "")
	second.reply(second.next(t, "INVITE "), "200 OK", answerSDP)
	endForkCall(t, k, caller, second, id, caller.next(t, "SIP/2.0 200"))
	recv(t, b.deleted, "the branch delete")
	recv(t, b.deleted, "the call's delete")
	h := fmt.Sprintf("%x", md5.Sum([]byte(id)))
	// delmax and three rounds.
	k.rounds(5)
	if v, ok := k.dump("dels")[h+":1:ep-1"]; ok {
		t.Fatalf("the call's delete not reclaimed: dels %s", v)
	}
	// Another caller's INVITE, with its own branch and From tag.
	caller.send(k, strings.NewReplacer("branch=z9hG4bK-", "branch=z9hG4bK-again-", "tag=f-", "tag=g-").
		Replace(inviteRequest(caller.addr, id, "callee@"+first.addr, offer)))
	ring := first.next(t, "INVITE ")
	first.reply(ring, "180 Ringing", "")
	second.reply(second.next(t, "INVITE "), "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
	m := topVia.FindSubmatch(ring.b)
	if d := recv(t, b.deleted, "the second call's branch delete"); m == nil || ngField(d, "via-branch") != string(m[1]) {
		t.Errorf("delete %s, want one of the Via branch of\n%s", d, ring.b)
	}
}

// A forked call of a Call-ID whose earlier forked call's delete is not yet
// reclaimed goes to another set, and gets a branch delete of its own and
// its 2xx, whichever To tag answers it.
func TestG2ForkReuseOtherSet(t *testing.T) {
	t.Parallel()
	for _, tag := range []string{"second", "other"} {
		t.Run(tag, func(t *testing.T) {
			id := "fork-reuse-set-" + tag
			b := newNGBackend(t, false)
			k := startCfg(t, forkCfg, uaList, b.sock(1)+b.sock(2))
			k.open(map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2"})
			first, second := newRawUA(t), newRawUA(t)
			first.tag, second.tag = "first", "second"
			k.kamcmd("htable.sets", "fork", "s:sip:callee@"+first.addr, "s:sip:callee@"+second.addr)
			caller := newUA(t, "", "")
			caller.send(k, inviteRequest(caller.addr, id, "callee@"+first.addr, offer))
			first.reply(first.next(t, "INVITE "), "180 Ringing", "")
			second.reply(second.next(t, "INVITE "), "200 OK", answerSDP)
			endForkCall(t, k, caller, second, id, caller.next(t, "SIP/2.0 200"))
			recv(t, b.deleted, "the branch delete")
			recv(t, b.deleted, "the call's delete")
			caller.send(k, strings.NewReplacer("branch=z9hG4bK-", "branch=z9hG4bK-again-", "tag=f-", "tag=g-", "CSeq: 1 ", "CSeq: 2 ").
				Replace(inviteRequest(caller.addr, id, "callee@"+first.addr, offer)))
			ring := first.next(t, "INVITE ")
			first.reply(ring, "180 Ringing", "")
			second.replyAs(second.next(t, "INVITE "), tag, "200 OK", answerSDP)
			caller.next(t, "SIP/2.0 200")
			m := topVia.FindSubmatch(ring.b)
			if d := recv(t, b.deleted, "the second call's branch delete"); m == nil || ngField(d, "via-branch") != string(m[1]) {
				t.Errorf("delete %s, want one of the Via branch of\n%s", d, ring.b)
			}
		})
	}
}

// busyFork has both branches of a forked INVITE refuse it, and waits for
// the call's delete.
func busyFork(t *testing.T, b *ngBackend, caller *ua, first, second *rawUA) {
	t.Helper()
	first.reply(first.next(t, "INVITE "), "486 Busy Here", "")
	second.reply(second.next(t, "INVITE "), "486 Busy Here", "")
	finalFailure(t, caller)
	recv(t, b.deleted, "the call's delete")
}

// forkAgain sends a second forked INVITE of call id, with CSeq 2 and a From
// tag of its own, whose branch 1 offer on set fails, and has the first
// branch answer it. The relay gets the call's delete alone: branch 1 has no
// side to delete.
func forkAgain(t *testing.T, k *g2, b *ngBackend, caller *ua, first *rawUA, id string, set int) {
	t.Helper()
	fail := fmt.Sprintf("%x-2-%d-o1", md5.Sum([]byte(id)), set)
	b.failOn.Store(&fail)
	caller.send(k, strings.NewReplacer("branch=z9hG4bK-", "branch=z9hG4bK-again-", "tag=f-", "tag=g-", "CSeq: 1 ", "CSeq: 2 ").
		Replace(inviteRequest(caller.addr, id, "callee@"+first.addr, offer)))
	first.reply(first.next(t, "INVITE "), "200 OK", answerSDP)
	endForkCall(t, k, caller, first, id, caller.next(t, "SIP/2.0 200"))
	if d := recv(t, b.deleted, "the second call's delete"); ngField(d, "via-branch") != "" {
		t.Errorf("first delete of the second call %s, want the call's", d)
	}
}

// A forked call refused on both branches leaves its branch 1 offered. A
// later call of the Call-ID, whose branch 1 offer fails, sends no branch
// delete, after the reclaim of the first call's delete or on another set
// before it.
func TestG2ForkReuseOfferFailed(t *testing.T) {
	t.Parallel()
	t.Run("after reclaim", func(t *testing.T) {
		const id = "fork-reuse-reclaimed"
		k, b, caller, first, second := forkCall(t, id)
		k.kamcmd("pv.shvSet", "delmax", "int", "1000")
		busyFork(t, b, caller, first, second)
		// delmax and three rounds.
		k.rounds(5)
		if v, ok := k.dump("dels")[fmt.Sprintf("%x:1:ep-1", md5.Sum([]byte(id)))]; ok {
			t.Fatalf("the call's delete not reclaimed: dels %s", v)
		}
		forkAgain(t, k, b, caller, first, id, 1)
	})
	t.Run("another set", func(t *testing.T) {
		const id = "fork-reuse-other-set"
		b := newNGBackend(t, false)
		k := startCfg(t, forkCfg, uaList, b.sock(1)+b.sock(2))
		k.open(map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2"})
		first, second := newRawUA(t), newRawUA(t)
		first.tag, second.tag = "first", "second"
		k.kamcmd("htable.sets", "fork", "s:sip:callee@"+first.addr, "s:sip:callee@"+second.addr)
		caller := newUA(t, "", "")
		caller.send(k, inviteRequest(caller.addr, id, "callee@"+first.addr, offer))
		busyFork(t, b, caller, first, second)
		// The first call's delete keeps the next INVITE off its set.
		set := 2
		if _, ok := k.deletes()[fmt.Sprintf("%x:2:ep-2", md5.Sum([]byte(id)))]; ok {
			set = 1
		}
		forkAgain(t, k, b, caller, first, id, set)
	})
}

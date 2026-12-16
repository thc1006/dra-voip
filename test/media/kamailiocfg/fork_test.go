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
	"crypto/md5"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
// may still answer, and its 2xx reaches the caller.
func TestG2ForkBranchFails(t *testing.T) {
	k, _, caller, first, second := forkCall(t, "fork-busy")
	first.reply(first.next(t, "INVITE "), "486 Busy Here", "")
	// tm acknowledges the failure once it has passed the reply route.
	first.next(t, "ACK ")
	second.reply(second.next(t, "INVITE "), "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
	if d := k.deletes(); len(d) != 0 {
		t.Errorf("deletes after the 2xx: %v, want none", d)
	}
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
	cfg := filepath.Join(k.spec.Mounts[0].Host, "g2.cfg")
	text, err := os.ReadFile(cfg)
	if err == nil {
		err = os.WriteFile(cfg, bytes.TrimPrefix(text, []byte("#!define WITH_FORK\n")), 0o644)
	}
	if err != nil {
		t.Fatalf("rewriting %s without WITH_FORK: %v", cfg, err)
	}
	k.restart()
	c.cseq++
	c.post(c.in("BYE", "127.0.0.1:9", ""))
	second.reply(second.next(t, "BYE "), "200 OK", "")
	if d := recv(t, b.deleted, "delete"); ngField(d, "call-id") != "fork-restart" || ngField(d, "from-tag") != "f-fork-restart" {
		t.Errorf("delete %s, want one of fork-restart under f-fork-restart", d)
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
	second.replyAs(bInv, "tag-b", "200 OK", answerSDP)
	if !eventually(func() bool {
		return k.logLines("G2-DROP 2xx-second-tag tt=tag-b ci=fork-second-tag", "G2-DROP 2xx-no-transaction ci=fork-second-tag") != ""
	}) {
		t.Fatalf("the second 2xx was not dropped:\n%s", k.logLines("G2-"))
	}
	if v := k.dump("ans")[fmt.Sprintf("%x:tc", md5.Sum([]byte("fork-second-tag")))]; v != "1" {
		t.Errorf("ans tc %q after the second To tag's 2xx, want 1", v)
	}
	noFinal(t, caller)
}

// endForkCall acknowledges resp, the 2xx of call id that u answered, and ends
// the call with the caller's BYE.
func endForkCall(t *testing.T, k *g2, caller *ua, u *rawUA, id string, resp []byte) {
	t.Helper()
	c := &call{k: k, id: id, u: &ua{c: u.c, addr: u.addr, tag: u.tag}, from: caller.c,
		route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
	c.ack()
	c.cseq++
	c.post(c.in("BYE", "127.0.0.1:9", ""))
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
	if !strings.Contains(k.logLines("G2-BRANCH-NOT-OFFERED"), "ci=fork-not-offered") {
		t.Errorf("the second branch was offered:\n%s", k.logLines("G2-"))
	}
}

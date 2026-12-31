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
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// relayed returns what b got within wait, the requests and the deletes.
func relayed(b *ngBackend, wait time.Duration) [][]byte {
	var got [][]byte
	end := time.After(wait)
	for {
		select {
		case r := <-b.got:
			got = append(got, r)
		case r := <-b.deleted:
			got = append(got, r)
		case <-end:
			return got
		}
	}
}

// An INVITE whose From or To tag is no RFC 3261 token, or whose Call-ID has
// white space, "=" or a NUL byte, gets 400 before any offer.
func TestG2InviteCallIDAndTags(t *testing.T) {
	t.Parallel()
	for _, v := range []struct{ name, old, new string }{
		{"Call-ID", "Call-ID: ids-ci\r\n", "Call-ID: ids-ci x\r\n"},
		{"Call-ID with =", "Call-ID: ids-ci\r\n", "Call-ID: ids-ci=x\r\n"},
		{"Call-ID with NUL", "Call-ID: ids-ci\r\n", "Call-ID: ids-ci\x00x\r\n"},
		{"From tag", ";tag=f-ids-ci\r\n", ";tag=\"f x\"\r\n"},
		{"From tag with colon", ";tag=f-ids-ci\r\n", ";tag=\"f:x\"\r\n"},
		{"To tag", ">\r\nCall-ID:", ">;tag=\"t x\"\r\nCall-ID:"},
	} {
		t.Run(v.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startG2(t, b.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			callee, _ := newCallee(t, "", 486)
			raw, m := k.request("INVITE", func(me string) string {
				return strings.Replace(inviteRequest(me, "ids-ci", "callee@"+callee, offer), v.old, v.new, 1)
			})
			if m.Status != 400 {
				t.Errorf("the caller got\n%s\nwant 400", raw)
			}
			for _, r := range relayed(b, 3*time.Second) {
				t.Errorf("the relay got\n%s\nwant nothing", r)
			}
			if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-IDS-REFUSED rm=INVITE src=udp:127.0.0.1:", 10*time.Second); err != nil {
				t.Error(err)
			}
			if l := k.settledLog("G2-IDS-REFUSED"); strings.Contains(l, "ids-ci") {
				t.Errorf("the log has the Call-ID:\n%s", l)
			}
		})
	}
}

// Call-IDs and tags of RFC 3261 go on, with every symbol a Call-ID word or
// a token may have.
func TestG2LegalCallIDAndTags(t *testing.T) {
	t.Parallel()
	for _, v := range []struct{ name, old, new string }{
		{"Call-ID at host", "Call-ID: ids-ok\r\n", "Call-ID: x.ci-1@10.0.0.1\r\n"},
		{"Call-ID at IPv6 address", "Call-ID: ids-ok\r\n", "Call-ID: x-ci@[2001:db8::1]\r\n"},
		{"Call-ID word", "Call-ID: ids-ok\r\n", "Call-ID: aZ9-.!%*_+`'~()<>:\\\"/[]?{}@b\r\n"},
		{"From tag", ";tag=f-ids-ok\r\n", ";tag=aZ9-.!%*_+`'~\r\n"},
	} {
		t.Run(v.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startG2(t, b.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			callee, _ := newCallee(t, "", 486)
			raw, m := k.request("INVITE", func(me string) string {
				return strings.Replace(inviteRequest(me, "ids-ok", "callee@"+callee, offer), v.old, v.new, 1)
			})
			if m.Status != 486 {
				t.Errorf("the caller got\n%s\nwant 486", raw)
			}
		})
	}
}

// A 2xx whose To tag has every symbol a token may have is answered.
func TestG2AnswerTokenToTag(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 200, "aZ9-.!%*_+`'~")
	if raw, m := k.invite("ids-tt-ok", "callee@"+callee); m.Status != 200 {
		t.Errorf("the caller got\n%s\nwant 200", raw)
	}
}

// A 2xx whose To tag is no token gets 500: no answer, the call's delete and
// ans tc 0.
func TestG2AnswerToTag(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 200, `"t x"`)
	raw, m := k.invite("ids-tt", "callee@"+callee)
	if m.Status != 500 {
		t.Errorf("the caller got\n%s\nwant 500", raw)
	}
	for _, r := range relayed(b, 3*time.Second) {
		if bytes.Contains(r, []byte("7:command6:answer")) {
			t.Errorf("the relay got\n%s\nwant no answer", r)
		}
	}
	wantDelete(t, k.deletes(), "ids-tt", 1)
	if v := k.dump("ans")[fmt.Sprintf("%x:tc", md5.Sum([]byte("ids-tt")))]; v != "0" {
		t.Errorf("ans tc of ids-tt is %q, want 0", v)
	}
	log := fmt.Sprintf("G2-BAD-IDS rs=200 src=udp:%s cih=%x\n", callee, md5.Sum([]byte("ids-tt")))
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, log, 10*time.Second); err != nil {
		t.Error(err)
	}
}

// A 2xx whose Call-ID has white space and is not the request's gets 500, with
// ans tc 0 under the request's Call-ID.
func TestG2AnswerCallID(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller, callee := newUA(t, "", ""), newRawUA(t)
	caller.send(k, inviteRequest(caller.addr, "ids-rc", "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	inv.b = bytes.Replace(inv.b, []byte("Call-ID: ids-rc\r\n"), []byte("Call-ID: ids rc\r\n"), 1)
	callee.reply(inv, "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 500")
	if v := k.dump("ans")[fmt.Sprintf("%x:tc", md5.Sum([]byte("ids-rc")))]; v != "0" {
		t.Errorf("ans tc of ids-rc is %q, want 0", v)
	}
}

// A provisional reply whose To tag is no token is dropped, and the call goes
// on to its 2xx.
func TestG2ProvisionalToTag(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller, callee := newUA(t, "", ""), newRawUA(t)
	caller.send(k, inviteRequest(caller.addr, "ids-pr", "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	callee.replyAs(inv, `"t x"`, "180 Ringing", "")
	end := time.After(2 * time.Second)
wait:
	for {
		select {
		case m := <-caller.got:
			if !bytes.HasPrefix(m, []byte("SIP/2.0 100 ")) {
				t.Errorf("before the 200 the caller got\n%s\nwant only 100", m)
			}
		case <-end:
			break wait
		}
	}
	callee.reply(inv, "200 OK", answerSDP)
	for {
		m := recv(t, caller.got, "a final reply at the caller")
		if bytes.HasPrefix(m, []byte("SIP/2.0 180 ")) {
			t.Errorf("the caller got\n%s\nwant no 180", m)
		}
		if bytes.HasPrefix(m, []byte("SIP/2.0 1")) {
			continue
		}
		if !bytes.HasPrefix(m, []byte("SIP/2.0 200 ")) {
			t.Errorf("the caller got\n%s\nwant 200", m)
		}
		break
	}
}

// A 183 with SDP whose Call-ID or CSeq is not its INVITE's is dropped, and
// the call goes on to its 2xx.
func TestG2ProvisionalIDsDiffer(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	for i, v := range []struct{ call, old, new string }{
		{"pr-ci", "Call-ID: pr-ci\r\n", "Call-ID: pr-ci2\r\n"},
		{"pr-cs", "CSeq: 1 INVITE\r\n", "CSeq: 2 INVITE\r\n"},
	} {
		caller, callee := newUA(t, "", ""), newRawUA(t)
		caller.calls.Store("pr-ci2", true)
		caller.send(k, inviteRequest(caller.addr, v.call, "callee@"+callee.addr, offer))
		inv := callee.next(t, "INVITE ")
		callee.reply(rawMsg{bytes.Replace(inv.b, []byte(v.old), []byte(v.new), 1), inv.from}, "183 Session Progress", answerSDP)
		if !eventually(func() bool { return strings.Count(k.logLines("G2-DROP"), "reply-ids-differ rs=183 ") == i+1 }) {
			t.Fatalf("%s: no G2-DROP reply-ids-differ; Kamailio logged:\n%s", v.call, k.logLines("G2-"))
		}
		callee.reply(inv, "200 OK", answerSDP)
		for {
			m := recv(t, caller.got, "200 at the caller")
			if bytes.HasPrefix(m, []byte("SIP/2.0 183 ")) {
				t.Errorf("%s: the caller got\n%s", v.call, m)
			}
			if bytes.HasPrefix(m, []byte("SIP/2.0 200 ")) {
				break
			}
		}
	}
	if log := k.settledLog("G2-DROP"); strings.Count(log, "\n") != 2 {
		t.Errorf("want one G2-DROP for each 183; Kamailio logged:\n%s", log)
	}
}

// A final failure whose To tag is no token goes on to the caller without
// SDP, and the call's delete is recorded.
func TestG2FailureToTag(t *testing.T) {
	t.Parallel()
	for _, v := range []struct{ name, sdp string }{
		{"no SDP", ""},
		{"SDP", answerSDP},
	} {
		t.Run(v.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startG2(t, b.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			caller, callee := newUA(t, "", ""), newRawUA(t)
			caller.send(k, inviteRequest(caller.addr, "ids-fail", "callee@"+callee.addr, offer))
			callee.replyAs(callee.next(t, "INVITE "), `"t x"`, "486 Busy Here", v.sdp)
			if m := caller.next(t, "SIP/2.0 486"); bytes.Contains(m, []byte("application/sdp")) || bytes.Contains(m, []byte("v=0")) {
				t.Errorf("the caller got\n%s\nwant no SDP", m)
			}
			wantDelete(t, k.deletes(), "ids-fail", 1)
		})
	}
}

// A final reply to a re-INVITE whose To tag is no token, or whose Call-ID,
// From tag or CSeq is not the request's, ends the call: a 2xx gets 500, a
// failure goes on, and both sides get a BYE.
func TestG2ReinviteReplyBadIDs(t *testing.T) {
	t.Parallel()
	for _, v := range []struct{ name, status, sdp, want, tag, old, new string }{
		{"2xx To tag", "200 OK", held, "SIP/2.0 500", `"t x"`, ";tag=callee", ""},
		{"failure To tag", "486 Busy Here", "", "SIP/2.0 486", `"t x"`, ";tag=callee", ""},
		{"2xx Call-ID", "200 OK", held, "SIP/2.0 500", "callee", "Call-ID: ids-re\r\n", "Call-ID: ids-re2\r\n"},
		{"failure CSeq", "486 Busy Here", "", "SIP/2.0 486", "callee", "CSeq: 2 INVITE\r\n", "CSeq: 3 INVITE\r\n"},
	} {
		t.Run(v.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startG2(t, b.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			caller, callee := newUA(t, "", ""), newRawUA(t)
			caller.send(k, inviteRequest(caller.addr, "ids-re", "callee@"+callee.addr, offer))
			callee.reply(callee.next(t, "INVITE "), "200 OK", answerSDP)
			resp := caller.next(t, "SIP/2.0 200")
			c := &call{k: k, id: "ids-re", u: &ua{addr: callee.addr, tag: callee.tag}, from: caller.c, route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
			c.ack()
			c.cseq++
			caller.send(k, c.in("INVITE", caller.addr, hold))
			inv := callee.next(t, "INVITE ")
			inv.b = bytes.Replace(inv.b, []byte(v.old), []byte(v.new), 1)
			callee.replyAs(inv, v.tag, v.status, v.sdp)
			callee.next(t, "BYE ")
			// The BYE may come first: a failure goes out after the route.
			got := map[string]bool{}
			for len(got) < 2 {
				m := recv(t, caller.got, v.want+" and a BYE at the caller")
				for _, w := range []string{v.want, "BYE"} {
					if bytes.HasPrefix(m, []byte(w+" ")) {
						got[w] = true
					}
				}
			}
		})
	}
}

// A 2xx whose Call-ID, From tag or CSeq is not its INVITE's ends the call
// as a 2xx with a bad To tag does.
func TestG2AnswerIDsDiffer(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	ringing(t, k, "c2", newUA(t, "", ""), newRawUA(t))
	for _, v := range []struct{ call, old, new string }{
		{"reply-ci", "Call-ID: reply-ci\r\n", "Call-ID: c2\r\n"},
		{"reply-ft", ";tag=f-reply-ft\r\n", ";tag=f-c2\r\n"},
		{"reply-cs", "CSeq: 1 INVITE\r\n", "CSeq: 2 INVITE\r\n"},
	} {
		caller, callee := newUA(t, "", ""), newRawUA(t)
		inv := ringing(t, k, v.call, caller, callee)
		inv.b = bytes.Replace(inv.b, []byte(v.old), []byte(v.new), 1)
		callee.reply(inv, "200 OK", answerSDP)
		caller.next(t, "SIP/2.0 500")
		for _, r := range relayed(b, 3*time.Second) {
			if bytes.Contains(r, []byte("7:command6:answer")) {
				t.Errorf("%s: the relay got\n%s\nwant no answer", v.call, r)
			}
		}
		wantDelete(t, k.deletes(), v.call, 1)
		if tc := k.dump("ans")[fmt.Sprintf("%x:tc", md5.Sum([]byte(v.call)))]; tc != "0" {
			t.Errorf("ans tc of %s is %q, want 0", v.call, tc)
		}
	}
	h := fmt.Sprintf("%x", md5.Sum([]byte("c2")))
	for key := range k.dump("ans") {
		if strings.HasPrefix(key, h) {
			t.Errorf("unexpected ans key %s", key)
		}
	}
}

// A final failure whose Call-ID is not the request's goes on to the caller,
// and the call's delete is recorded.
func TestG2FailureCallIDDiffers(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller, callee := newUA(t, "", ""), newRawUA(t)
	inv := ringing(t, k, "fail-ci", caller, callee)
	inv.b = bytes.Replace(inv.b, []byte("Call-ID: fail-ci\r\n"), []byte("Call-ID: fail-ci2\r\n"), 1)
	caller.calls.Store("fail-ci2", true)
	callee.reply(inv, "486 Busy Here", "")
	caller.next(t, "SIP/2.0 486")
	wantDelete(t, k.deletes(), "fail-ci", 1)
}

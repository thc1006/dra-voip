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
	"strings"
	"testing"
)

// sessionExpires is the Session-Expires of the session refreshes here.
const sessionExpires = "Session-Expires: 90;refresher=uac\r\n"

// timer is msg with the headers of a session refresh (RFC 4028).
func timer(msg string) string {
	return strings.Replace(msg, "Max-Forwards: 70\r\n", "Max-Forwards: 70\r\nSupported: timer\r\n"+sessionExpires+"Min-SE: 90\r\n", 1)
}

// fromCalleeAt is the callee's re-INVITE with sdp to caller, with CSeq n.
func (c *call) fromCalleeAt(caller *ua, n int, sdp string) string {
	return strings.NewReplacer("sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, "CSeq: 1 ", fmt.Sprintf("CSeq: %d ", n),
		"-callee\r\n", fmt.Sprintf("-callee-%d\r\n", n)).Replace(c.fromCallee(sdp))
}

// A session refresh by re-INVITE (RFC 4028) carries the side's SDP as it
// was. From either side it goes to the relay as any re-INVITE does, and its
// timer headers reach the other side and come back in the 2xx.
func TestG2RefreshReinvite(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u, caller := newUA(t, "callee", answerSDP), newUA(t, "f-refresh", offer)
	for _, x := range []*ua{u, caller} {
		x.re.Store(200)
		x.reSDP.Store(new(x.sdp))
	}
	c := k.dial("refresh", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	u.next(t, "INVITE")
	h := fmt.Sprintf("%x", md5.Sum([]byte("refresh")))
	relay := func(who, id, sdp string) {
		t.Helper()
		if req := recv(t, b.got, who+"'s offer"); !bytes.Contains(req, []byte(id)) || !bytes.Contains(req, []byte(sdpField(sdp))) {
			t.Errorf("%s's offer has not %s or its SDP unchanged:\n%s", who, id, req)
		}
		recv(t, b.got, who+"'s answer")
	}
	for i := 1; i <= 2; i++ {
		c.cseq++
		raw, m := k.requestFrom(c.from, "caller's refresh", func(me string) string { return timer(c.in("INVITE", me, offer)) })
		if m.Status != 200 || string(m.Body) != relaySDP || !bytes.Contains(raw, []byte(sessionExpires)) {
			t.Fatalf("caller's refresh %d: got\n%s\nwant a 200 with the relay's SDP and %q", i, raw, sessionExpires)
		}
		c.ack()
		if req := u.next(t, "INVITE"); !bytes.Contains(req, []byte(sessionExpires)) {
			t.Errorf("the callee got\n%s\nwant %q", req, sessionExpires)
		}
		relay("caller", fmt.Sprintf("%s-%d-c-ro", h, c.cseq), offer)

		u.send(k, timer(c.fromCalleeAt(caller, i, answerSDP)))
		if req := caller.next(t, "INVITE"); !bytes.Contains(req, []byte(sessionExpires)) {
			t.Errorf("the caller got\n%s\nwant %q", req, sessionExpires)
		}
		if raw := u.next(t, "SIP/2.0 200"); !bytes.Contains(raw, []byte(sessionExpires)) {
			t.Fatalf("callee's refresh %d: got\n%s\nwant a 200 with %q", i, raw, sessionExpires)
		}
		relay("callee", fmt.Sprintf("%s-%d-e-ro", h, i), answerSDP)
	}
	var vars map[string]string
	if !eventually(func() bool {
		vars = k.dlgVars("refresh")
		return vars["xo"] == leg(5, "o", "e", "callee", "f-refresh", answerSDP) && vars["xa"] == leg(5, "a", "e", "callee", "f-refresh", offer)
	}) {
		t.Errorf("record %q and %q, want the callee's last refresh as version 5", vars["xo"], vars["xa"])
	}
}

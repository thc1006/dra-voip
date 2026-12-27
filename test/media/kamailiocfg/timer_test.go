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
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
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

// mediaAt returns where the SDP of the SIP message raw puts the audio.
func mediaAt(t *testing.T, raw []byte) netip.AddrPort {
	t.Helper()
	m, err := sipmsg.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return audioAt(t, m.Body)
}

// audioAt returns where sdp puts the audio.
func audioAt(t *testing.T, sdp []byte) netip.AddrPort {
	t.Helper()
	s, err := sipmsg.ParseSDP(sdp)
	if err != nil || s.Audio == nil {
		t.Fatalf("no audio in\n%s\n(%v)", sdp, err)
	}
	return netip.AddrPortFrom(s.ConnAddr, s.Audio.Port)
}

// Refreshes by re-INVITE from each side keep the relay's address and port
// in what each side gets, and take no new sockets. A refreshee that gets
// no refresh in time ends the call with a BYE, and the relay closes the
// call's sockets after its delete delay of 30 s.
func TestG2RefreshKeepsRelayPorts(t *testing.T) {
	r := startRTPengine(t, g0a.RTPengineImage)
	k := startG2(t, fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s:%d');\n", r.IP, r.NGPort))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u, caller := newUA(t, "callee", answerSDP), newUA(t, "f-refresh-ports", offer)
	for _, x := range []*ua{u, caller} {
		x.re.Store(200)
		x.reSDP.Store(new(x.sdp))
	}
	idle := r.sockets(t)
	c := k.dial("refresh-ports", offer, u)
	toCaller, toCallee := audioAt(t, []byte(c.answer)), mediaAt(t, u.next(t, "INVITE"))
	busy := r.sockets(t)
	for i := 1; i <= 3; i++ {
		raw, m := c.send("INVITE", offer)
		if m.Status != 200 {
			t.Fatalf("caller's refresh %d: got\n%s\nwant 200", i, raw)
		}
		c.ack()
		if got, at := mediaAt(t, raw), mediaAt(t, u.next(t, "INVITE")); got != toCaller || at != toCallee {
			t.Errorf("caller's refresh %d: relay at %v for the caller and %v for the callee, want %v and %v", i, got, at, toCaller, toCallee)
		}
		u.send(k, c.fromCalleeAt(caller, i, answerSDP))
		if got, at := mediaAt(t, caller.next(t, "INVITE")), mediaAt(t, u.next(t, "SIP/2.0 200")); got != toCaller || at != toCallee {
			t.Errorf("callee's refresh %d: relay at %v for the caller and %v for the callee, want %v and %v", i, got, at, toCaller, toCallee)
		}
	}
	if n := r.sockets(t); n != busy {
		t.Errorf("%d media sockets after six refreshes, want the %d of the call", n, busy)
	}
	u.send(k, strings.NewReplacer("INVITE sip:", "BYE sip:", "4 INVITE", "4 BYE").Replace(c.fromCalleeAt(caller, 4, "")))
	caller.next(t, "BYE")
	if !eventuallyWithin(45*time.Second, func() bool { return r.sockets(t) == idle }) {
		t.Errorf("%d media sockets 45 s after the BYE, want the %d before the call", r.sockets(t), idle)
	}
}

// With WITH_UPDATE_REFRESH the callee may refresh by UPDATE too. Kamailio
// restarted without it answers 488 to both refreshes pjsua sends, without a
// body and then with an offer, logs each, and the relay gets nothing; the
// refreshee's BYE then gets the call its delete. Restarted with it again, a call set up
// before the first restart refreshes by UPDATE again.
func TestG2UpdateRefreshRestart(t *testing.T) {
	b := newNGBackend(t, false)
	on := append([]byte("#!define WITH_UPDATE_REFRESH\n"), kamailio.G2...)
	k := startCfg(t, on, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	caller := newUA(t, "f-update-off", offer)
	off, kept := k.dial("update-off", offer, u), k.dial("update-kept", offer, u)
	for range 4 {
		recv(t, b.got, "offer or answer")
	}
	update := func(n int, sdp string) string {
		return strings.ReplaceAll(off.fromCalleeAt(caller, n, sdp), "INVITE", "UPDATE")
	}
	u.send(k, update(1, ""))
	caller.next(t, "UPDATE")
	u.next(t, "SIP/2.0 200")
	cfg := filepath.Join(k.spec.Mounts[0].Host, "g2.cfg")
	restart := func(b []byte) {
		t.Helper()
		if err := os.WriteFile(cfg, b, 0o644); err != nil {
			t.Fatal(err)
		}
		k.restart()
	}
	restart(kamailio.G2)
	for i, sdp := range []string{"", answerSDP} {
		u.send(k, update(2+i, sdp))
		if raw := u.next(t, "SIP/2.0"); !bytes.HasPrefix(raw, []byte("SIP/2.0 488 ")) {
			t.Errorf("UPDATE %d after the restart without WITH_UPDATE_REFRESH: got\n%s\nwant 488", i+1, raw)
		}
	}
	if len(b.got) != 0 {
		t.Errorf("the relay got\n%s", <-b.got)
	}
	const line = "G2-UPDATE-REFUSED ci=update-off"
	eventually(func() bool { return strings.Count(k.logLines(line), "\n") >= 2 })
	if n := strings.Count(k.settledLog(line), "\n"); n != 2 {
		t.Errorf("%d G2-UPDATE-REFUSED lines of the call, want one for each refused UPDATE", n)
	}
	u.send(k, strings.NewReplacer("INVITE sip:", "BYE sip:", "4 INVITE", "4 BYE").Replace(off.fromCalleeAt(caller, 4, "")))
	caller.next(t, "BYE")
	if req := recv(t, b.deleted, "delete"); !bytes.Contains(req, []byte("update-off")) {
		t.Errorf("delete after the BYE is not the call's:\n%s", req)
	}
	restart(on)
	if _, m := kept.send("UPDATE", ""); m.Status != 200 {
		t.Errorf("UPDATE of the kept call with WITH_UPDATE_REFRESH again: final response %d, want 200", m.Status)
	}
}

// pjsuaRefresh is pjsuaOffer as pjsua 2.18 offers it again in a refresh
// after an answer of PCMU alone: without the formats the answer dropped.
var pjsuaRefresh = strings.NewReplacer("4005641185 4005641185", "4005641185 4005641186", "RTP/AVP 0 120", "RTP/AVP 0",
	"a=rtpmap:120 telephone-event/8000\r\n", "", "a=fmtp:120 0-16\r\n", "").Replace(pjsuaOffer)

// A refresh that offers only the formats the last answer kept keeps the
// call's codec: it reaches the relay with that offer and gets the 200. The
// answering side offering formats it did not answer changes the codecs,
// with the profile in either case.
func TestG2RefreshTrimmedOffer(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	pcma := strings.NewReplacer("RTP/AVP 0", "rtp/avp 8", "rtpmap:0 PCMU", "rtpmap:8 PCMA").Replace(answerSDP)
	for i, tc := range []struct{ name, answer, sdp string }{
		{"the caller's formats", answerSDP, strings.Replace(answerSDP, "RTP/AVP 0\r\n", "RTP/AVP 0 120\r\na=rtpmap:120 telephone-event/8000\r\n", 1)},
		{"PCMA in lower case", answerSDP, pcma},
		{"PCMA after an answer in lower case", strings.Replace(answerSDP, "RTP/AVP", "rtp/avp", 1), pcma},
	} {
		u := newUA(t, "callee", tc.answer)
		c := k.dial(fmt.Sprintf("trimmed-%d", i), pjsuaOffer, u)
		recv(t, b.got, "offer")
		recv(t, b.got, "answer")
		u.send(k, c.fromCallee(tc.sdp))
		if raw := u.next(t, "SIP/2.0"); !bytes.HasPrefix(raw, []byte("SIP/2.0 488 Codec Change\r\n")) {
			t.Errorf("callee's re-INVITE with %s: got\n%s\nwant 488 Codec Change", tc.name, raw)
		}
	}
	u := newUA(t, "callee", answerSDP)
	u.re.Store(200)
	u.reSDP.Store(new(answerSDP))
	c := k.dial("trimmed", pjsuaOffer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	if raw, m := c.send("INVITE", pjsuaRefresh); m.Status != 200 {
		t.Fatalf("refresh with the trimmed offer: got\n%s\nwant 200", raw)
	}
	c.ack()
	if req := recv(t, b.got, "offer of the refresh"); !bytes.Contains(req, []byte(sdpField(pjsuaRefresh))) {
		t.Errorf("the refresh's offer has not its SDP unchanged:\n%s", req)
	}
	recv(t, b.got, "answer of the refresh")
}

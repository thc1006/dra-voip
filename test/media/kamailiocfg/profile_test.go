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
	"strconv"
	"strings"
	"testing"
)

// The profile takes PCMU, PCMA or both, then at most one
// telephone-event/8000 with at most one fmtp, and refuses with 488 and a
// Warning any other format list or format.
func TestG2InviteProfileFormats(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 486)
	te := "a=rtpmap:120 telephone-event/8000\r\n"
	pcma := strings.NewReplacer("RTP/AVP 0 120", "RTP/AVP 8 101", "rtpmap:0 PCMU", "rtpmap:8 PCMA",
		"120 telephone", "101 telephone", "fmtp:120 0-16", "fmtp:101 0-15").Replace(pjsuaOffer)
	crypto := "a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:WVNfX19zZW1jdGwgKCkgewkyMjA7fQp9CnVubGVz\r\n"
	for i, tc := range []struct {
		name, sdp string
		ok        bool
	}{
		{name: "PCMA and telephone-event 101", sdp: pcma, ok: true},
		{name: "PCMU, PCMA and telephone-event", sdp: strings.Replace(pjsuaOffer, " 0 120", " 0 8 120", 1), ok: true},
		{name: "no fmtp", sdp: strings.Replace(pjsuaOffer, "a=fmtp:120 0-16\r\n", "", 1), ok: true},
		{name: "upper case", sdp: strings.Replace(pjsuaOffer, "telephone-event", "TELEPHONE-Event", 1), ok: true},
		{name: "LF line ends", sdp: strings.ReplaceAll(pjsuaOffer, "\r\n", "\n"), ok: true},
		{name: "64 lines", sdp: pjsuaOffer + strings.Repeat("a=x\r\n", 49), ok: true},
		{name: "16 kHz", sdp: strings.Replace(pjsuaOffer, "event/8000", "event/16000", 1)},
		{name: "two telephone-events", sdp: strings.Replace(strings.Replace(pjsuaOffer, " 0 120", " 0 120 121", 1),
			te, te+"a=rtpmap:121 telephone-event/8000\r\n", 1)},
		{name: "telephone-event first", sdp: strings.Replace(pjsuaOffer, " 0 120", " 120 0", 1)},
		{name: "telephone-event alone", sdp: strings.Replace(pjsuaOffer, " 0 120", " 120", 1)},
		{name: "opus", sdp: strings.Replace(strings.Replace(pjsuaOffer, " 0 120", " 0 96", 1), te, "a=rtpmap:96 opus/48000/2\r\n", 1)},
		{name: "no rtpmap", sdp: strings.Replace(pjsuaOffer, te, "", 1)},
		{name: "rtpmap twice", sdp: strings.Replace(pjsuaOffer, te, te+te, 1)},
		{name: "rtpmap before the m-line", sdp: strings.Replace(strings.Replace(pjsuaOffer, te, "", 1),
			"a=X-nat:0\r\n", "a=X-nat:0\r\na=rtpmap: telephone-event/8000\r\n", 1)},
		// offer's session-level c= gives the second m-line an address, so the SDP parses.
		{name: "second audio m-line", sdp: offer + "m=audio 40002 RTP/AVP 0\r\n"},
		{name: "rtpmap off the m-line", sdp: pjsuaOffer + "a=rtpmap:97 telephone-event/8000\r\n"},
		{name: "PCMA as 0", sdp: strings.Replace(pjsuaOffer, "rtpmap:0 PCMU", "rtpmap:0 PCMA", 1)},
		{name: "PCMU twice", sdp: strings.Replace(pjsuaOffer, " 0 120", " 0 0", 1)},
		{name: "PT 128", sdp: strings.ReplaceAll(pjsuaOffer, "120", "128")},
		{name: "two fmtp", sdp: pjsuaOffer + "a=fmtp:120 0-15\r\n"},
		{name: "fmtp of PCMU", sdp: pjsuaOffer + "a=fmtp:0 0-15\r\n"},
		{name: "fmtp not of events", sdp: strings.Replace(pjsuaOffer, "a=fmtp:120 0-16", "a=fmtp:120 events=all", 1)},
		{name: "NUL before an m-line", sdp: offer + "a=x\x00\r\nm=video 4002 RTP/AVP 96\r\n"},
		{name: "NUL before SDES", sdp: offer + "a=x\x00\r\n" + crypto},
		{name: "NUL before G.722", sdp: strings.Replace(offer, "RTP/AVP 0\r\n", "RTP/AVP 0\x00 9 0\r\n", 1)},
		{name: "NUL before IPv6", sdp: strings.Replace(pjsuaOffer, "4001 IN IP4 10.77.10.21", "4001\x00 IN IP6 ::1", 1)},
		{name: "vertical tab before SDES", sdp: offer + "\x0b" + crypto},
		{name: "CR in a line", sdp: offer + "a=x\ry\r\n"},
		{name: "two CRs at a line end", sdp: offer + "a=x\r\r\n"},
		{name: "CR at the end", sdp: offer + "a=x\r"},
		{name: "line without =", sdp: pjsuaOffer + "ax\r\n"},
		{name: "no line end", sdp: strings.TrimSuffix(pjsuaOffer, "\r\n")},
		{name: "65 lines", sdp: pjsuaOffer + strings.Repeat("a=x\r\n", 50)},
	} {
		raw, m := k.inviteSDP("formats-"+strconv.Itoa(i), "callee@"+callee, tc.sdp)
		if tc.ok {
			if req := recv(t, b.got, tc.name); m.Status != 486 || !bytes.Contains(req, []byte(sdpField(tc.sdp))) {
				t.Errorf("%s: final response %d and offer\n%s\nwant the callee's 486 and the SDP unchanged", tc.name, m.Status, req)
			}
			continue
		}
		if m.Status != 488 || !bytes.Contains(raw, []byte("\r\nWarning: 305 ")) {
			t.Errorf("%s: got\n%s\nwant a 488 with a 305 Warning", tc.name, raw)
		}
		if len(b.got) != 0 {
			t.Errorf("%s: the refused offer reached set 1:\n%s", tc.name, <-b.got)
		}
	}
}

// A loop that Kamailio's limit cuts short leaves the rest of the SDP
// unread, and the offer is refused.
func TestG2InviteProfileLoopLimit(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	k.kamcmd("cfg.set_now_int", "core", "max_while_loops", "10")
	// A relayed INVITE gets the callee's 486 at once, not a timeout.
	callee, _ := newCallee(t, "", 486)
	sdp := offer + strings.Repeat("a=x\r\n", 10) + "a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:WVNfX19zZW1jdGwgKCkgewkyMjA7fQp9CnVubGVz\r\n"
	if raw, m := k.inviteSDP("loop-limit", "callee@"+callee, sdp); m.Status != 488 || len(b.got) != 0 {
		t.Errorf("INVITE past the loop limit: got\n%s\nwant 488 and no offer at set 1", raw)
	}
}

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
	"strconv"
	"strings"
	"testing"
)

// pjsuaAnswer is the answer of the callee's pjsua in the G0 run of
// pjsuaOffer.
const pjsuaAnswer = "v=0\r\n" +
	"o=- 4005641185 4005641186 IN IP4 10.77.10.22\r\n" +
	"s=pjmedia\r\n" +
	"b=AS:84\r\n" +
	"t=0 0\r\n" +
	"a=X-nat:0\r\n" +
	"m=audio 4000 RTP/AVP 0 120\r\n" +
	"c=IN IP4 10.77.10.22\r\n" +
	"b=TIAS:64000\r\n" +
	"a=rtcp:4001 IN IP4 10.77.10.22\r\n" +
	"a=sendrecv\r\n" +
	"a=rtpmap:0 PCMU/8000\r\n" +
	"a=rtpmap:120 telephone-event/8000\r\n" +
	"a=fmtp:120 0-16\r\n" +
	"a=ssrc:131062915 cname:2ac274466ec5661b\r\n"

// pjsuaHold is pjsuaOffer put on hold.
var pjsuaHold = strings.Replace(pjsuaOffer, "a=sendrecv", "a=sendonly", 1)

// A re-INVITE keeps the format list of this side's last SDP, telephone-event
// included: dropping or renumbering it is a codec change.
func TestG2ReinviteTelephoneEvent(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", pjsuaAnswer)
	u.re.Store(200)
	for i, tc := range []struct {
		name, sdp string
		status    int
	}{
		{name: "hold", sdp: pjsuaHold, status: 200},
		{name: "dropped", sdp: strings.NewReplacer(" 0 120", " 0", "a=rtpmap:120 telephone-event/8000\r\n", "",
			"a=fmtp:120 0-16\r\n", "").Replace(pjsuaOffer), status: 488},
		{name: "renumbered", sdp: strings.ReplaceAll(pjsuaOffer, "120", "101"), status: 488},
	} {
		c := k.dial("te-reinvite-"+strconv.Itoa(i), pjsuaOffer, u)
		recv(t, b.got, "offer")
		recv(t, b.got, "answer")
		raw, m := c.send("INVITE", tc.sdp)
		if m.Status != tc.status {
			t.Errorf("%s: got\n%s\nwant %d", tc.name, raw, tc.status)
			continue
		}
		if tc.status == 488 {
			if !bytes.Contains(raw, []byte("\r\nWarning: 305 ")) || len(b.got) != 0 {
				t.Errorf("%s: got\n%s\nwant a 305 Warning and no offer to the relay", tc.name, raw)
			}
			continue
		}
		c.ack()
		if req := recv(t, b.got, "offer of the re-INVITE"); !bytes.Contains(req, []byte(sdpField(tc.sdp))) {
			t.Errorf("%s: the re-INVITE's offer has not its SDP unchanged:\n%s", tc.name, req)
		}
		recv(t, b.got, "answer of the re-INVITE")
	}
}

// With pjsua's SDPs and a Call-ID, tags, Claim UID and epoch as long as
// real ones, each NG request of a call and its re-INVITE fits the gate:
// 1117 bytes from Kamailio, 1024 on to RTPengine without the dra-* keys.
func TestG2ReinvitePjsuaSize(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(123456789))
	epoch := "ep-e4978ddd56e7fc21ffccff0123"
	k.open(map[int]string{123456789: "1:1:0f8e2b1c-7d4a-4c5e-9b3f-2a6d1e0c9b8a:" + epoch})
	u := newUA(t, strings.Repeat("t", 32), pjsuaAnswer)
	u.re.Store(200)
	c := k.dial(strings.Repeat("c", 32), pjsuaOffer, u)
	if raw, m := c.send("INVITE", pjsuaHold); m.Status != 200 {
		t.Fatalf("re-INVITE: got\n%s\nwant 200", raw)
	}
	for _, what := range []string{"offer", "answer", "offer of the re-INVITE", "answer of the re-INVITE"} {
		req := recv(t, b.got, what)
		// The cookie and its space, and the longest CSeq and source
		// address, as in TestG2InviteOfferSize.
		in := len(req) + 24 + 9 + 6
		if what == "answer of the re-INVITE" {
			// The callee answers a re-INVITE with held; pjsua's is longer.
			in += len(pjsuaAnswer) - len(held)
		}
		// The gate's cookie is the epoch, a dash and a count.
		out := in - 24 + len(epoch) + 1 + 10 + 1
		for _, key := range []string{"dra-claim-uid", "dra-proto", "dra-relay-epoch", "dra-request-id"} {
			v := ngField(req, key)
			out -= len(fmt.Sprintf("%d:%s%d:%s", len(key), key, len(v), v))
		}
		if in > 1117 || out > 1024 {
			t.Errorf("%s: %d bytes from Kamailio, %d to RTPengine; want at most 1117 and 1024:\n%s", what, in, out, req)
		}
		t.Logf("%s: %d bytes from Kamailio, %d to RTPengine", what, in, out)
	}
}

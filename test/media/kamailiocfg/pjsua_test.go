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
	"testing"
)

// pjsuaOffer is the offer of the pjsua in the G0 image, run with the G0
// arguments, as a G0 run logged it.
const pjsuaOffer = "v=0\r\n" +
	"o=- 4005641185 4005641185 IN IP4 10.77.10.21\r\n" +
	"s=pjmedia\r\n" +
	"b=AS:84\r\n" +
	"t=0 0\r\n" +
	"a=X-nat:0\r\n" +
	"m=audio 4000 RTP/AVP 0 120\r\n" +
	"c=IN IP4 10.77.10.21\r\n" +
	"b=TIAS:64000\r\n" +
	"a=rtcp:4001 IN IP4 10.77.10.21\r\n" +
	"a=sendrecv\r\n" +
	"a=rtpmap:0 PCMU/8000\r\n" +
	"a=rtpmap:120 telephone-event/8000\r\n" +
	"a=fmtp:120 0-16\r\n" +
	"a=ssrc:607915501 cname:66d78f1434352d63\r\n"

// pjsua offers telephone-event beside PCMU even with every other codec
// disabled, and the relay gets that offer unchanged.
func TestG2InvitePjsuaOffer(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 486)
	if _, m := k.inviteSDP("pjsua-offer", "callee@"+callee, pjsuaOffer); m.Status != 486 {
		t.Errorf("INVITE with pjsua's offer: final response %d, want the callee's 486", m.Status)
	}
	if req := recv(t, b.got, "offer"); !bytes.Contains(req, []byte(sdpField(pjsuaOffer))) {
		t.Errorf("the offer to set 1 has not pjsua's SDP unchanged:\n%s", req)
	}
}

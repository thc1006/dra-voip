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

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// srtpCfg is g2.cfg with WITH_SRTP defined.
var srtpCfg = append([]byte("#!define WITH_SRTP\n"), kamailio.G2...)

// key is an SDES key line of the profile's suite.
const key = "a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:WVNfX19zZW1jdGwgKCkgewkyMjA7fQp9CnVubGVz\r\n"

// sdes is offer with SDES-SRTP: RTP/SAVP and key.
var sdes = strings.NewReplacer("RTP/AVP", "RTP/SAVP", "a=sendrecv", key+"a=sendrecv").Replace(offer)

// With WITH_SRTP, an SDES offer of the profile is taken, and its call's
// offers and answers ask the relay to recrypt and to offer only the
// profile's suite. An SRTP offer outside the profile still gets 488 before
// any NG request, and a 2xx with a key outside it gets no answer.
func TestG2SRTP(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, srtpCfg, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", strings.Replace(sdes, "o=- 1 1", "o=- 2 1", 1))
	c := k.dial("srtp", sdes, u)
	u.re.Store(200)
	if _, m := c.send("INVITE", strings.Replace(sdes, "a=sendrecv", "a=sendonly", 1)); m.Status != 200 {
		t.Errorf("SRTP re-INVITE: final response %d, want 200", m.Status)
	}
	for _, cmd := range []string{"offer", "answer", "offer", "answer"} {
		if r := recv(t, b.got, cmd); ngField(r, "command") != cmd || !bytes.Contains(r, []byte("5:flagsl7:recrypte")) ||
			!bytes.Contains(r, []byte("4:SDESl28:only-AES_CM_128_HMAC_SHA1_80e")) {
			t.Errorf("NG request %s, want an %s with the flag recrypt and SDES only-AES_CM_128_HMAC_SHA1_80", r, cmd)
		}
	}
	unauth := strings.Replace(sdes, key, strings.TrimSuffix(key, "\r\n")+" UNAUTHENTICATED_SRTP\r\n", 1)
	for name, sdp := range map[string]string{
		"savpf":       strings.Replace(sdes, "RTP/SAVP", "RTP/SAVPF", 1),
		"dtls":        strings.Replace(sdes, "RTP/SAVP", "UDP/TLS/RTP/SAVP", 1) + "a=fingerprint:sha-256 4A:AD:B9\r\n",
		"aes256":      strings.Replace(sdes, "AES_CM_128_HMAC_SHA1_80", "AES_256_CM_HMAC_SHA1_80", 1),
		"fingerprint": sdes + "a=fingerprint:sha-256 4A:AD:B9\r\n",
		"avpkey":      strings.Replace(sdes, "RTP/SAVP", "RTP/AVP", 1),
		"unauth":      unauth,
		"tab":         strings.Replace(sdes, key, strings.TrimSuffix(key, "\r\n")+"\tUNAUTHENTICATED_SRTP\r\n", 1),
		"unenc":       strings.Replace(sdes, key, strings.TrimSuffix(key, "\r\n")+" UNENCRYPTED_SRTP\r\n", 1),
		"suites":      strings.Replace(sdes, key, strings.Replace(key, "_80", "_32", 1)+strings.Replace(key, ":1 ", ":2 ", 1), 1),
		"session":     strings.Replace(strings.Replace(sdes, key, "", 1), "t=0 0\r\n", "t=0 0\r\n"+key, 1),
	} {
		if _, m := k.inviteSDP("srtp-"+name, "callee@"+u.addr, sdp); m.Status != 488 {
			t.Errorf("%s offer: final response %d, want 488", name, m.Status)
		}
	}
	if len(b.got) != 0 {
		t.Errorf("an offer outside the profile reached the relay:\n%s", <-b.got)
	}
	// A key's lifetime and MKI are part of its key parameter.
	callee, _ := newCallee(t, "", 486)
	mki := strings.Replace(sdes, key, strings.TrimSuffix(key, "\r\n")+"|2^20|1:4\r\n", 1)
	if _, m := k.inviteSDP("srtp-mki", "callee@"+callee, mki); m.Status != 486 || !bytes.Contains(recv(t, b.got, "offer with MKI"), []byte("|2^20|1:4")) {
		t.Errorf("offer with a lifetime and MKI: final response %d, want the callee's 486 and the key in the offer", m.Status)
	}
	// RTPengine would give the caller the session parameter of a 2xx's key.
	weak := newUA(t, "callee", strings.Replace(unauth, "o=- 1 1", "o=- 2 1", 1))
	k.untilEarly = true
	if raw, m := k.inviteSDP("srtp-answer", "callee@"+weak.addr, sdes); m.Status >= 200 {
		t.Errorf("the caller got a final response to a 2xx with a session parameter:\n%s", raw)
	}
	k.untilEarly = false
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-answer-keys tt=callee ci=srtp-answer", 10*time.Second); err != nil {
		t.Error(err)
	}
	for len(b.got) > 0 {
		if r := <-b.got; ngField(r, "command") == "answer" {
			t.Errorf("a 2xx with a session parameter got an answer:\n%s", r)
		}
	}
	wantDelete(t, k.deletes(), "srtp-answer", 1)
}

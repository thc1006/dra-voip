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
	u.reSDP.Store(new(strings.Replace(u.sdp, "a=sendrecv", "a=recvonly", 1)))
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

// keyParams are the key parameters after inline: of an SDES key, and
// whether the profile takes them.
var keyParams = map[string]bool{
	keyChars:                     true,
	keyChars + "|2^48":           true,
	keyChars + "|99999999999999": true,
	keyChars + "|1:128":          true,
	keyChars + "|2^20|1:4":       true,
	keyChars + " ":               true,

	keyChars[1:]:                  false,
	keyChars[1:] + "=":            false,
	keyChars[1:] + "-":            false,
	keyChars + "==":               false,
	keyChars + "|2^0":             false,
	keyChars + "|2^49":            false,
	keyChars + "|0|1:4":           false,
	keyChars + "|281474976710657": false,
	keyChars + "|1:0":             false,
	keyChars + "|1:129":           false,
	keyChars + "|2^20|1":          false,
	keyChars + "|1:4\t":           false,
}

// keyChars is the key and salt of key, in base64.
var keyChars = strings.TrimSuffix(key[strings.Index(key, "inline:")+len("inline:"):], "\r\n")

// With WITH_SRTP, an offer or a 2xx goes on only with a key whose
// parameters the relay takes, one on a line. The attribute's name is in
// lower case, and a blank line, where the relay stops reading, is refused.
func TestG2SRTPKeyParams(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, srtpCfg, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 486)
	lines := map[string]bool{
		strings.Replace(key, "crypto", "CRYPTO", 1): false,
		strings.Replace(key, "a=", "A=", 1):         false,
		"\r\n" + key:                                false,
		strings.Replace(key, "\r\n", "|1:4;inline:"+keyChars+"|2:4\r\n", 1): false, // RTPengine reads the first alone
	}
	for p, ok := range keyParams {
		lines[strings.Replace(key, keyChars, p, 1)] = ok
	}
	n := 0
	for line, ok := range lines {
		n++
		sdp := strings.Replace(sdes, key, line, 1)
		want := 488
		if ok {
			want = 486
		}
		if _, m := k.inviteSDP(fmt.Sprintf("key-offer-%d", n), "callee@"+callee, sdp); m.Status != want {
			t.Errorf("offer with %q: final response %d, want %d", line, m.Status, want)
		}
		id := fmt.Sprintf("key-answer-%d", n)
		k.untilEarly = !ok
		_, m := k.inviteSDP(id, "callee@"+newUA(t, "callee", strings.Replace(sdp, "o=- 1 1", "o=- 2 1", 1)).addr, sdes)
		k.untilEarly = false
		if ok != (m.Status == 200) {
			t.Errorf("2xx with %q: final response %d, want a 200 %v", line, m.Status, ok)
		}
		if !ok {
			wantDelete(t, k.deletes(), id, 1)
		}
	}
}

// With WITH_SRTP, a 2xx to an SDES offer needs a key over RTP/SAVP, in its
// only media section: any other gets no answer, and the call's delete is
// recorded. An RTP/AVP offer needs no key.
func TestG2SRTPAnswerRefused(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, srtpCfg, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	k.dial("no-key-avp-offer", offer, newUA(t, "callee", answerSDP))
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	savp := strings.Replace(answerSDP, "RTP/AVP", "RTP/SAVP", 1)
	keyed := strings.Replace(sdes, "o=- 1 1", "o=- 2 1", 1)
	k.untilEarly = true
	for id, answer := range map[string]string{
		"no-key-avp":         answerSDP,
		"no-key-savp":        savp,
		"no-key-fingerprint": savp + fingerprint + "a=setup:active\r\n",
		"key-avp":            strings.Replace(keyed, "RTP/SAVP", "RTP/AVP", 1),
		"key-two-sections":   keyed + "m=audio 50002 RTP/AVP 0\r\n",
	} {
		if raw, m := k.inviteSDP(id, "callee@"+newUA(t, "callee", answer).addr, sdes); m.Status >= 200 {
			t.Errorf("the caller got a final response to a 2xx without a key over RTP/SAVP:\n%s", raw)
		}
		if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-answer-keys tt=callee ci="+id+"\n", 10*time.Second); err != nil {
			t.Error(err)
		}
		wantDelete(t, k.deletes(), id, 1)
	}
	for len(b.got) > 0 {
		if r := <-b.got; ngField(r, "command") == "answer" {
			t.Errorf("a 2xx without a key over RTP/SAVP got an answer:\n%s", r)
		}
	}
}

// A 2xx over another transport than its offer's gets no answer, and the
// call's delete is recorded. A re-INVITE's gets 500 and ends the call.
func TestG2AnswerTransport(t *testing.T) {
	t.Parallel()
	savp := strings.Replace(answerSDP, "RTP/AVP", "RTP/SAVP", 1)
	keyed := strings.Replace(savp, "a=sendrecv", key+"a=sendrecv", 1)
	for _, tc := range []struct {
		id      string
		cfg     []byte
		answers map[string]string
	}{
		{"plain", kamailio.G2, map[string]string{"savp": savp, "avpf": strings.Replace(answerSDP, "RTP/AVP", "RTP/AVPF", 1)}},
		{"srtp", srtpCfg, map[string]string{"savp": savp, "savp-key": keyed}},
		{"dtls", dtlsCfg, map[string]string{"savp": savp, "savp-key": keyed}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startCfg(t, tc.cfg, uaList, b.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			u := newUA(t, "callee", answerSDP)
			c := k.dial(tc.id, offer, u)
			recv(t, b.got, "offer")
			recv(t, b.got, "answer")
			u.re.Store(200)
			u.reSDP.Store(new(tc.answers["savp"]))
			if raw, m := c.send("INVITE", offer); m.Status != 500 {
				t.Errorf("re-INVITE answered over RTP/SAVP: got\n%s\nwant 500", raw)
			}
			u.next(t, "BYE")
			k.untilEarly = true
			for name, answer := range tc.answers {
				id := tc.id + "-" + name
				if raw, m := k.inviteSDP(id, "callee@"+newUA(t, "callee", answer).addr, offer); m.Status >= 200 {
					t.Errorf("%s: the caller got a final response:\n%s", id, raw)
				}
				if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-answer-keys tt=callee ci="+id+"\n", 10*time.Second); err != nil {
					t.Error(err)
				}
				wantDelete(t, k.deletes(), id, 1)
			}
			for len(b.got) > 0 {
				if r := <-b.got; ngField(r, "command") == "answer" {
					t.Errorf("a 2xx over another transport got an answer:\n%s", r)
				}
			}
		})
	}
}

// A re-INVITE from either side keeps the call's transport, also with
// WITH_CODEC_CHANGE: another gets 488 and the relay no offer. One that keeps
// it may change the codec.
func TestG2ReinviteKeepsTransport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		id         string
		cfg        []byte
		sdp, other string
	}{
		{"keeps-savp", srtpCfg, sdes, offer},
		{"keeps-avp", srtpCfg, offer, sdes},
		{"keeps-dtls", dtlsCfg, dtls, offer},
	} {
		t.Run(tc.id, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startCfg(t, append([]byte("#!define WITH_CODEC_CHANGE\n"), tc.cfg...), uaList, b.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			answer := strings.NewReplacer("o=- 1 1", "o=- 2 1", "m=audio 40000", "m=audio 50000", "actpass", "active")
			pcma := strings.NewReplacer("AVP 0", "AVP 8", "rtpmap:0 PCMU", "rtpmap:8 PCMA")
			u := newUA(t, "callee", answer.Replace(tc.sdp))
			c := k.dial(tc.id, tc.sdp, u)
			recv(t, b.got, "offer")
			recv(t, b.got, "answer")
			const want = "SIP/2.0 488 Media Transport Change\r\n"
			if raw, _ := c.send("INVITE", tc.other); !bytes.HasPrefix(raw, []byte(want)) {
				t.Errorf("caller's re-INVITE: got\n%s\nwant %q", raw, want)
			}
			u.send(k, c.fromCallee(answer.Replace(tc.other)))
			if raw := u.next(t, "SIP/2.0"); !bytes.HasPrefix(raw, []byte(want)) {
				t.Errorf("callee's re-INVITE: got\n%s\nwant %q", raw, want)
			}
			if len(b.got) != 0 {
				t.Errorf("the relay got\n%s", <-b.got)
			}
			u.re.Store(200)
			u.reSDP.Store(new(pcma.Replace(u.sdp)))
			if raw, m := c.send("INVITE", pcma.Replace(tc.sdp)); m.Status != 200 {
				t.Errorf("re-INVITE with PCMA: got\n%s\nwant 200", raw)
			}
			c.ack()
			recv(t, b.got, "offer with PCMA")
			recv(t, b.got, "answer with PCMA")
		})
	}
}

// A call is over RTP/SAVP when its recorded offer or its recorded answer
// is. A re-INVITE over RTP/AVP then gets 488 from both sides, and the
// caller's over RTP/SAVP goes on. The first Kamailio does not check the
// answer, so the record can hold one of each.
func TestG2ReinviteRecordedTransport(t *testing.T) {
	b := newNGBackend(t, false)
	unchecked := bytes.Replace(srtpCfg, []byte("if ($var(keys) != 1) {"), []byte("if ($var(keys) == 0) {"), 1)
	k := startCfg(t, unchecked, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	savpAnswer := strings.NewReplacer("RTP/AVP", "RTP/SAVP", "a=sendrecv", key+"a=sendrecv").Replace(answerSDP)
	type mixed struct {
		c *call
		u *ua
	}
	var calls []mixed
	for _, tc := range []struct{ id, offer, answer string }{
		{"savp-offer", sdes, strings.Replace(savpAnswer, "RTP/SAVP", "RTP/AVP", 1)},
		{"savp-answer", offer, savpAnswer},
	} {
		u := newUA(t, "callee", tc.answer)
		calls = append(calls, mixed{k.dial(tc.id, tc.offer, u), u})
		recv(t, b.got, "offer")
		recv(t, b.got, "answer")
	}
	k.restartWith(srtpCfg)
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	const want = "SIP/2.0 488 Media Transport Change\r\n"
	for _, m := range calls {
		if raw, _ := m.c.send("INVITE", offer); !bytes.HasPrefix(raw, []byte(want)) {
			t.Errorf("%s: caller's re-INVITE: got\n%s\nwant %q", m.c.id, raw, want)
		}
		m.u.send(k, m.c.fromCallee(answerSDP))
		if raw := m.u.next(t, "SIP/2.0"); !bytes.HasPrefix(raw, []byte(want)) {
			t.Errorf("%s: callee's re-INVITE: got\n%s\nwant %q", m.c.id, raw, want)
		}
		if len(b.got) != 0 {
			t.Errorf("%s: the relay got\n%s", m.c.id, <-b.got)
		}
	}
	c, u := calls[0].c, calls[0].u
	u.re.Store(200)
	u.reSDP.Store(new(savpAnswer))
	if raw, m := c.send("INVITE", sdes); m.Status != 200 {
		t.Errorf("caller's re-INVITE over RTP/SAVP: got\n%s\nwant 200", raw)
	}
	c.ack()
}

// dtlsCfg is g2.cfg with WITH_DTLS defined.
var dtlsCfg = append([]byte("#!define WITH_DTLS\n"), kamailio.G2...)

// dtls is offer with DTLS-SRTP, as RFC 5763 has it.
var dtls = strings.NewReplacer("RTP/AVP", "UDP/TLS/RTP/SAVP", "a=sendrecv", fingerprint+"a=setup:actpass\r\na=sendrecv").Replace(offer)

// fingerprint is the line of a SHA-256 fingerprint.
var fingerprint = "a=fingerprint:sha-256 " + strings.Repeat("4A:", 31) + "AD\r\n"

// With WITH_DTLS, an offer of UDP/TLS/RTP/SAVP with one SHA-256
// fingerprint goes to the relay, and its answer once the 2xx has one too.
// Another DTLS offer gets 488 before any NG request.
func TestG2DTLS(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, dtlsCfg, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	answer := strings.NewReplacer("o=- 1 1", "o=- 2 1", "actpass", "active").Replace(dtls)
	u := newUA(t, "callee", answer)
	c := k.dial("dtls", dtls, u)
	u.re.Store(200)
	held := strings.Replace(answer, "a=sendrecv", "a=recvonly", 1)
	u.reSDP.Store(&held)
	if _, m := c.send("INVITE", strings.Replace(dtls, "a=sendrecv", "a=sendonly", 1)); m.Status != 200 {
		t.Errorf("DTLS-SRTP re-INVITE: final response %d, want 200", m.Status)
	}
	for _, cmd := range []string{"offer", "answer", "offer", "answer"} {
		if r := recv(t, b.got, cmd); ngField(r, "command") != cmd || !bytes.Contains(r, []byte("a=fingerprint:sha-256 4A:")) ||
			!bytes.Contains(r, []byte("4:SDESl3:offe")) {
			t.Errorf("NG request %s, want an %s with the fingerprint and SDES off", r, cmd)
		}
	}
	k.dial("dtls-off", offer, newUA(t, "callee", answerSDP)) // RTP/AVP goes on as without the define
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	callee, _ := newCallee(t, "", 486)
	for name, sdp := range map[string]string{
		"savpf":     strings.Replace(dtls, "RTP/SAVP", "RTP/SAVPF", 1),
		"no print":  strings.Replace(dtls, fingerprint, "", 1),
		"two":       strings.Replace(dtls, fingerprint, fingerprint+fingerprint, 1),
		"sha-1":     strings.Replace(dtls, "sha-256", "sha-1", 1),
		"short":     strings.Replace(dtls, "4A:", "", 1),
		"no setup":  strings.Replace(dtls, "a=setup:actpass\r\n", "", 1),
		"holdconn":  strings.Replace(dtls, "actpass", "holdconn", 1),
		"setups":    strings.Replace(dtls, "a=sendrecv", "a=setup:holdconn\r\na=sendrecv", 1),
		"with SDES": strings.Replace(dtls, "a=sendrecv", key+"a=sendrecv", 1),
		"SDES":      sdes,
		"blank":     strings.Replace(dtls, fingerprint, "\r\n"+fingerprint, 1),
		"return":    strings.Replace(dtls, fingerprint, "\r"+fingerprint, 1),
		"space":     strings.Replace(dtls, "m=audio", " m=audio", 1),
		"M":         strings.Replace(dtls, "m=audio", "M=audio", 1),
		"Print":     strings.Replace(dtls, "a=fingerprint", "a=Fingerprint", 1),
		"Setup":     strings.Replace(dtls, "a=setup", "a=Setup", 1),
		"ACTPASS":   strings.Replace(dtls, "actpass", "ACTPASS", 1),
	} {
		if _, m := k.inviteSDP("dtls-"+strings.ReplaceAll(name, " ", "-"), "callee@"+callee, sdp); m.Status != 488 {
			t.Errorf("%s: final response %d, want 488", name, m.Status)
		}
	}
	if len(b.got) != 0 {
		t.Errorf("an offer outside the profile reached the relay:\n%s", <-b.got)
	}

	k.untilEarly = true
	for name, c := range map[string]struct{ offer, answer string }{
		"avp":          {dtls, strings.Replace(answer, "UDP/TLS/RTP/SAVP", "RTP/AVP", 1)},
		"to-avp":       {offer, answer},
		"savpf-to-avp": {offer, strings.Replace(answer, "RTP/SAVP", "RTP/SAVPF", 1)},
		"no-print":     {dtls, strings.Replace(answer, fingerprint, "", 1)},
		"two-prints":   {dtls, strings.Replace(answer, fingerprint, fingerprint+fingerprint, 1)},
		"no-setup":     {dtls, strings.Replace(answer, "a=setup:active\r\n", "", 1)},
		"nul":          {dtls, strings.Replace(answer, "a=sendrecv", "a=x\x00\r\na=sendrecv", 1)},
		"blank":        {dtls, strings.Replace(answer, fingerprint, "\r\n"+fingerprint, 1)},
		"return":       {dtls, strings.Replace(answer, fingerprint, "\r"+fingerprint, 1)},
		"space":        {dtls, strings.Replace(answer, "m=audio", " m=audio", 1)},
		"M":            {dtls, strings.Replace(answer, "m=audio", "M=audio", 1)},
		"Print":        {dtls, strings.Replace(answer, "a=fingerprint", "a=Fingerprint", 1)},
		"Setup":        {dtls, strings.Replace(answer, "a=setup", "a=Setup", 1)},
		"ACTIVE":       {dtls, strings.Replace(answer, "active", "ACTIVE", 1)},
		"two-sections": {dtls, strings.Replace(answer, fingerprint, "", 1) + "m=audio 9 UDP/TLS/RTP/SAVP 0\r\n" + fingerprint},
		"session-too":  {dtls, strings.Replace(strings.Replace(answer, "sha-256", "sha-1", 1), "t=0 0\r\n", "t=0 0\r\n"+fingerprint, 1)},
		"actpass":      {dtls, strings.Replace(answer, "a=setup:active", "a=setup:actpass", 1)},
		"with-sdes":    {dtls, strings.Replace(answer, "a=sendrecv", key+"a=sendrecv", 1)},
	} {
		id := "dtls-answer-" + name
		if raw, m := k.inviteSDP(id, "callee@"+newUA(t, "callee", c.answer).addr, c.offer); m.Status >= 200 {
			t.Errorf("the caller got a final response to a 2xx outside the profile:\n%s", raw)
		}
		if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-answer-keys tt=callee ci="+id, 10*time.Second); err != nil {
			t.Error(err)
		}
		wantDelete(t, k.deletes(), id, 1)
	}
}

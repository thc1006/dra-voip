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
	"crypto/md5"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// A 2xx has one m= line, for one port, and a CR only before an LF, as its
// offer has. For any other the caller gets 500, the relay no answer, and the
// call's delete is recorded. A re-INVITE's ends the call.
func TestG2AnswerOneMedia(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	second := "m=audio 50002 RTP/AVP 0\r\n"
	answers := map[string]string{
		"two-audio": answerSDP + second,
		"two-upper": answerSDP + strings.ToUpper(second),
		"video":     answerSDP + "m=video 0 RTP/AVP 31\r\n",
		"upper-m":   strings.Replace(answerSDP, "m=audio", "M=audio", 1),
		"after-nul": answerSDP + "a=x\x00\r\n" + second,
		"cr-inside": answerSDP + "a=x\ry\r\n",
		"two-crs":   answerSDP + "a=x\r\r\n",
		"cr-at-end": answerSDP + "a=x\r",
		"two-ports": strings.Replace(answerSDP, "m=audio 50000", "m=audio 50000/2", 1),
	}
	u := newUA(t, "callee", answerSDP)
	c := k.dial("one-media", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	u.re.Store(200)
	u.reSDP.Store(new(answers["two-audio"]))
	if raw, m := c.send("INVITE", offer); m.Status != 500 {
		t.Errorf("re-INVITE answered with two m= lines: got\n%s\nwant 500", raw)
	}
	u.next(t, "BYE")
	recv(t, b.got, "offer of the re-INVITE")
	u = newUA(t, "callee", answerSDP)
	c = k.dial("line-ends", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	u.re.Store(200)
	u.reSDP.Store(new(answers["cr-inside"]))
	if raw, m := c.send("INVITE", offer); m.Status != 500 {
		t.Errorf("re-INVITE answered with a CR in a line: got\n%s\nwant 500", raw)
	}
	u.next(t, "BYE")
	for id, answer := range answers {
		if raw, m := k.inviteSDP(id, "callee@"+newUA(t, "callee", answer).addr, offer); m.Status != 500 {
			t.Errorf("%s: got\n%s\nwant 500", id, raw)
		}
		if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-answer-keys tt=callee ci="+id+"\n", 10*time.Second); err != nil {
			t.Error(err)
		}
		wantDelete(t, k.deletes(), id, 1)
	}
	for len(b.got) > 0 {
		if r := <-b.got; ngField(r, "command") == "answer" {
			t.Errorf("the relay got an answer:\n%s", r)
		}
	}
}

// A 2xx whose SDP RTPengine refuses gets the other side 500, and the call's
// delete is recorded. A re-INVITE's ends the call.
func TestG2AnswerRefusedByRelay(t *testing.T) {
	r := startRTPengine(t, g0a.RTPengineImage)
	k := startG2(t, fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s:%d');\n", r.IP, r.NGPort))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	for id, lines := range map[string]string{
		"space": " m=audio 50002 RTP/AVP 0\r\n",
		"tab":   "\tm=audio 50002 RTP/AVP 0\r\n",
		"two-c": "c=IN IP4 127.0.0.1\r\nc=IN IP4 127.0.0.1\r\n",
	} {
		u, caller := newUA(t, "callee", answerSDP), newUA(t, "", offer)
		c := k.dialFrom(caller, id, u)
		c.ack()
		u.next(t, "ACK")
		u.re.Store(200)
		u.reSDP.Store(new(answerSDP + lines))
		c.cseq++
		caller.send(k, c.in("INVITE", caller.addr, offer))
		caller.next(t, "SIP/2.0 500")
		u.next(t, "BYE")
		caller.next(t, "BYE")
		if err := g0a.WaitLog(t.Context(), k.rt, k.name, fmt.Sprintf("G2-DROP reinvite-2xx-answer-failed rid=%x-%d-callee-a", md5.Sum([]byte(id)), c.cseq), 10*time.Second); err != nil {
			t.Error(err)
		}
		wantDelete(t, k.deletes(), id, 1)

		first := id + "-first"
		if raw, m := k.inviteSDP(first, "callee@"+newUA(t, "callee", answerSDP+lines).addr, offer); m.Status != 500 {
			t.Errorf("%s: got\n%s\nwant 500", first, raw)
		}
		wantDelete(t, k.deletes(), first, 1)
	}
}

// The 2xx to a re-INVITE of either side keeps the media address and port of
// its side's last SDP, also after an answer from 0.0.0.0: another address or
// port gets 500, ends the call, and the relay gets no answer.
func TestG2ReinviteAnswerKeepsMedia(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	port := strings.NewReplacer("m=audio 40000", "m=audio 40002", "m=audio 50000", "m=audio 50002")
	addr := strings.NewReplacer("c=IN IP4 127.0.0.1", "c=IN IP4 127.0.0.3")
	hold0 := strings.NewReplacer("c=IN IP4 127.0.0.1", "c=IN IP4 0.0.0.0")
	for _, tc := range []struct {
		name string
		last *strings.Replacer
		kept []*strings.Replacer
	}{
		{name: "port", last: port},
		{name: "address", last: addr},
		{name: "port-at-0", last: strings.NewReplacer("c=IN IP4 127.0.0.1", "c=IN IP4 0.0.0.0", " 40000 ", " 40002 ", " 50000 ", " 50002 ")},
		{name: "after-0", last: addr, kept: []*strings.Replacer{hold0, hold0, strings.NewReplacer(), hold0}},
	} {
		for _, side := range []string{"caller", "callee"} {
			id := side + "-" + tc.name
			u, caller := newUA(t, "callee", answerSDP), newUA(t, "f-"+id, offer)
			u.re.Store(200)
			caller.re.Store(200)
			c := k.dialFrom(caller, id, u)
			c.ack()
			recv(t, b.got, "offer")
			recv(t, b.got, "answer")
			// again sends a re-INVITE of side, whose answer is changed by
			// answer, and waits for its reply want.
			n := 1
			again := func(answer *strings.Replacer, want string) {
				t.Helper()
				n++
				from := caller
				if side == "caller" {
					u.reSDP.Store(new(answer.Replace(answerSDP)))
					c.cseq = n
					caller.send(k, c.in("INVITE", caller.addr, offer))
				} else {
					from = u
					caller.reSDP.Store(new(answer.Replace(offer)))
					u.send(k, c.fromCalleeAt(caller, n, answerSDP))
				}
				from.next(t, "SIP/2.0 "+want)
				recv(t, b.got, "offer of "+id)
			}
			for _, r := range tc.kept {
				again(r, "200")
				recv(t, b.got, "answer of "+id)
			}
			again(tc.last, "500")
			u.next(t, "BYE")
			caller.next(t, "BYE")
			if len(b.got) != 0 {
				t.Errorf("%s: the relay got\n%s", id, <-b.got)
			}
		}
	}

	// With both sides at 0.0.0.0, each side's own address counts after it.
	far := strings.Replace(answerSDP, "c=IN IP4 127.0.0.1", "c=IN IP4 127.0.0.4", 1)
	u := newUA(t, "callee", far)
	u.re.Store(200)
	c := k.dial("both-at-0", offer, u)
	for _, sdp := range [][2]string{{hold0.Replace(offer), strings.Replace(far, "127.0.0.4", "0.0.0.0", 1)}, {offer, far}} {
		u.reSDP.Store(&sdp[1])
		if raw, m := c.send("INVITE", sdp[0]); m.Status != 200 {
			t.Errorf("re-INVITE with both sides at 0.0.0.0: got\n%s\nwant 200", raw)
		}
		c.ack()
	}
}

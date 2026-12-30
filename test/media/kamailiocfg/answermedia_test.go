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
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// A 2xx has one m= line, for one port, as its offer has: any other gets no
// answer, and the call's delete is recorded. A re-INVITE's gets 500 and ends
// the call.
func TestG2AnswerOneMedia(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	second := "m=audio 50002 RTP/AVP 0\r\n"
	answers := map[string]string{
		"two-audio": answerSDP + second,
		"two-upper": answerSDP + strings.ToUpper(second),
		"video":     answerSDP + "m=video 0 RTP/AVP 31\r\n",
		"after-nul": answerSDP + "a=x\x00\r\n" + second,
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
	k.untilEarly = true
	for id, answer := range answers {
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
			t.Errorf("the relay got an answer:\n%s", r)
		}
	}
}

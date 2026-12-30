//go:build g0a && rtpengine263 && linux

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
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// The callee of an SRTP call through the relay's gate and RTPengine answers
// a re-INVITE with RTP/AVP and no key: the caller gets 500, the callee a
// BYE, and none of the caller's audio reaches the callee in clear.
func TestG2SRTPReinviteWithoutKey(t *testing.T) {
	r := startRTPengine(t, g0a.RTPengineImage)
	gate := startGate(t, r, "claim-1")
	k := startCfg(t, srtpCfg, uaList, fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s');\n", gate.LocalAddr()))
	k.open(map[int]string{1: "1:1:claim-1:" + gateEpoch})
	a, b := loopbackUDP(t), loopbackUDP(t)
	port := func(c *net.UDPConn) string { return strconv.Itoa(c.LocalAddr().(*net.UDPAddr).Port) }
	caller := strings.Replace(sdes, "m=audio 40000", "m=audio "+port(a), 1)
	callee := strings.NewReplacer("o=- 1 1", "o=- 2 1", "m=audio 40000", "m=audio "+port(b), "inline:WVNf", "inline:Q2Fs").Replace(sdes)
	u := newUA(t, "callee", callee)
	u.re.Store(200)
	u.reSDP.Store(new(strings.NewReplacer("o=- 2 1", "o=- 2 2", "RTP/SAVP", "RTP/AVP", strings.Replace(key, "inline:WVNf", "inline:Q2Fs", 1), "").Replace(callee)))
	c := k.dial("srtp-reinvite-no-key", caller, u)
	at, seal := relayAt(t, c.answer), sdesContext(t, caller)
	var seq uint16
	if !srtpFlow(a, b, at, seal, sdesContext(t, string(u.next(t, "INVITE"))), &seq, 1) {
		t.Fatal("no SRTP from the caller to the callee after the call's setup")
	}
	if raw, m := c.send("INVITE", strings.Replace(caller, "o=- 1 1", "o=- 1 2", 1)); m.Status != 500 {
		t.Errorf("re-INVITE: got\n%s\nwant 500", raw)
	}
	audio, buf := bytes.Repeat([]byte{2}, 160), make([]byte, 2048)
	for range 50 {
		seq++
		pkt, err := seal.Protect(append([]byte{0x80, 0, byte(seq >> 8), byte(seq), 0, 0, 0, 160, 0, 0, 0, 7}, audio...), 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.WriteToUDPAddrPort(pkt, at); err != nil {
			t.Fatal(err)
		}
		_ = b.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		if n, err := b.Read(buf); err == nil && bytes.Contains(buf[:n], audio) {
			t.Fatalf("the callee got the caller's audio in clear: % x", buf[:n])
		}
	}
	u.next(t, "BYE")
}

// RTPengine takes the SDES keys whose parameters g2.cfg takes, and ignores
// the others.
func TestSDESKeyParams(t *testing.T) {
	for _, image := range []string{g0a.RTPengineImage, g0a.RTPengine263Image} {
		r := startRTPengine(t, image)
		n, ignored := 0, 0
		for p, ok := range keyParams {
			n++
			r.ng(t, "offer", fmt.Sprintf("key-%d", n), strings.Replace(sdes, keyChars, p, 1), "recrypt")
			r.commands(t, "offer") // the log has the offer's lines then
			c := strings.Count(r.log(t), "Failed to parse a=crypto attribute, ignoring")
			if took := c == ignored; took != ok {
				t.Errorf("%s: %q taken %v, want %v", image, p, took, ok)
			}
			ignored = c
		}
	}
}

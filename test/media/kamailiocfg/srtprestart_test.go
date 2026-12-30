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
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// Kamailio restarts without WITH_SRTP and then with it, in a call whose
// SRTP flows both ways through the relay's gate and RTPengine: no packet is
// lost, duplicated or changed. A re-INVITE gets 488 without WITH_SRTP, and
// the relay no offer; with it again, the re-INVITE gets 200 with the SDP of
// the call's first answer.
func TestG2SRTPRestart(t *testing.T) {
	r := startRTPengine(t, g0a.RTPengineImage)
	gate := startGate(t, r, "claim-1")
	k := startCfg(t, srtpCfg, uaList, fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s');\n", gate.LocalAddr()))
	open := func() { k.open(map[int]string{1: "1:1:claim-1:" + gateEpoch}) }
	open()
	a, b := loopbackUDP(t), loopbackUDP(t)
	port := func(c *net.UDPConn) string { return strconv.Itoa(c.LocalAddr().(*net.UDPAddr).Port) }
	caller := strings.Replace(sdes, "m=audio 40000", "m=audio "+port(a), 1)
	callee := strings.NewReplacer("o=- 1 1", "o=- 2 1", "m=audio 40000", "m=audio "+port(b),
		"inline:WVNf", "inline:Q2Fs").Replace(sdes)
	u := newUA(t, "callee", callee)
	u.re.Store(200)
	u.reSDP.Store(&callee)
	c := k.dial("srtp-restart", caller, u)
	toCallee := string(u.next(t, "INVITE"))
	fromA, fromB := relayAt(t, c.answer), relayAt(t, toCallee)
	ab := &rtpLeg{name: "caller to callee", seal: sdesContext(t, caller), open: sdesContext(t, toCallee)}
	ba := &rtpLeg{name: "callee to caller", seal: sdesContext(t, callee), open: sdesContext(t, c.answer)}
	var seqA, seqB uint16
	if !srtpFlow(a, b, fromA, ab.seal, ab.open, &seqA, 1) || !srtpFlow(b, a, fromB, ba.seal, ba.open, &seqB, 2) {
		t.Fatal("no SRTP both ways through the relay after the call's setup")
	}

	ctx, stop := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { ab.run(ctx, a, b, fromA, 1) })
	wg.Go(func() { ba.run(ctx, b, a, fromB, 2) })
	offers := r.commands(t, "offer")
	for _, step := range []struct {
		name           string
		cfg            []byte
		status, offers int
	}{
		{"without WITH_SRTP", kamailio.G2, 488, offers},
		{"with WITH_SRTP again", srtpCfg, 200, offers + 1},
	} {
		k.restartWith(step.cfg)
		open()
		if raw, m := c.send("INVITE", caller); m.Status != step.status {
			t.Errorf("re-INVITE %s: got\n%s\nwant %d", step.name, raw, step.status)
		} else if m.Status == 200 {
			if string(m.Body) != c.answer {
				t.Errorf("re-INVITE %s: answer\n%q\nwant the first one, %q", step.name, m.Body, c.answer)
			}
			c.ack()
		}
		if n := r.commands(t, "offer"); n != step.offers {
			t.Errorf("%d offers at the relay after the re-INVITE %s, want %d", n, step.name, step.offers)
		}
		if !flowing(ab, ba) {
			t.Errorf("media stopped after Kamailio restarted %s", step.name)
		}
	}
	stop()
	wg.Wait()
	ab.wantAll(t)
	ba.wantAll(t)
}

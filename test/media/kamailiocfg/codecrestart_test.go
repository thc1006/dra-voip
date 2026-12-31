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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// A call changes PCMU to PCMA, then Kamailio restarts without
// WITH_CODEC_CHANGE. PCMA flows both ways through RTPengine all the while,
// also over a re-INVITE that offers it again, and no packet is lost or
// changed. The caller's BYE then ends the call, and the relay closes its
// sockets after its delete delay of 30 s.
func TestG2CodecChangeRestartOffMedia(t *testing.T) {
	r := startRTPengine(t, g0a.RTPengineImage)
	k := startCfg(t, append([]byte("#!define WITH_CODEC_CHANGE\n"), kamailio.G2...), uaList,
		fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s:%d');\n", r.IP, r.NGPort))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	idle := r.sockets(t)
	a, b := loopbackUDP(t), loopbackUDP(t)
	u := newUA(t, "callee", mediaSDP(b))
	u.re.Store(200)
	u.reSDP.Store(new(toPCMA.Replace(mediaSDP(b))))
	c := k.dial("codec-off-media", mediaSDP(a), u)
	fromA, fromB := audioAt(t, []byte(c.answer)), mediaAt(t, u.next(t, "INVITE"))
	reinvite := func(when string) {
		t.Helper()
		raw, m := c.send("INVITE", toPCMA.Replace(mediaSDP(a)))
		if m.Status != 200 {
			t.Errorf("re-INVITE in PCMA %s: got\n%s\nwant 200", when, raw)
			return
		}
		c.ack()
		inv := u.next(t, "INVITE")
		if at, bt := mediaAt(t, raw), mediaAt(t, inv); at != fromA || bt != fromB {
			t.Errorf("%s the relay is at %v and %v, want %v and %v", when, at, bt, fromA, fromB)
		}
		for _, msg := range [][]byte{raw, inv} {
			if !strings.Contains(string(msg), " RTP/AVP 8\r\n") {
				t.Errorf("%s the relay's SDP is not PCMA alone:\n%s", when, msg)
			}
		}
	}
	reinvite("before the restart")

	ctx, stop := context.WithCancel(t.Context())
	ab, ba := &rtpLeg{name: "caller to callee", pt: 8}, &rtpLeg{name: "callee to caller", pt: 8}
	var wg sync.WaitGroup
	wg.Go(func() { ab.run(ctx, a, b, fromA, 1) })
	wg.Go(func() { ba.run(ctx, b, a, fromB, 2) })
	if !flowing(ab, ba) {
		t.Error("no PCMA both ways before the restart")
	}
	k.restartWithout("WITH_CODEC_CHANGE")
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	if !flowing(ab, ba) {
		t.Error("PCMA stopped after the restart")
	}
	reinvite("after the restart")
	if !flowing(ab, ba) {
		t.Error("PCMA stopped after the re-INVITE")
	}
	stop()
	wg.Wait()
	ab.wantAll(t)
	ba.wantAll(t)

	if raw, m := c.send("BYE", ""); m.Status != 200 {
		t.Errorf("BYE: got\n%s\nwant 200", raw)
	}
	if !eventuallyWithin(45*time.Second, func() bool { return r.sockets(t) == idle }) {
		t.Errorf("%d media sockets 45 s after the BYE, want the %d before the call", r.sockets(t), idle)
	}
}

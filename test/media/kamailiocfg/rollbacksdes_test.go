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
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/srtp"
)

var sdesKey = regexp.MustCompile(`a=crypto:[0-9]+ AES_CM_128_HMAC_SHA1_80 inline:([A-Za-z0-9+/]{40})`)

// sdesContext returns the SRTP context of the first key of sdp.
func sdesContext(t *testing.T, sdp string) *srtp.Context {
	t.Helper()
	m := sdesKey.FindStringSubmatch(sdp)
	if m == nil {
		t.Fatalf("no AES_CM_128_HMAC_SHA1_80 key in\n%s", sdp)
	}
	master, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		t.Fatal(err)
	}
	c, err := srtp.New(master)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// srtpFlow reports whether SRTP that a sends to the relay at at under key
// from reaches b under key to within 10 s. seq is the last sequence number
// a sent, and mark the payload, which b's packets must carry.
func srtpFlow(a, b *net.UDPConn, at netip.AddrPort, from, to *srtp.Context, seq *uint16, mark byte) bool {
	buf := make([]byte, 2048)
	return eventually(func() bool {
		*seq++
		pkt := append([]byte{0x80, 0, 0, 0, 0, 0, 0, 160, 0, 0, 0, 7}, bytes.Repeat([]byte{mark}, 160)...)
		binary.BigEndian.PutUint16(pkt[2:], *seq)
		if p, err := from.Protect(pkt, 0); err == nil {
			_, _ = a.WriteToUDPAddrPort(p, at)
		}
		_ = b.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		for {
			n, err := b.Read(buf)
			if err != nil {
				return false
			}
			if p, err := to.Unprotect(buf[:n], 0); err == nil && p[len(p)-1] == mark {
				return true
			}
		}
	})
}

// With WITH_SRTP and WITH_ROLLBACK, a re-INVITE with a new SDES key that
// the callee rejects is rolled back through the gate: the relay takes the
// caller's SRTP under the old key, and gives it to the callee under the
// key it offered at the call's setup. A later re-INVITE with the new
// key that the callee takes switches the relay to it.
func TestG2RollbackSDES(t *testing.T) {
	r := startRTPengine(t, g0a.RTPengine263Image)
	gate := startGate(t, r, "claim-1")
	k := startCfg(t, append([]byte("#!define WITH_ROLLBACK\n"), srtpCfg...), uaList,
		fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s');\n", gate.LocalAddr()))
	k.open(map[int]string{1: "1:1:claim-1:" + gateEpoch})
	a, b := loopbackUDP(t), loopbackUDP(t)
	port := func(c *net.UDPConn) string { return strconv.Itoa(c.LocalAddr().(*net.UDPAddr).Port) }
	caller := strings.Replace(sdes, "m=audio 40000", "m=audio "+port(a), 1)
	callee := strings.NewReplacer("o=- 1 1", "o=- 2 1", "m=audio 40000", "m=audio "+port(b),
		"inline:WVNf", "inline:Q2Fs").Replace(sdes)
	u := newUA(t, "callee", callee)
	u.reSDP.Store(new(strings.Replace(callee, "o=- 2 1", "o=- 2 2", 1)))
	c := k.dial("rollback-sdes", caller, u)
	at, out := relayAt(t, c.answer), sdesContext(t, string(u.next(t, "INVITE")))
	var seq uint16
	if !srtpFlow(a, b, at, sdesContext(t, caller), out, &seq, 1) {
		t.Fatal("no SRTP from the caller to the callee after the call's setup")
	}
	rekeyed := strings.NewReplacer("o=- 1 1", "o=- 1 2", "inline:WVNf", "inline:TmV3").Replace(caller)
	u.re.Store(488)
	if _, m := c.send("INVITE", rekeyed); m.Status != 488 {
		t.Fatalf("re-INVITE with a new key: final response %d, want the callee's 488", m.Status)
	}
	if n := k.value("rbk1", 1); n != "1" {
		t.Errorf("rollbacks of set 1: %s, want 1", n)
	}
	if !srtpFlow(a, b, at, sdesContext(t, caller), out, &seq, 2) {
		t.Error("no SRTP from the caller under the old key after the rollback")
	}
	u.next(t, "INVITE")
	u.re.Store(200)
	resp, m := c.send("INVITE", strings.Replace(rekeyed, "o=- 1 2", "o=- 1 3", 1))
	if m.Status != 200 {
		t.Fatalf("second re-INVITE with the new key: final response %d, want 200", m.Status)
	}
	c.ack()
	at, out = relayAt(t, string(m.Body)), sdesContext(t, string(u.next(t, "INVITE")))
	if !srtpFlow(a, b, at, sdesContext(t, rekeyed), out, &seq, 3) {
		t.Errorf("no SRTP from the caller under the new key after the 200:\n%s", resp)
	}
}

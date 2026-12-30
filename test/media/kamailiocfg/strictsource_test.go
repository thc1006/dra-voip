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
	"net"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// strict is cfg with WITH_STRICT_SOURCE and WITH_PORT_LATCHING defined.
func strict(cfg []byte) []byte {
	return append([]byte("#!define WITH_STRICT_SOURCE\n#!define WITH_PORT_LATCHING\n"), cfg...)
}

// With WITH_STRICT_SOURCE and WITH_PORT_LATCHING, every offer and answer of
// a call sets strict-source and port-latching, a re-INVITE's and a restore's
// too, beside WITH_SRTP's or WITH_DTLS's flags; without them none does.
func TestG2StrictSource(t *testing.T) {
	t.Parallel()
	for _, v := range []struct {
		name string
		cfg  []byte
		want bool
		also string
	}{
		{"off", kamailio.G2, false, ""},
		{"on", strict(kamailio.G2), true, ""},
		{"srtp", strict(srtpCfg), true, "7:recrypt"},
		{"dtls", strict(dtlsCfg), true, "4:SDESl3:offe"},
	} {
		t.Run(v.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startCfg(t, v.cfg, uaList, b.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			u := newUA(t, "callee", answerSDP)
			u.re.Store(200)
			c := k.dial("strict", offer, u)
			if _, m := c.send("INVITE", hold); m.Status != 200 {
				t.Fatalf("re-INVITE: final response %d, want 200", m.Status)
			}
			c.ack()
			u.re.Store(488)
			if _, m := c.send("INVITE", offer); m.Status != 488 {
				t.Fatalf("second re-INVITE: final response %d, want the callee's 488", m.Status)
			}
			for _, what := range []string{"offer", "answer", "re-INVITE's offer", "its answer", "rejected offer", "restore's offer", "restore's answer"} {
				if req := recv(t, b.got, what); bytes.Contains(req, []byte("13:strict-source13:port-latching")) != v.want || !bytes.Contains(req, []byte(v.also)) {
					t.Errorf("%s: want strict-source and port-latching %v and %q:\n%s", what, v.want, v.also, req)
				}
			}
		})
	}
}

// A restore sends the flags of its record: a call recorded before the
// chart turned WITH_STRICT_SOURCE on is restored without strict-source,
// while the re-INVITE's own offer has it.
func TestG2RestoreRecordedFlags(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, kamailio.G2, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("restore-flags", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	// As the chart's kamailio.strictSource does it, in a new container.
	k.spec.Args = append(k.spec.Args, "-A", "WITH_STRICT_SOURCE")
	k.restart()
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u.re.Store(488)
	if _, m := c.send("INVITE", hold); m.Status != 488 {
		t.Fatalf("re-INVITE: final response %d, want the callee's 488", m.Status)
	}
	for _, s := range []struct {
		what string
		want bool
	}{{"re-INVITE's offer", true}, {"restore's offer", false}, {"restore's answer", false}} {
		if req := recv(t, b.got, s.what); bytes.Contains(req, []byte("13:strict-source")) != s.want {
			t.Errorf("%s with strict-source %v, want %v:\n%s", s.what, !s.want, s.want, req)
		}
	}
}

// ng sends r an offer, a re-offer within the dialog or an answer of call with
// sdp and flags, and returns where the SDP of its reply sends audio.
func (r *rtpengine) ng(t *testing.T, command, call, sdp string, flags ...string) *net.UDPAddr {
	t.Helper()
	b := func(s string) string { return strconv.Itoa(len(s)) + ":" + s }
	req := b("command") + b(strings.TrimPrefix(command, "re-")) + b("call-id") + b(call) + b("from-tag") + b("caller") + b("sdp") + b(sdp) + b("flags") + "l"
	for _, f := range flags {
		req += b(f)
	}
	req += "e"
	if command != "offer" {
		req += b("to-tag") + b("callee")
	}
	c, err := net.Dial("udp4", netip.AddrPortFrom(r.IP, r.NGPort).String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	// RTPengine answers a cookie it has seen from its cache.
	if _, err := fmt.Fprintf(c, "%d d%se", time.Now().UnixNano(), req); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4096)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := c.Read(buf)
	reply := buf[:n]
	a, p := sdpAddr.FindSubmatch(reply), sdpPort.FindSubmatch(reply)
	if err != nil || !bytes.Contains(reply, []byte("6:result2:ok")) || a == nil || p == nil {
		t.Fatalf("%s: no SDP in the reply (%v):\n%s", command, err, reply)
	}
	addr, err := net.ResolveUDPAddr("udp4", string(a[1])+":"+string(p[1]))
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

// With strict-source in the answer, RTPengine passes RTP sent to the
// callee's side from any source until the callee's first packet, and then
// only the callee's. With it in the offer only, the callee's side stays open.
func TestStrictSourceMedia(t *testing.T) {
	r := startRTPengine(t, g0a.RTPengineImage)
	for _, tc := range []struct {
		name   string
		answer []string
		last   byte // the mark of the first packet after the callee's
	}{
		{"offer and answer", []string{"strict-source"}, 'b'},
		{"offer only", nil, 'r'},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conns := map[byte]*net.UDPConn{}
			for _, mark := range []byte{'a', 'b', 'r'} {
				c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = c.Close() })
				conns[mark] = c
			}
			call := "strict-" + strings.ReplaceAll(tc.name, " ", "-")
			relay := r.ng(t, "offer", call, mediaSDP(conns['a']), "strict-source")
			buf := make([]byte, 2048)
			// step sends a packet from each of marks to the callee's side
			// and checks the mark of the first one the caller gets.
			step := func(what string, want byte, marks ...byte) {
				t.Helper()
				for _, m := range marks {
					if _, err := conns[m].WriteToUDP(pcmuPacket(m), relay); err != nil {
						t.Fatal(err)
					}
				}
				_ = conns['a'].SetReadDeadline(time.Now().Add(5 * time.Second))
				n, _, err := conns['a'].ReadFromUDP(buf)
				if err != nil {
					t.Fatalf("%s: the caller got no packet: %v", what, err)
				}
				if buf[n-1] != want {
					t.Errorf("%s: the caller got a packet marked %q first, want %q", what, buf[n-1], want)
				}
			}
			step("before the answer", 'r', 'r')
			r.ng(t, "answer", call, mediaSDP(conns['b']), tc.answer...)
			// From 3 s after the answer, RTPengine confirms the best source
			// it has seen, here 'r'; these steps must come before that.
			step("after the answer", 'r', 'r')
			step("callee", 'b', 'b')
			step("after the callee", tc.last, 'r', 'b')
		})
	}
}

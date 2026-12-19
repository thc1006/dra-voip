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

package sip

import (
	"fmt"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/sipua"
)

var (
	kamSIP   = netip.MustParseAddrPort("10.77.0.10:5060")
	kamNG    = netip.MustParseAddrPort("10.77.0.10:37619")
	relayNG  = netip.MustParseAddrPort("10.77.0.11:25001")
	uaASIP   = netip.MustParseAddrPort("10.77.0.21:5060")
	uaBSIP   = netip.MustParseAddrPort("10.77.0.22:5060")
	testTime = time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
)

// ngDatagram is an NG message from src to dst at ms milliseconds, under
// cookie c<ms>, with the string keys and values kv in order.
func ngDatagram(ms int, src, dst netip.AddrPort, kv ...string) capture.UDP {
	b := fmt.Appendf(nil, "c%d d", ms)
	for _, s := range kv {
		b = fmt.Appendf(b, "%d:%s", len(s), s)
	}
	return capture.UDP{At: testTime.Add(time.Duration(ms) * time.Millisecond), Src: src, Dst: dst, Payload: append(b, 'e')}
}

// sipDatagram is a SIP message of call m13 from src to dst at ms
// milliseconds, with CSeq cseq, more headers and body.
func sipDatagram(ms int, src, dst netip.AddrPort, start, cseq, body string, hdrs ...[2]string) capture.UDP {
	m := sipua.Msg{Start: start, Body: body, Hdrs: append([][2]string{{"call-id", "m13"}, {"cseq", cseq},
		{"from", "<sip:ua-a@10.77.0.10>;tag=fa"}, {"to", "<sip:ua-b@10.77.0.10>;tag=tb"}}, hdrs...)}
	return capture.UDP{At: testTime.Add(time.Duration(ms) * time.Millisecond), Src: src, Dst: dst, Payload: m.Bytes()}
}

func TestNGRequests(t *testing.T) {
	udps := []capture.UDP{
		sipDatagram(0, uaASIP, kamSIP, "INVITE sip:ua-b@10.77.0.10 SIP/2.0", "2 INVITE", ""),
		ngDatagram(1, kamNG, relayNG, "command", "query", "call-id", "other"),
		ngDatagram(2, kamNG, relayNG, "command", "offer", "call-id", "m13", "from-tag", "fa"),
		ngDatagram(3, relayNG, kamNG, "result", "ok", "call-id", "m13"),
		sipDatagram(4, kamSIP, uaBSIP, "INVITE sip:ua-b@10.77.0.22 SIP/2.0", "2 INVITE", ""),
		ngDatagram(5, kamNG, relayNG, "command", "answer", "call-id", "m13", "from-tag", "fa", "to-tag", "tb"),
		ngDatagram(6, uaASIP, relayNG, "command", "delete", "call-id", "m13"),
		sipDatagram(7, kamSIP, uaBSIP, "INVITE sip:ua-b@10.77.0.22 SIP/2.0", "3 INVITE", ""),
	}
	// Kamailio sends the answer again under its cookie.
	again := udps[5]
	again.At = again.At.Add(500 * time.Millisecond)
	rs, err := g2.KamailioRequests(append(slices.Clone(udps), again), kamNG.Addr(), relayNG, "m13")
	if err != nil || len(rs) != 2 || ngString(rs[0], "command") != "offer" || ngString(rs[1], "to-tag") != "tb" ||
		!rs[1].At.Equal(udps[5].At) || ngString(rs[1], "from-tag") != "fa" {
		t.Errorf("KamailioRequests = %+v, %v; want the offer and the answer of m13", rs, err)
	}
	bad := capture.UDP{At: testTime, Src: kamNG, Dst: relayNG, Payload: []byte("c9 d7:command5:offer7:call-id3:m13ee")}
	if rs, err := g2.KamailioRequests(append(slices.Clone(udps), bad), kamNG.Addr(), relayNG, "m13"); err == nil {
		t.Errorf("KamailioRequests with bytes after a request = %+v, want an error", rs)
	}
	invite := func(cseq uint32) func(sipmsg.Message) bool {
		return func(m sipmsg.Message) bool { return m.IsRequest && m.Method == "INVITE" && m.CSeqNum == cseq }
	}
	if m, ok := firstSIP(udps, kamSIP, uaBSIP, "m13", invite(3)); !ok || !m.At.Equal(udps[7].At) {
		t.Errorf("firstSIP of INVITE 3 to ua-b = %+v, %v; want the one at %s", m, ok, udps[7].At)
	}
	for _, c := range []struct {
		name     string
		src, dst netip.AddrPort
		call     string
	}{{"to Kamailio", uaASIP, kamSIP, "other"}, {"from ua-b", uaBSIP, kamSIP, "m13"}} {
		if m, ok := firstSIP(udps, c.src, c.dst, c.call, invite(2)); ok {
			t.Errorf("firstSIP %s: got %+v", c.name, m)
		}
	}
}

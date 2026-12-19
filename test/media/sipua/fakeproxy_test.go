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

package sipua

import (
	"net"
	"strings"
	"testing"
	"time"
)

func TestFakeProxyRoutes(t *testing.T) {
	listen := func() *net.UDPConn {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	a, b := UA{listen(), &strings.Builder{}}, UA{listen(), &strings.Builder{}}
	p := newFakeProxy(t, map[string]*net.UDPAddr{"ua-b": b.Conn.LocalAddr().(*net.UDPAddr)}, func(m Msg) string {
		if strings.Contains(m.Get("to"), ";tag=") && strings.HasPrefix(m.Start, "INVITE ") {
			return "488 Not Acceptable Here"
		}
		return ""
	})
	send := func(u UA, s string) {
		t.Helper()
		m, err := Parse([]byte(strings.ReplaceAll(s, "PROXY", p.addr().String())))
		if err == nil {
			err = u.Send(m, p.addr())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	recv := func(u UA) Msg {
		t.Helper()
		m, _, err := u.Recv(30*time.Second, func(Msg) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	aVia := "Via: SIP/2.0/UDP " + a.Conn.LocalAddr().String() + ";branch=z9hG4bK"
	send(a, "INVITE sip:ua-b@10.77.0.22 SIP/2.0\r\n"+aVia+"i\r\nRoute: <sip:PROXY;lr>\r\nFrom: <sip:ua-a@x>;tag=1\r\nTo: <sip:ua-b@x>\r\nCall-ID: c1\r\nCSeq: 1 INVITE\r\n\r\n")
	inv := recv(b)
	self := "<sip:" + p.addr().String() + ";lr>"
	if len(inv.All("via")) != 2 || branch(inv) != "z9hG4bKfpi" || inv.Get("record-route") != self || inv.Get("route") != "" {
		t.Errorf("INVITE at ua-b: %+v; want the proxy's Via and Record-Route and no Route", inv.Hdrs)
	}
	if err := b.Send(Reply(inv, "200 OK", "2", "<sip:ua-b@x>", ""), p.addr()); err != nil {
		t.Fatal(err)
	}
	if ok := recv(a); ok.Start != "SIP/2.0 200 OK" || len(ok.All("via")) != 1 || ok.Get("record-route") != self {
		t.Errorf("200 at ua-a: %+v; want it with ua-a's Via only and the Record-Route", ok)
	}
	send(a, "INVITE sip:ua-b@10.77.0.22 SIP/2.0\r\n"+aVia+"r\r\nRoute: <sip:PROXY;lr>\r\nFrom: <sip:ua-a@x>;tag=1\r\nTo: <sip:ua-b@x>;tag=2\r\nCall-ID: c1\r\nCSeq: 2 INVITE\r\n\r\n")
	if refused := recv(a); refused.Start != "SIP/2.0 488 Not Acceptable Here" {
		t.Errorf("re-INVITE answered %q, want the proxy's 488", refused.Start)
	}
	// The 488's ACK stays at the proxy, so the BYE is the next message at ua-b.
	send(a, "ACK sip:ua-b@10.77.0.22 SIP/2.0\r\n"+aVia+"r\r\nRoute: <sip:PROXY;lr>\r\nCall-ID: c1\r\nCSeq: 2 ACK\r\n\r\n")
	send(a, "BYE sip:ua-b@10.77.0.22 SIP/2.0\r\n"+aVia+"b\r\nRoute: <sip:PROXY;lr>\r\nCall-ID: c1\r\nCSeq: 3 BYE\r\n\r\n")
	if bye := recv(b); !strings.HasPrefix(bye.Start, "BYE ") || bye.Get("route") != "" {
		t.Errorf("next message at ua-b %q with Route %q, want the BYE without its Route", bye.Start, bye.Get("route"))
	}
}

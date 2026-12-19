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

const invite = "INVITE sip:ua-b@10.77.10.22 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.10.5;branch=z9hG4bK2\r\n" +
	"v: SIP/2.0/UDP 10.77.10.21:5060;branch=z9hG4bK1\r\nRecord-Route: <sip:10.77.10.5;lr>\r\nFrom: <sip:ua-a@10.77.10.21>;tag=a\r\n" +
	"To: <sip:ua-b@10.77.10.22>\r\nCall-ID: c1\r\nCSeq: 1 INVITE\r\nContent-Length: 4\r\n\r\nv=0\n"

func TestReply(t *testing.T) {
	req, err := Parse([]byte(invite))
	if err != nil || req.Body != "v=0\n" || req.Get("call-id") != "c1" || len(req.All("via")) != 2 {
		t.Fatalf("Parse = %+v, %v", req, err)
	}
	b := string(Reply(req, "200 OK", "b", "<sip:ua-b@10.77.10.22:5060>", "v=0\r\n").Bytes())
	for _, want := range []string{"SIP/2.0 200 OK\r\nVia: SIP/2.0/UDP 10.77.10.5;branch=z9hG4bK2\r\nVia: SIP/2.0/UDP 10.77.10.21:5060;branch=z9hG4bK1\r\n",
		"Record-Route: <sip:10.77.10.5;lr>\r\n", "To: <sip:ua-b@10.77.10.22>;tag=b\r\n", "CSeq: 1 INVITE\r\n",
		"Contact: <sip:ua-b@10.77.10.22:5060>\r\nContent-Type: application/sdp\r\nContent-Length: 5\r\n\r\nv=0\r\n"} {
		if !strings.Contains(b, want) {
			t.Errorf("reply lacks %q:\n%s", want, b)
		}
	}
	if b := string(Reply(req, "486 Busy Here", "", "", "").Bytes()); strings.Contains(b, "Record-Route") {
		t.Errorf("a failure response has a Record-Route:\n%s", b)
	}
	if _, err := Parse([]byte("INVITE sip:x SIP/2.0\r\nVia x\r\n\r\n")); err == nil {
		t.Error("Parse took a header without a colon")
	}
}

func TestRecv(t *testing.T) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	var log strings.Builder
	u := UA{c, &log}
	req, _ := Parse([]byte(invite))
	for _, m := range []Msg{Reply(req, "100 Trying", "", "", ""), Reply(req, "200 OK", "b", "", "")} {
		if err := u.Send(m, c.LocalAddr().(*net.UDPAddr)); err != nil {
			t.Fatal(err)
		}
	}
	// The 100 is logged and passed over.
	m, _, err := u.Recv(30*time.Second, Is("INVITE", true))
	if err != nil || m.Start != "SIP/2.0 200 OK" || strings.Count(log.String(), " recv ") != 2 {
		t.Errorf("Recv = %+v, %v; log:\n%s", m, err, log.String())
	}
	if _, _, err := u.Recv(10*time.Millisecond, Is("BYE", false)); err == nil {
		t.Error("Recv returned without a message")
	}
}

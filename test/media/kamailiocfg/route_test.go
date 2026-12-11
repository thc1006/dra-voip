//go:build g0a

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
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// offer is an SDP offer of the v0.1 profile.
const offer = "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n" +
	"m=audio 40000 RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\na=sendrecv\r\n"

// invite sends an initial INVITE for callee with an SDP offer, from a
// socket of its own, and returns the first final response, raw and parsed.
func (k *g2) invite(callID, callee string) ([]byte, sipmsg.Message) {
	k.t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		k.t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	me := c.LocalAddr().String()
	req := fmt.Sprintf("INVITE sip:%s SIP/2.0\r\n"+
		"Via: SIP/2.0/UDP %s;branch=z9hG4bK-%s\r\n"+
		"Max-Forwards: 70\r\n"+
		"From: <sip:caller@%s>;tag=f-%s\r\n"+
		"To: <sip:%s>\r\n"+
		"Call-ID: %s\r\n"+
		"CSeq: 1 INVITE\r\n"+
		"Contact: <sip:caller@%s>\r\n"+
		"Content-Type: application/sdp\r\n"+
		"Content-Length: %d\r\n\r\n%s", callee, me, callID, me, callID, callee, callID, me, len(offer), offer)
	if _, err := c.WriteToUDP([]byte(req), net.UDPAddrFromAddrPort(k.sip)); err != nil {
		k.t.Fatal(err)
	}
	if err := c.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		k.t.Fatal(err)
	}
	buf := make([]byte, 65535)
	for {
		n, err := c.Read(buf)
		if err != nil {
			k.t.Fatalf("INVITE %s: no final response: %v", callID, err)
		}
		m, err := sipmsg.Parse(buf[:n])
		if err == nil && !m.IsRequest && m.Status >= 200 {
			return bytes.Clone(buf[:n]), m
		}
	}
}

func TestG2InviteBeforeAuthReady(t *testing.T) {
	k := startG2(t, "")
	raw, m := k.invite("not-ready", "callee@127.0.0.1:9")
	if m.Status != 503 || !bytes.Contains(raw, []byte("\r\nRetry-After: 1\r\n")) {
		t.Errorf("INVITE with auth_ready 0: got\n%s\nwant 503 with Retry-After: 1", raw)
	}
	k.kamcmd("pv.shvSet", "auth_ready", "int", "1")
	raw, m = k.invite("ready", "callee@127.0.0.1:9")
	if m.Status != 503 || bytes.Contains(raw, []byte("Retry-After")) {
		t.Errorf("INVITE with auth_ready 1: got\n%s\nwant 503 without Retry-After", raw)
	}
}

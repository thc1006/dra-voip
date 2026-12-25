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

package g0a

import (
	"bytes"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var (
	sipB  = netip.MustParseAddrPort("10.77.10.22:5060")
	sipT0 = time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
)

func sdp(ip string, port int) string {
	return fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %s\r\ns=-\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\n", ip, ip, port)
}

// sipStep is one SIP datagram on the bridge.
type sipStep struct {
	src, dst netip.AddrPort
	msg      []byte
}

// Indexes into sipSteps.
const (
	stepInvite = iota
	stepTrying
	stepInviteB
	stepOKFromB
	stepOKToA
	stepAck
	stepAckB
	stepBye
	stepByeB
	stepByeOKFromB
	stepByeOKToA
)

// sipSteps is ua-a calling ua-b through Kamailio with relay-1 in the media
// path, up to the 200 for the BYE.
func sipSteps() []sipStep {
	msg := func(start, cseq, body string) []byte { return sipMsg(start, cseq, "c1", "ua-a", body) }
	inv, bye, ack := "INVITE sip:ua-b@10.77.10.22 SIP/2.0", "BYE sip:ua-b@10.77.10.22 SIP/2.0", "ACK sip:ua-b@10.77.10.22 SIP/2.0"
	return []sipStep{
		{sipA, sipKam, msg(inv, "1 INVITE", sdp("10.77.10.21", 4000))},
		{sipKam, sipA, msg("SIP/2.0 100 Trying", "1 INVITE", "")},
		{sipKam, sipB, msg(inv, "1 INVITE", sdp("10.77.10.11", 20000))},
		{sipB, sipKam, msg("SIP/2.0 200 OK", "1 INVITE", sdp("10.77.10.22", 4000))},
		{sipKam, sipA, msg("SIP/2.0 200 OK", "1 INVITE", sdp("10.77.10.11", 20002))},
		{sipA, sipKam, msg(ack, "1 ACK", "")},
		{sipKam, sipB, msg(ack, "1 ACK", "")},
		{sipA, sipKam, msg(bye, "2 BYE", "")},
		{sipKam, sipB, msg(bye, "2 BYE", "")},
		{sipB, sipKam, msg("SIP/2.0 200 OK", "2 BYE", "")},
		{sipKam, sipA, msg("SIP/2.0 200 OK", "2 BYE", "")},
	}
}

// sipFlow turns steps into datagrams, with a keep-alive and a non-SIP
// datagram mixed in.
func sipFlow(steps []sipStep) []capture.UDP {
	out := []capture.UDP{{Src: sipA, Dst: sipKam, Payload: []byte("\r\n\r\n")}}
	for i, s := range steps {
		out = append(out, capture.UDP{At: sipT0.Add(time.Duration(i) * time.Second), Src: s.src, Dst: s.dst, Payload: s.msg,
			IfIndex: -1, CaptureInterface: -1})
	}
	return append(out, capture.UDP{Src: netip.MustParseAddrPort("10.77.10.21:4000"), Dst: netip.MustParseAddrPort("10.77.10.11:20002"), Payload: []byte{0x80}})
}

func checkSIP(t *testing.T, steps []sipStep) (Legs, map[string]error) {
	t.Helper()
	legs, checks := CheckSIP(sipFlow(steps), topology.G0a(), m01)
	if len(checks) == 0 {
		t.Fatal("no checks")
	}
	return legs, failed(checks)
}

func TestCheckSIPGood(t *testing.T) {
	legs, f := checkSIP(t, sipSteps())
	if len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
	want := Legs{Caller: netip.MustParseAddrPort("10.77.10.21:4000"), Callee: netip.MustParseAddrPort("10.77.10.22:4000"),
		RelayForCaller: netip.MustParseAddrPort("10.77.10.11:20002"), RelayForCallee: netip.MustParseAddrPort("10.77.10.11:20000")}
	if got := (Legs{legs.Caller, legs.Callee, legs.RelayForCaller, legs.RelayForCallee, judge.CallSDPs{}}); got != want {
		t.Errorf("legs %+v, want %+v", got, want)
	}
}

// TestCheckSIPSDPs checks the four SDPs CheckSIP hands to the judge, each
// at the time of its step, also when its address is wrong.
func TestCheckSIPSDPs(t *testing.T) {
	steps := sipSteps()
	steps[stepOKToA].msg = sipMsg("SIP/2.0 200 OK", "1 INVITE", "c1", "ua-a", sdp("10.77.10.99", 20002))
	legs, _ := checkSIP(t, steps)
	s := legs.SDPs
	for _, c := range []struct {
		name string
		got  judge.SDPMsg
		step int
		addr string
	}{
		{"offer", s.Offer, stepInvite, "10.77.10.21:4000"},
		{"relay offer", s.RelayOffer, stepInviteB, "10.77.10.11:20000"},
		{"relay answer", s.RelayAnswer, stepOKToA, "10.77.10.99:20002"},
		{"answer", s.Answer, stepOKFromB, "10.77.10.22:4000"},
	} {
		at := sipT0.Add(time.Duration(c.step) * time.Second)
		if c.got.Audio == nil || netip.AddrPortFrom(c.got.ConnAddr, c.got.Audio.Port).String() != c.addr || !c.got.At.Equal(at) {
			t.Errorf("%s: %+v at %v, want %s at %v", c.name, c.got.SDP, c.got.At, c.addr, at)
		}
	}
	if s.Evidence != "bridge" {
		t.Errorf("evidence %q, want bridge", s.Evidence)
	}
}

// wantFailed fails unless exactly the named check failed, with an error
// containing each of parts.
func wantFailed(t *testing.T, f map[string]error, name string, parts ...string) {
	t.Helper()
	if len(f) != 1 || f[name] == nil {
		t.Fatalf("failed %v, want only %s", f, name)
	}
	for _, p := range parts {
		if !strings.Contains(f[name].Error(), p) {
			t.Errorf("%s: %v, want %q in it", name, f[name], p)
		}
	}
}

func TestCheckSIPAnswerNotRewritten(t *testing.T) {
	// What Kamailio would forward if it lost the set and did not drop the 200.
	s := sipSteps()
	s[stepOKToA].msg = sipMsg("SIP/2.0 200 OK", "1 INVITE", "c1", "ua-a", sdp("10.77.10.22", 4000))
	_, f := checkSIP(t, s)
	wantFailed(t, f, "sip answer to caller", "10.77.10.22", "10.77.10.11")
	// The relay's address, but outside its port range.
	s[stepOKToA].msg = sipMsg("SIP/2.0 200 OK", "1 INVITE", "c1", "ua-a", sdp("10.77.10.11", 30000))
	_, f = checkSIP(t, s)
	wantFailed(t, f, "sip answer to caller", "30000")
}

func TestCheckSIPOriginalSDP(t *testing.T) {
	// The callee's 200 is missing while Kamailio's to the caller is there.
	legs, f := checkSIP(t, slices.Delete(sipSteps(), stepOKFromB, stepOKFromB+1))
	wantFailed(t, f, "sip answer from callee", "no 200 from 10.77.10.22:5060")
	if legs.Callee.IsValid() {
		t.Errorf("legs.Callee = %v without the callee's answer", legs.Callee)
	}
	for _, tc := range []struct {
		step       int
		check, msg string
		body       string
	}{
		{stepOKFromB, "sip answer from callee", "bad c= line", "v=0\r\nc=IN\r\nm=audio 4000 RTP/AVP 0\r\n"},
		{stepOKFromB, "sip answer from callee", "no audio", "v=0\r\nc=IN IP4 10.77.10.22\r\n"},
		{stepInvite, "sip offer from caller", "bad c= line", "v=0\r\nc=IN\r\nm=audio 4000 RTP/AVP 0\r\n"},
		{stepInvite, "sip offer from caller", "no audio", "v=0\r\nc=IN IP4 10.77.10.21\r\n"},
	} {
		s := sipSteps()
		start := "SIP/2.0 200 OK"
		if tc.step == stepInvite {
			start = "INVITE sip:ua-b@10.77.10.22 SIP/2.0"
		}
		s[tc.step].msg = sipMsg(start, "1 INVITE", "c1", "ua-a", tc.body)
		_, f := checkSIP(t, s)
		wantFailed(t, f, tc.check, tc.msg)
	}
}

func TestCheckSIPOwnAddress(t *testing.T) {
	// Each UA's SDP must name its own address and RTP port.
	s := sipSteps()
	s[stepInvite].msg = sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c1", "ua-a", sdp("10.77.10.21", 4002))
	_, f := checkSIP(t, s)
	wantFailed(t, f, "sip offer from caller", "10.77.10.21:4002", "10.77.10.21:4000")
	s = sipSteps()
	s[stepOKFromB].msg = sipMsg("SIP/2.0 200 OK", "1 INVITE", "c1", "ua-a", sdp("10.77.10.23", 4000))
	_, f = checkSIP(t, s)
	wantFailed(t, f, "sip answer from callee", "10.77.10.23:4000", "10.77.10.22:4000")
}

func TestCheckSIPContentType(t *testing.T) {
	// withType is step i of sipSteps with the Content-Type ct.
	withType := func(i int, ct string) []sipStep {
		s := sipSteps()
		s[i].msg = bytes.Replace(s[i].msg, []byte("Content-Type: application/sdp\r\n"), []byte("Content-Type: "+ct+"\r\n"), 1)
		return s
	}
	_, f := checkSIP(t, withType(stepInvite, "text/plain"))
	wantFailed(t, f, "sip offer from caller", "no SDP", "text/plain")
	_, f = checkSIP(t, withType(stepOKFromB, "application/sdp-x"))
	wantFailed(t, f, "sip answer from callee", "no SDP")
	// Case and parameters do not matter.
	if _, f := checkSIP(t, withType(stepOKToA, "Application/SDP; charset=utf-8")); len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
}

func TestCheckSIPWrongSet(t *testing.T) {
	s := sipSteps()
	s[stepInviteB].msg = sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c1", "ua-a", sdp("10.77.10.12", 20000))
	_, f := checkSIP(t, s)
	wantFailed(t, f, "sip offer to callee", "10.77.10.11")
}

func TestCheckSIPNoFromUser(t *testing.T) {
	s := sipSteps()
	s[stepInvite].msg = sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c1", "", sdp("10.77.10.21", 4000))
	_, f := checkSIP(t, s)
	wantFailed(t, f, "sip caller user", "ua-a")
}

func TestCheckSIPOtherCall(t *testing.T) {
	// Another call's INVITE to the callee, through relay-2, comes first.
	other := sipStep{sipKam, sipB, sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c2", "ua-c", sdp("10.77.10.12", 20000))}
	if _, f := checkSIP(t, slices.Insert(sipSteps(), stepInviteB, other)); len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
	// And a failure response of another call reaches the caller.
	busy := sipStep{sipKam, sipA, sipMsg("SIP/2.0 486 Busy Here", "1 INVITE", "c2", "ua-a", "")}
	if _, f := checkSIP(t, slices.Insert(sipSteps(), stepOKToA, busy)); len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
}

func TestCheckSIPNoInvite(t *testing.T) {
	_, f := checkSIP(t, sipSteps()[stepTrying:])
	if f["sip caller user"] == nil || f["sip offer to callee"] == nil || f["sip answer to caller"] == nil {
		t.Errorf("failed %v, want every check failed", f)
	}
}

// Kamailio kept the callee's 200, did not relay the BYE, or relayed it to
// a callee that did not answer.
func TestCheckSIPNoByeResponse(t *testing.T) {
	_, f := checkSIP(t, sipSteps()[:stepByeOKToA])
	wantFailed(t, f, "sip bye answered", "no 200 from 10.77.10.5:5060")
	_, f = checkSIP(t, sipSteps()[:stepByeB])
	wantFailed(t, f, "sip bye answered", "no 200 from 10.77.10.5:5060")
	_, f = checkSIP(t, sipSteps()[:stepByeOKFromB])
	wantFailed(t, f, "sip bye answered", "the callee did not answer")
}

func TestCheckSIPByeOfThisCall(t *testing.T) {
	_, f := checkSIP(t, slices.Delete(sipSteps(), stepBye, stepBye+1))
	wantFailed(t, f, "sip bye answered", "no BYE from 10.77.10.21:5060")
	s := sipSteps()
	s[stepByeOKToA].msg = sipMsg("SIP/2.0 200 OK", "3 BYE", "c1", "ua-a", "")
	_, f = checkSIP(t, s)
	wantFailed(t, f, "sip bye answered", "for the caller's BYE")
	// A retransmitted BYE.
	if _, f := checkSIP(t, slices.Insert(sipSteps(), stepByeB, sipSteps()[stepBye])); len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
}

func TestCheckSIPRejected(t *testing.T) {
	s := slices.Insert(sipSteps(), stepOKToA, sipStep{sipKam, sipA, sipMsg("SIP/2.0 486 Busy Here", "1 INVITE", "c1", "ua-a", "")})
	_, f := checkSIP(t, s)
	wantFailed(t, f, "sip no failure response", "486")
}

func TestCheckSIPUnparsed(t *testing.T) {
	// A 486 whose Content-Length is wrong does not parse.
	busy := sipMsg("SIP/2.0 486 Busy Here", "1 INVITE", "c1", "ua-a", "")
	busy = append(bytes.TrimSuffix(busy, []byte("Content-Length: 0\r\n\r\n")), "Content-Length: 5\r\n\r\n"...)
	_, f := checkSIP(t, slices.Insert(sipSteps(), stepOKToA, sipStep{sipKam, sipA, busy}))
	wantOnly(t, f, "sip no failure response", "sip no early body", "sip one invite transaction", "sip no stray message")
	for _, err := range f {
		if !strings.Contains(err.Error(), "did not parse: 1") {
			t.Errorf("%v, want the count of datagrams that did not parse", err)
		}
	}
}

// reinvite is an in-dialog INVITE from the caller, with CSeq number n,
// answered on both hops.
func reinvite(n string) []sipStep {
	msg := func(start, body string) []byte { return sipMsg(start, n+" INVITE", "c1", "ua-a", body) }
	inv := "INVITE sip:ua-b@10.77.10.22 SIP/2.0"
	return []sipStep{
		{sipA, sipKam, msg(inv, sdp("10.77.10.21", 4000))},
		{sipKam, sipB, msg(inv, sdp("10.77.10.11", 20000))},
		{sipB, sipKam, msg("SIP/2.0 200 OK", sdp("10.77.10.22", 4000))},
		{sipKam, sipA, msg("SIP/2.0 200 OK", sdp("10.77.10.11", 20002))},
	}
}

func TestCheckSIPAnswerCSeq(t *testing.T) {
	// A 200 of another INVITE transaction does not stand in for the
	// original answer on either hop.
	for _, tc := range []struct {
		step  int
		check string
	}{
		{stepOKFromB, "sip answer from callee"},
		{stepOKToA, "sip answer to caller"},
	} {
		s := slices.Insert(sipSteps(), stepBye, reinvite("2")...)
		_, f := checkSIP(t, slices.Delete(s, tc.step, tc.step+1))
		wantOnly(t, f, tc.check, "sip one invite transaction")
	}
	// Nor does a 200 for another method with the INVITE's CSeq number.
	s := sipSteps()
	s[stepOKFromB].msg = sipMsg("SIP/2.0 200 OK", "1 UPDATE", "c1", "ua-a", sdp("10.77.10.22", 4000))
	_, f := checkSIP(t, s)
	wantFailed(t, f, "sip answer from callee", "no 200 from 10.77.10.22:5060")
	// The 200 to a CANCEL has the INVITE's CSeq number (RFC 3261 section 9.1).
	cancelOK := sipStep{sipKam, sipA, sipMsg("SIP/2.0 200 OK", "1 CANCEL", "c1", "ua-a", "")}
	if _, f := checkSIP(t, slices.Insert(sipSteps(), stepOKToA, cancelOK)); len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
	// A provisional response is not the answer.
	s = sipSteps()
	s[stepOKFromB].msg = sipMsg("SIP/2.0 183 Session Progress", "1 INVITE", "c1", "ua-a", sdp("10.77.10.22", 4000))
	_, f = checkSIP(t, s)
	wantFailed(t, f, "sip answer from callee", "no 200 from 10.77.10.22:5060")
	// The callee's 200 needs no INVITE to the callee in the capture.
	_, f = checkSIP(t, slices.Delete(sipSteps(), stepInviteB, stepInviteB+1))
	wantFailed(t, f, "sip offer to callee", "no INVITE from 10.77.10.5:5060 to 10.77.10.22:5060")
	// Retransmissions of the answer on both hops.
	s = slices.Insert(sipSteps(), stepBye, sipSteps()[stepOKFromB], sipSteps()[stepOKToA])
	if _, f := checkSIP(t, s); len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
}

func TestCheckSIPOneInvite(t *testing.T) {
	_, f := checkSIP(t, slices.Insert(sipSteps(), stepBye, reinvite("2")...))
	wantFailed(t, f, "sip one invite transaction", "out of scope", "CSeq 2", "10.77.10.21:5060")
	// The callee's hop holds only the other transaction.
	s := slices.Insert(sipSteps(), stepBye, reinvite("2")[1:3]...)
	_, f = checkSIP(t, slices.Delete(s, stepInviteB, stepOKFromB+1))
	wantOnly(t, f, "sip offer to callee", "sip answer from callee", "sip one invite transaction")
	// The callee's own CSeq numbers may repeat the caller's.
	inv, ok := "INVITE sip:ua-a@10.77.10.21 SIP/2.0", "SIP/2.0 200 OK"
	s = slices.Insert(sipSteps(), stepBye,
		sipStep{sipB, sipKam, sipMsg(inv, "1 INVITE", "c1", "ua-a", sdp("10.77.10.22", 4000))},
		sipStep{sipKam, sipA, sipMsg(inv, "1 INVITE", "c1", "ua-a", sdp("10.77.10.11", 20002))},
		sipStep{sipA, sipKam, sipMsg(ok, "1 INVITE", "c1", "ua-a", sdp("10.77.10.21", 4000))},
		sipStep{sipKam, sipB, sipMsg(ok, "1 INVITE", "c1", "ua-a", sdp("10.77.10.11", 20000))})
	_, f = checkSIP(t, s)
	wantFailed(t, f, "sip one invite transaction", "10.77.10.22:5060")
}

func TestCheckSIPEarlySDP(t *testing.T) {
	s := slices.Insert(sipSteps(), stepOKToA, sipStep{sipKam, sipA, sipMsg("SIP/2.0 183 Session Progress", "1 INVITE", "c1", "ua-a", sdp("10.77.10.11", 20002))})
	_, f := checkSIP(t, s)
	wantFailed(t, f, "sip no early body", "183")
}

// hopChanges each move one end of a step off its hop: to ua-c, which is not
// in the call, or to port 5070.
var hopChanges = []func(*sipStep){
	func(s *sipStep) { s.src = netip.MustParseAddrPort("10.77.10.23:5060") },
	func(s *sipStep) { s.src = netip.AddrPortFrom(s.src.Addr(), 5070) },
	func(s *sipStep) { s.dst = netip.MustParseAddrPort("10.77.10.23:5060") },
	func(s *sipStep) { s.dst = netip.AddrPortFrom(s.dst.Addr(), 5070) },
}

func TestCheckSIPHopEnds(t *testing.T) {
	// A message a check uses needs both ends of its hop, ports included.
	for _, tc := range []struct {
		step  int
		check string
	}{
		{stepInvite, "sip offer from caller"},
		{stepInviteB, "sip offer to callee"},
		{stepOKFromB, "sip answer from callee"},
		{stepOKToA, "sip answer to caller"},
		{stepBye, "sip bye answered"},
		{stepByeOKToA, "sip bye answered"},
	} {
		for _, change := range hopChanges {
			s := sipSteps()
			hop := fmt.Sprintf("from %s to %s", s[tc.step].src, s[tc.step].dst)
			change(&s[tc.step])
			t.Run(fmt.Sprintf("%d %s to %s", tc.step, s[tc.step].src, s[tc.step].dst), func(t *testing.T) {
				_, f := checkSIP(t, s)
				if f["sip no stray message"] == nil {
					t.Errorf("sip no stray message passed")
				}
				if tc.step == stepInvite && len(f) == len(sipCheckNames) {
					// Without the INVITE, every check fails.
					f = map[string]error{tc.check: f[tc.check]}
				}
				// otherInvite may report the same message; not under test here.
				delete(f, "sip one invite transaction")
				delete(f, "sip no stray message")
				wantFailed(t, f, tc.check, hop)
			})
		}
	}
}

func TestCheckSIPRetransmission(t *testing.T) {
	// The same message again on the same hop.
	for i := range sipSteps() {
		if _, f := checkSIP(t, slices.Insert(sipSteps(), i+1, sipSteps()[i])); len(f) > 0 {
			t.Errorf("step %d twice: failed %v", i, f)
		}
	}
}

func TestCheckSIPStray(t *testing.T) {
	// A copy of a message off the call's hops, next to the original.
	for i := range sipSteps() {
		for _, change := range hopChanges {
			c := sipSteps()[i]
			change(&c)
			hop := fmt.Sprintf("from %s to %s", c.src, c.dst)
			t.Run(fmt.Sprintf("%d %s", i, hop), func(t *testing.T) {
				_, f := checkSIP(t, slices.Insert(sipSteps(), i+1, c))
				// otherInvite may report the same message; not under test here.
				delete(f, "sip one invite transaction")
				wantFailed(t, f, "sip no stray message", hop)
			})
		}
	}
}

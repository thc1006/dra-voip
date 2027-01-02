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

package g0b

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/srtp"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// rtcpOf is the RTCP address of the RTP address at.
func rtcpOf(at netip.AddrPort) netip.AddrPort { return netip.AddrPortFrom(at.Addr(), at.Port()+1) }

// newDTLSRun is newSRTPRun of M01-DTLS: each leg carried RTP both ways, that
// of ua-b also one RTCP packet, and each UA logged its leg's keys.
func newDTLSRun(t *testing.T, dir string) (*srtpRun, g0a.Legs) {
	t.Helper()
	s := newSRTPRun(t, dir, "")
	s.r.CaseID = "M01-DTLS"
	crypto := regexp.MustCompile(`a=crypto:[^\r]*`)
	for i, u := range s.sip {
		if !crypto.Match(u.Payload) {
			continue
		}
		// The relay has one certificate for both legs.
		n := u.Src.Addr().As4()[3]
		b := bytes.Replace(u.Payload, []byte("RTP/SAVP"), []byte("UDP/TLS/RTP/SAVP"), 1)
		s.setSDP(i, crypto.ReplaceAll(b, fmt.Appendf(nil, "a=setup:actpass\r\na=fingerprint:SHA-256 %02X%s", n, strings.Repeat(":4A", 31))))
	}
	s.pcap(t, "kamailio", s.sip)
	top := g2Topology()
	top.Sets["ua-a"] = 390960
	_, legs, ok := g0a.SIPCall(s.sip, top, m01)
	if !ok {
		t.Fatal("the fixture lacks an SDP")
	}
	s.relay = nil
	for _, l := range [][2]netip.AddrPort{{legs.Caller, legs.RelayForCaller}, {legs.Callee, legs.RelayForCallee}} {
		s.relay = append(s.relay, capture.UDP{At: s.sip[0].At, Src: l[0], Dst: l[1], Payload: []byte{22, 254, 253, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1}})
		for seq := range byte(3) {
			s.relay = append(s.relay, s.pkt(t, l[0], l[1], seq), s.pkt(t, l[1], l[0], seq))
		}
	}
	for at, k := range maps.Clone(s.keys) {
		s.keys[rtcpOf(at)] = append([]byte{1}, k[1:]...)
	}
	// The key and packet of libsrtp's srtp_validate.
	s.keys[rtcpOf(legs.Callee)], _ = hex.DecodeString("e1f97a0d3e018be0d64fa32c06de41390ec675ad498afeebb6960b3aabe6")
	srtcp, _ := hex.DecodeString("81c8000bcafebabe7128035be487b9bdbef89041f977a5a880000001993e08cd54d6c1230798")
	s.relay = append(s.relay, capture.UDP{At: s.sip[0].At, Src: rtcpOf(legs.Callee), Dst: rtcpOf(legs.RelayForCallee), Payload: srtcp})
	s.uaLog(t, "ua-a", legs.Caller, legs.RelayForCaller)
	s.uaLog(t, "ua-b", legs.Callee, legs.RelayForCallee)
	return s, legs
}

// setSDP makes b, whose body has another length, packet i of the SIP.
func (s *srtpRun) setSDP(i int, b []byte) {
	_, body, _ := bytes.Cut(b, []byte("\r\n\r\n"))
	s.sip[i].Payload = regexp.MustCompile(`Content-Length: *\d+`).ReplaceAll(b, fmt.Appendf(nil, "Content-Length: %d", len(body)))
}

// uaLog writes the lines pjsua 2.18 logs of the handshakes of ua, whose RTP
// has the address at, with relay; RTCP has the next ports. The handshakes of
// ua-a are done before its call is answered, which starts its SRTP.
func (s *srtpRun) uaLog(t *testing.T, ua string, at, relay netip.AddrPort) {
	t.Helper()
	const (
		rtpDone  = "15:08:11.387     dtls0x1 !DTLS-SRTP negotiation for RTP channel completed!\n"
		rtcpDone = "15:08:11.388     dtls0x1  DTLS-SRTP negotiation for RTCP channel completed!\n"
		started  = "SRTP started, keying=DTLS-SRTP, crypto=AES_CM_128_HMAC_SHA1_80\n"
	)
	rtcp := rtcpDone + s.keyLines("", rtcpOf(at), rtcpOf(relay))
	log := rtpDone + s.keyLines("", at, relay) + "15:08:11.388     srtp0x1  " + started + rtcp
	if ua == "ua-a" {
		log = rtpDone + rtcp + otherThread + s.keyLines("......", at, relay) + "15:08:11.388     srtp0x1  ......" + started
	}
	writeFile(t, filepath.Join(s.dir, ua, "out", "pjsua.log"), log+pjsuaEnd)
}

const otherThread = "15:08:11.388     pjsua_app.c !.....Call 0 state changed to CONNECTING\n"

// keyLines are pjsua's lines of the keys of at and relay.
func (s *srtpRun) keyLines(indent string, at, relay netip.AddrPort) string {
	line := "15:08:11.388     srtp0x1  " + indent + "%s: AES_CM_128_HMAC_SHA1_80 key=%s\n"
	return fmt.Sprintf(line+line, "TX", base64.StdEncoding.EncodeToString(s.keys[at]), "RX", base64.StdEncoding.EncodeToString(s.keys[relay]))
}

// editLog changes the pjsua.log of ua.
func (s *srtpRun) editLog(t *testing.T, ua, from, to string) {
	t.Helper()
	name := filepath.Join(s.dir, ua, "out", "pjsua.log")
	b, err := os.ReadFile(name)
	if err != nil || !strings.Contains(string(b), from) {
		t.Fatalf("no %q in the log of %s, %v", from, ua, err)
	}
	writeFile(t, name, strings.ReplaceAll(string(b), from, to))
}

func TestDTLSJudgment(t *testing.T) {
	cut := func(s *srtpRun) { s.r.CaptureHealth[1].Drops.OK = false } // worker-a's
	inClear := func(s *srtpRun, src, dst netip.AddrPort, kind byte) {
		p := append([]byte{0x80, kind, 0, 9, 0, 0, 0, 9, 0, 0, 0, 7}, bytes.Repeat([]byte{0xff}, 28)...)
		s.relay = append(s.relay, capture.UDP{At: s.relay[1].At, Src: src, Dst: dst, Payload: p})
	}
	toCallee := func(s *srtpRun, l g0a.Legs) { inClear(s, l.RelayForCallee, l.Callee, 0) }
	silent := func(s *srtpRun, l g0a.Legs) { // ua-b sends no RTP
		s.relay = slices.DeleteFunc(s.relay, func(u capture.UDP) bool { return u.Src == l.Callee })
	}
	sdp := func(t *testing.T, s *srtpRun, src byte, from, to string) {
		n := 0
		for i, u := range s.sip {
			if u.Src.Addr().As4()[3] == src && bytes.Contains(u.Payload, []byte(from)) {
				s.setSDP(i, bytes.Replace(u.Payload, []byte(from), []byte(to), 1))
				n++
			}
		}
		if n == 0 {
			t.Fatalf("no SDP from .%d with %q", src, from)
		}
	}
	relayPlain := func(t *testing.T, s *srtpRun, _ g0a.Legs) { sdp(t, s, 10, "UDP/TLS/RTP/SAVP", "RTP/AVP") }
	noAnswer := func(_ *testing.T, s *srtpRun, _ g0a.Legs) {
		s.sip = slices.DeleteFunc(s.sip, func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200")) })
	}
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *srtpRun, g0a.Legs)
		want   runjson.JudgmentResult
		reason []string
	}{
		{"both legs", nil, "holds", nil},
		{"RTP in the clear", func(_ *testing.T, s *srtpRun, l g0a.Legs) { toCallee(s, l) }, "fail", []string{"1 RTP packets from 10.77.0.1", "not under the key of ua-b"}},
		{"RTP of ua-b in the clear", func(_ *testing.T, s *srtpRun, l g0a.Legs) {
			inClear(s, l.Callee, l.RelayForCallee, 0)
		}, "fail", []string{"1 RTP packets from 10.77.0.22", "not under the key of ua-b"}},
		{"the relay reuses an SRTP index to the callee", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			s.relay = append(s.relay, s.pktOf(t, l.RelayForCallee, l.Callee, 1, 0xfe))
		}, "fail", []string{"1 RTP packets from 10.77.0.11", "reuse an SRTP index"}},
		{"a copy of a packet of the relay", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			s.relay = append(s.relay, s.pkt(t, l.RelayForCallee, l.Callee, 1))
		}, "holds", nil},
		{"the relay sends ua-b a packet as ua-a sent it", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			u := s.pkt(t, l.Caller, l.RelayForCaller, 1)
			u.Src, u.Dst = l.RelayForCallee, l.Callee
			s.relay = append(s.relay, u)
		}, "fail", []string{"1 RTP packets from 10.77.0.11", "not under the key of ua-b"}},
		{"ua-b reuses an SRTP index", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			s.relay = append(s.relay, s.pktOf(t, l.Callee, l.RelayForCallee, 1, 0xfe))
		}, "holds", nil},
		{"RTCP in the clear", func(_ *testing.T, s *srtpRun, l g0a.Legs) {
			inClear(s, rtcpOf(l.RelayForCallee), rtcpOf(l.Callee), 200)
		}, "fail", []string{"1 RTCP packets from 10.77.0.1", "not under the key of ua-b"}},
		{"RTP from another port of the relay", func(_ *testing.T, s *srtpRun, l g0a.Legs) {
			inClear(s, netip.AddrPortFrom(l.RelayForCallee.Addr(), 4000), l.Callee, 0)
		}, "fail", []string{"RTP or RTCP from 10.77.0.11:4000 to 10.77.0.22", "the SDPs of ua-b's leg"}},
		{"RTP of ua-b to the relay's RTCP port", func(_ *testing.T, s *srtpRun, l g0a.Legs) {
			inClear(s, l.Callee, rtcpOf(l.RelayForCallee), 0)
		}, "fail", []string{"RTP or RTCP from 10.77.0.22", "the SDPs of ua-b's leg"}},
		{"RTP from the relay's RTP port to the RTCP port of ua-a", func(_ *testing.T, s *srtpRun, l g0a.Legs) {
			inClear(s, l.RelayForCaller, rtcpOf(l.Caller), 0)
		}, "fail", []string{"RTP or RTCP from 10.77.0.11", "the SDPs of ua-a's leg"}},
		{"RTCP under the RTP key", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			// The RTCP in s.relay stays, now under the key logged for RTP.
			s.keys[l.Callee], s.keys[rtcpOf(l.Callee)] = s.keys[rtcpOf(l.Callee)], s.keys[l.Callee]
			s.uaLog(t, "ua-b", l.Callee, l.RelayForCallee)
			silent(s, l)
			s.relay = append(s.relay, s.pkt(t, l.Callee, l.RelayForCallee, 1))
		}, "holds", nil},
		{"RTP in the clear at a cut tap", func(_ *testing.T, s *srtpRun, l g0a.Legs) { toCallee(s, l); cut(s) }, "fail", []string{"not under the key of ua-b", "tap-lm-worker-a may lack packets"}},
		{"RTP in the clear and no log of ua-a", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			toCallee(s, l)
			writeFile(t, filepath.Join(s.dir, "ua-a", "out", "pjsua.log"), "")
		}, "fail", []string{"not under the key of ua-b", "the pjsua.log of ua-a is cut"}},
		{"a cut tap", func(_ *testing.T, s *srtpRun, _ g0a.Legs) { cut(s) }, "void", []string{"tap-lm-worker-a may lack packets"}},
		{"nothing to ua-b", func(_ *testing.T, s *srtpRun, l g0a.Legs) {
			s.relay = slices.DeleteFunc(s.relay, func(u capture.UDP) bool { return u.Dst == l.Callee })
		}, "fail", []string{"no SRTP from 10.77.0.1"}},
		{"nothing from ua-b", func(_ *testing.T, s *srtpRun, l g0a.Legs) { silent(s, l) }, "fail", []string{"no SRTP from 10.77.0.22"}},
		{"ua-b refuses the relay's certificate", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			silent(s, l)
			s.editLog(t, "ua-b", s.keyLines("", l.Callee, l.RelayForCallee), "")
			s.editLog(t, "ua-b", s.keyLines("", rtcpOf(l.Callee), rtcpOf(l.RelayForCallee)), "")
			s.editLog(t, "ua-b", "SRTP started", "")
		}, "fail", []string{"no SRTP from 10.77.0.22", "the pjsua.log of ua-b: no keys after the handshake for RTP"}},
		{"nothing from ua-b, whose log is cut", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			silent(s, l)
			writeFile(t, filepath.Join(s.dir, "ua-b", "out", "pjsua.log"), "15:08:11.388 x\n")
		}, "fail", []string{"no SRTP from 10.77.0.22", "the pjsua.log of ua-b is cut"}},
		{"nothing from ua-b, which has no log", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			silent(s, l)
			if err := os.Remove(filepath.Join(s.dir, "ua-b", "out", "pjsua.log")); err != nil {
				t.Fatal(err)
			}
		}, "fail", []string{"no SRTP from 10.77.0.22", "no such file"}},
		{"nothing at a cut tap", func(_ *testing.T, s *srtpRun, _ g0a.Legs) { s.relay = s.relay[:1]; cut(s) }, "void", []string{"tap-lm-worker-a may lack packets"}},
		{"no negotiation", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			writeFile(t, filepath.Join(s.dir, "ua-b", "out", "pjsua.log"), pjsuaEnd)
		}, "fail", []string{"ua-b negotiated no DTLS-SRTP for RTP"}},
		{"no negotiation for RTCP", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			s.editLog(t, "ua-b", "negotiation for RTCP channel completed!", "")
		}, "fail", []string{"ua-b negotiated no DTLS-SRTP for RTCP"}},
		{"no keys of RTP in the log", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			s.editLog(t, "ua-b", "SRTP started", "")
		}, "void", []string{"no keys after the handshake for RTP ", "no keys after the handshake for RTCP"}},
		{"keys of another thread before the start", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			s.editLog(t, "ua-a", " ......SRTP started", "!......SRTP started")
		}, "void", []string{"the pjsua.log of ua-a: no keys after the handshake for RTP"}},
		{"another thread before and between the keys", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			for _, k := range []string{" TX", " RX", " ......RX"} {
				line := "15:08:11.388     srtp0x1 "
				s.editLog(t, "ua-a", line+k, otherThread+line+"!"+k[1:])
			}
		}, "holds", nil},
		{"the keys of RTP logged again", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			rtcp := "15:08:11.388     dtls0x1  DTLS-SRTP negotiation for RTCP"
			s.editLog(t, "ua-b", rtcp, s.keyLines("", l.Callee, l.RelayForCallee)+rtcp)
		}, "holds", nil},
		{"no keys of RTCP in the log", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			s.editLog(t, "ua-b", s.keyLines("", rtcpOf(l.Callee), rtcpOf(l.RelayForCallee)), "")
		}, "void", []string{"the pjsua.log of ua-b: no keys after the handshake for RTCP"}},
		{"no RTCP port in an SDP", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			sdp(t, s, 22, "a=rtcp:", "a=x-rtcp:")
		}, "void", []string{"do not give both addresses of its RTCP"}},
		{"no RTCP port in the relay's SDPs", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			sdp(t, s, 10, "a=rtcp:", "a=x-rtcp:")
		}, "void", []string{"do not give both addresses of its RTCP"}},
		{"a log cut after the keys", func(t *testing.T, s *srtpRun, _ g0a.Legs) { s.editLog(t, "ua-b", pjsuaEnd, "") }, "holds", nil},
		{"a cut log", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			writeFile(t, filepath.Join(s.dir, "ua-b", "out", "pjsua.log"), "15:08:11.388 x\n")
		}, "void", []string{"the pjsua.log of ua-b is cut"}},
		{"no log", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			if err := os.Remove(filepath.Join(s.dir, "ua-b", "out", "pjsua.log")); err != nil {
				t.Fatal(err)
			}
		}, "void", []string{"pjsua.log"}},
		{"another suite", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			s.editLog(t, "ua-a", "AES_CM_128_HMAC_SHA1_80", "AEAD_AES_128_GCM")
		}, "void", []string{"a key of AEAD_AES_128_GCM"}},
		{"a key of another length", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			s.editLog(t, "ua-a", "SHA1_80 key=", "SHA1_80 key=AAAA")
		}, "void", []string{"a key of AES_CM_128_HMAC_SHA1_80 that this judge cannot use"}},
		{"an answer without DTLS", func(t *testing.T, s *srtpRun, _ g0a.Legs) { sdp(t, s, 22, "UDP/TLS/RTP/SAVP", "RTP/AVP") }, "fail", []string{"the SDP of 10.77.0.22", "is not of DTLS-SRTP"}},
		{"an SDES key too", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			sdp(t, s, 21, "a=setup", "a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:x\r\na=setup")
		}, "fail", []string{"the SDP of 10.77.0.21", "is not of DTLS-SRTP"}},
		{"two fingerprints", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			sdp(t, s, 21, "a=setup", "a=fingerprint:SHA-256 00\r\na=setup")
		}, "fail", []string{"the SDP of 10.77.0.21", "is not of DTLS-SRTP"}},
		{"ua-a's fingerprint sent on", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			sdp(t, s, 10, "SHA-256 0A", "SHA-256 15")
		}, "fail", []string{"gave the other side the fingerprint of 10.77.0.21"}},
		{"ua-b's fingerprint sent on", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			sdp(t, s, 10, "SHA-256 0A", "SHA-256 16")
		}, "fail", []string{"gave the other side the fingerprint of 10.77.0.22"}},
		{"ua-a's fingerprint sent on in lower case", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			sdp(t, s, 10, "SHA-256 0A", "sha-256 15")
		}, "fail", []string{"gave the other side the fingerprint of 10.77.0.21"}},
		{"a relay without DTLS", relayPlain, "fail", []string{"the SDP of 10.77.0.11:2008 is not", "the SDP of 10.77.0.11:2060 is not"}},
		{"a relay without DTLS and no answer in the capture", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			relayPlain(t, s, l)
			noAnswer(t, s, l)
		}, "fail", []string{"the SDP of 10.77.0.11:2008 is not", "lacks an SDP of the call"}},
		{"an answer without DTLS and then one with it", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			good := slices.Clone(s.sip)
			sdp(t, s, 22, "UDP/TLS/RTP/SAVP", "RTP/AVP")
			s.sip = append(s.sip, good...)
		}, "fail", []string{"the SDP of 10.77.0.22", "is not of DTLS-SRTP"}},
		{"an answer with another fingerprint later", func(t *testing.T, s *srtpRun, _ g0a.Legs) {
			first := slices.Clone(s.sip)
			sdp(t, s, 22, "SHA-256 16", "SHA-256 17")
			s.sip = append(first, s.sip...)
		}, "fail", []string{"the SDP of 10.77.0.22", "is not of DTLS-SRTP"}},
		{"no answer in the capture", noAnswer, "void", []string{"lacks an SDP of the call"}},
		{"no handshake of ua-b and no answer in the capture", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			writeFile(t, filepath.Join(s.dir, "ua-b", "out", "pjsua.log"), pjsuaEnd)
			noAnswer(t, s, l)
		}, "fail", []string{"ua-b negotiated no DTLS-SRTP for RTP", "lacks an SDP of the call"}},
		{"no handshake of ua-b and no offer to it in the capture", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			writeFile(t, filepath.Join(s.dir, "ua-b", "out", "pjsua.log"), pjsuaEnd)
			s.sip = slices.DeleteFunc(s.sip, func(u capture.UDP) bool {
				return u.Dst.Addr() == l.Callee.Addr() && bytes.HasPrefix(u.Payload, []byte("INVITE"))
			})
		}, "fail", []string{"ua-b negotiated no DTLS-SRTP for RTP", "lacks an SDP of the call"}},
		{"no answer to ua-a", func(t *testing.T, s *srtpRun, l g0a.Legs) {
			writeFile(t, filepath.Join(s.dir, "ua-a", "out", "pjsua.log"), pjsuaEnd)
			noAnswer(t, s, l)
		}, "void", []string{"lacks an SDP of the call"}},
		{"RTP of ua-a in the clear and no answer of ua-b in the capture", func(_ *testing.T, s *srtpRun, l g0a.Legs) {
			inClear(s, l.Caller, l.RelayForCaller, 0)
			s.sip = slices.DeleteFunc(s.sip, func(u capture.UDP) bool {
				return u.Src.Addr() == l.Callee.Addr() && bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200"))
			})
		}, "fail", []string{"not under the key of ua-a", "lacks an SDP of the call"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, legs := newDTLSRun(t, t.TempDir())
			if tc.change != nil {
				tc.change(t, s, legs)
			}
			s.pcap(t, "kamailio", s.sip)
			s.pcap(t, "relay-1", s.relay)
			j := srtpJudgment(s.dir, s.r, s.files)
			got := fmt.Sprint(j.Reasons)
			for _, r := range tc.reason {
				if !strings.Contains(got, r) {
					t.Errorf("reasons %q lack %q", j.Reasons, r)
				}
			}
			if j.Result != tc.want || (tc.reason == nil) != (j.Reasons == nil) {
				t.Errorf("result %s, reasons %q; want %s", j.Result, j.Reasons, tc.want)
			}
		})
	}
}

// The analysis reads M01-DTLS, M19 and NG15 under the keys of both logs, those
// of RTCP too, which for a UA's RTCP are both of its keys. It has nil for the
// keys that a log lacks, also where there is no log, and none without all SDPs.
func TestDTLSMediaKeys(t *testing.T) {
	s, legs := newDTLSRun(t, t.TempDir())
	for _, ua := range []netip.AddrPort{legs.Caller, legs.Callee} {
		s.keys[rtcpOf(ua)] = slices.Concat(s.keys[rtcpOf(ua)], s.keys[ua])
	}
	item := baseline.Item{CaseID: "M01-DTLS"}
	keys := func() srtp.Keys {
		k, err := analysisInput(t, s.dir, item).Keys(s.sip)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	for _, item = range []baseline.Item{item, {CaseID: "M19", Variant: "dtls"}, {CaseID: "NG15", Variant: "dtls"}} {
		if got := keys(); len(got) != 8 || !maps.EqualFunc(got, s.keys, bytes.Equal) {
			t.Errorf("%s: keys %x, want %x", item.CaseID, got, s.keys)
		}
	}
	s.editLog(t, "ua-b", "for RTCP", "for")
	s.keys[rtcpOf(legs.Callee)], s.keys[rtcpOf(legs.RelayForCallee)] = nil, nil
	same := func(a, b []byte) bool { return bytes.Equal(a, b) && (a == nil) == (b == nil) }
	if got := keys(); !maps.EqualFunc(got, s.keys, same) {
		t.Errorf("without ua-b's RTCP keys %x, want %x", got, s.keys)
	}
	if err := os.Remove(filepath.Join(s.dir, "ua-b", "out", "pjsua.log")); err != nil {
		t.Fatal(err)
	}
	s.keys[legs.Callee], s.keys[legs.RelayForCallee] = nil, nil
	if got := keys(); !maps.EqualFunc(got, s.keys, same) {
		t.Errorf("without ua-b's log %x, want %x", got, s.keys)
	}
	s.sip = s.sip[:1]
	if got := keys(); len(got) != 0 {
		t.Errorf("without the answers %x, want none", got)
	}
}

// A formal run of M01-DTLS or M19 passes only with its path-srtp judgment.
func TestJudgeFormalDTLS(t *testing.T) {
	for caseID, variant := range map[string]string{"M01-DTLS": "", "M19": "dtls"} {
		dir := formalDir(t, "", "{}", 0)
		s, _ := newDTLSRun(t, dir)
		s.pcap(t, "relay-1", s.relay)
		srtpRunJSON(t, dir, caseID, variant)
		for _, want := range []runjson.VerdictValue{"PASS", "FAIL"} {
			r, err := JudgeFormal(dir, oracle.Params{}, srtpPath, srtpFiles, nil)
			if err != nil {
				t.Fatal(err)
			}
			if r.Verdict.Value != want {
				t.Errorf("%s: verdict %+v, judgments %+v; want %s", caseID, r.Verdict, r.Judgments, want)
			}
			writeFile(t, filepath.Join(dir, "ua-b", "out", "pjsua.log"), pjsuaEnd)
		}
	}
}

// In M01-DTLS the time that netem held a handshake datagram to a UA is no
// part of that UA's pause while the captures agree on its leg; any other
// pause, and any other case, stays.
func TestEvidenceHandshakePause(t *testing.T) {
	top := topology.G0b()
	a, b := netip.AddrPortFrom(top.UAs[0].IP, 4000), netip.AddrPortFrom(top.UAs[1].IP, 4000)
	forA, forB := netip.AddrPortFrom(top.Relays[0].IP, 20002), netip.AddrPortFrom(top.Relays[0].IP, 20000)
	t0 := time.Date(2026, 12, 7, 12, 0, 15, 0, time.UTC) // 10 s into evidenceRun's
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	type captures = map[string][]capture.UDP
	put := func(c captures, ms int, src, dst netip.AddrPort, payload []byte, vms ...string) {
		for _, vm := range vms {
			c[vm] = append(c[vm], capture.UDP{At: at(ms), Src: src, Dst: dst, Payload: payload})
		}
	}
	// lose drops what vm's capture has at each of ms.
	lose := func(vm string, ms ...int) func(captures) {
		return func(c captures) {
			c[vm] = slices.DeleteFunc(c[vm], func(u capture.UDP) bool {
				return slices.ContainsFunc(ms, func(ms int) bool { return u.At.Equal(at(ms)) })
			})
		}
	}
	// relayRTP is an RTP packet from the relay to ua-b that only vms hold.
	relayRTP := func(vms ...string) func(captures) {
		return func(c captures) { put(c, 250, forB, b, []byte{0x80, 2}, vms...) }
	}
	const (
		none   = "bridge 0, tap-lm-worker-a 0, tap-lm-ua-1 0, tap-lm-ua-2 0, incomplete [tap-lm-worker-b]"
		all    = "incomplete [bridge tap-lm-worker-a tap-lm-worker-b tap-lm-ua-1 tap-lm-ua-2]"
		every  = "bridge 2, tap-lm-worker-a 2, tap-lm-ua-1 2, tap-lm-ua-2 2, " + all
		callee = "incomplete [bridge tap-lm-worker-a tap-lm-worker-b tap-lm-ua-2]"
		ofB    = "bridge 2, tap-lm-worker-a 2, tap-lm-ua-1 0, tap-lm-ua-2 2, " + callee
		caller = "incomplete [tap-lm-worker-a tap-lm-worker-b tap-lm-ua-1]"
	)
	for _, tc := range []struct {
		name, caseID string
		netem        *lab.Netem
		sentB, rtp   int // ms from the INVITE to the first datagram to ua-b and to the RTP
		edit         func(captures)
		want         string
	}{
		{"handshake", "M01-DTLS", &FormalNetem, 50, 340, nil, none},
		{"handshake in M19", "M19", &FormalNetem, 50, 340, nil, none},
		{"no DTLS case", "F05", &FormalNetem, 50, 340, nil, every},
		{"no netem", "M01-DTLS", nil, 50, 340, nil, every},
		{"netem of 10 ms", "M01-DTLS", &lab.Netem{DelayMs: 10}, 50, 340, nil, every},
		{"RTP 150 ms later", "M01-DTLS", &FormalNetem, 50, 490, nil, "bridge 1, tap-lm-worker-a 1, tap-lm-ua-1 1, tap-lm-ua-2 1, " + all},
		{"held 225 ms", "M01-DTLS", &FormalNetem, -35, 340, nil, none},
		{"held 226 ms", "M01-DTLS", &FormalNetem, -36, 340, nil, "bridge 1, tap-lm-worker-a 1, tap-lm-ua-1 0, tap-lm-ua-2 1, " + callee},
		{"other payloads at ua-a's tap", "M01-DTLS", &FormalNetem, 50, 340, func(c captures) {
			for i, u := range c["ua-1"] {
				if u.Src == forA && u.At.Before(at(340)) {
					c["ua-1"][i].Payload = []byte{22, 9}
				}
			}
		}, "bridge 0, tap-lm-worker-a 2, tap-lm-ua-1 2, tap-lm-ua-2 0, " + caller},
		{"plain RTP before the handshake", "M01-DTLS", &FormalNetem, 50, 340, func(c captures) {
			put(c, 100, a, forA, []byte{0x80}, "worker-a", "ua-1", "bridge")
		}, "bridge 0, tap-lm-worker-a 1, tap-lm-ua-1 2, tap-lm-ua-2 0, " + caller},
		{"relay's tap lost the UAs' datagrams", "M01-DTLS", &FormalNetem, 50, 340, lose("worker-a", 192, 202),
			"bridge 2, tap-lm-worker-a 1, tap-lm-ua-1 2, tap-lm-ua-2 2, " + all},
		{"ua-b's tap lost one", "M01-DTLS", &FormalNetem, 50, 340, lose("ua-2", 192),
			"bridge 2, tap-lm-worker-a 2, tap-lm-ua-1 0, tap-lm-ua-2 1, " + callee},
		{"bridge lost one", "M01-DTLS", &FormalNetem, 50, 340, lose("bridge", 192),
			"bridge 1, tap-lm-worker-a 2, tap-lm-ua-1 0, tap-lm-ua-2 2, " + callee},
		{"relay's RTP not at its tap", "M01-DTLS", &FormalNetem, 50, 340, relayRTP("ua-2", "bridge"), ofB},
		{"relay's RTP not at ua-b's tap", "M01-DTLS", &FormalNetem, 50, 340, relayRTP("worker-a", "bridge"), ofB},
		{"relay's RTP not at the bridge", "M01-DTLS", &FormalNetem, 50, 340, relayRTP("worker-a", "ua-2"), ofB},
		{"ua-b's RTCP not at the relay's tap", "M01-DTLS", &FormalNetem, 50, 340, func(c captures) {
			put(c, 250, rtcpOf(b), rtcpOf(forB), []byte{22, 6}, "ua-2", "bridge")
		}, ofB},
		{"another port of the relay not at its tap", "M01-DTLS", &FormalNetem, 50, 340, func(c captures) {
			put(c, 250, netip.AddrPortFrom(forB.Addr(), 30000), b, []byte{22, 6}, "ua-2", "bridge")
		}, ofB},
		{"other ports at the relay's tap", "M01-DTLS", &FormalNetem, 50, 340, func(c captures) {
			put(c, 250, rtcpOf(forB), rtcpOf(b), []byte{22, 6}, "ua-2", "bridge")
			put(c, 250, forB, rtcpOf(b), []byte{22, 6}, "worker-a")
		}, ofB},
		{"handshake on another port", "M01-DTLS", &FormalNetem, 50, 490, func(c captures) {
			put(c, 330, forB, rtcpOf(b), []byte{22, 6}, "worker-a", "bridge")
			put(c, 480, forB, rtcpOf(b), []byte{22, 6}, "ua-2")
			put(c, 330, rtcpOf(forB), b, []byte{22, 7}, "worker-a", "bridge")
			put(c, 480, rtcpOf(forB), b, []byte{22, 7}, "ua-2")
		}, "bridge 1, tap-lm-worker-a 1, tap-lm-ua-1 1, tap-lm-ua-2 1, " + all},
		{"at ua-a's tap before the relay's", "M01-DTLS", &FormalNetem, 50, 340, func(c captures) {
			lose("ua-1", 200)(c)
			put(c, 59, forA, a, []byte{22, 1}, "ua-1")
		}, "bridge 0, tap-lm-worker-a 2, tap-lm-ua-1 2, tap-lm-ua-2 0, " + caller},
		{"no RTP from ua-b", "M01-DTLS", &FormalNetem, 50, 340, func(c captures) {
			for vm := range c {
				c[vm] = slices.DeleteFunc(c[vm], func(u capture.UDP) bool { return u.Src == b && u.Payload[0] == 0x80 })
			}
		}, ofB},
	} {
		s, d, rc := evidenceRun(t)
		s.Item = &Item{Item: baseline.Item{CaseID: tc.caseID}, Netem: tc.netem}
		udps := tapCall(t0, "ua-b")
		for vm := range udps {
			udps[vm] = slices.DeleteFunc(udps[vm], func(u capture.UDP) bool { return u.Payload[0] == 0x80 && u.At.Before(at(tc.rtp)) })
		}
		for _, f := range []struct {
			vm         string
			src, dst   netip.AddrPort
			sent, seen int
			payload    []byte
		}{
			{"ua-1", forA, a, 60, 200, []byte{22, 1}},
			{"ua-1", forA, a, 204, 330, []byte{20, 2}},
			{"ua-2", forB, b, tc.sentB, 190, []byte{22, 1}},
			{"ua-2", forB, b, 194, 325, []byte{22, 2}},
			{"ua-2", forB, b, 196, 300, []byte{22, 3}},
			{"ua-2", forB, b, 330, 480, []byte{0x80, 1}}, // RTP is no handshake
		} {
			put(udps, f.sent, f.src, f.dst, f.payload, "worker-a")
			put(udps, f.seen, f.src, f.dst, f.payload, f.vm)
		}
		put(udps, 202, a, forA, []byte{22, 4}, "worker-a", "ua-1")
		put(udps, 192, b, forB, []byte{22, 5}, "worker-a", "ua-2")
		for ms := 1000; ms < 1300; ms += 20 { // tapCall's ua-b pauses there
			put(udps, ms, b, forB, []byte{0x80}, "worker-a", "ua-2")
		}
		put(udps, 2010, forA, a, []byte{0x80}, "worker-a") // a whole capture goes on after the BYE
		udps["bridge"] = slices.Concat(udps["cp"], udps["worker-a"])
		if tc.edit != nil {
			tc.edit(udps)
		}
		for vm := range udps {
			slices.SortStableFunc(udps[vm], func(x, y capture.UDP) int { return x.At.Compare(y.At) })
		}
		writeTaps(t, rc.Dir, at(-5000), udps)
		writeCapture(t, rc.Dir, lab.MediaBridge, at(-5000), udps["bridge"])
		r, err := Evidence(s, d, rc, evidenceCall)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, h := range r.CaptureHealth {
			if h.Continuity.Control != "" {
				got = append(got, fmt.Sprintf("%s %d", h.Capture, len(h.Continuity.Gaps)))
			}
		}
		if len(r.Directions) != 2 {
			t.Errorf("%s: %d directions, want 2", tc.name, len(r.Directions))
		}
		for _, dir := range r.Directions {
			g := fmt.Sprintf("%s, incomplete %v", strings.Join(got, ", "), dir.Loss.EndToEnd.CaptureIncomplete)
			if g != tc.want {
				t.Errorf("%s, %s to %s: pauses %s; want %s", tc.name, dir.From, dir.To, g, tc.want)
			}
		}
	}
}

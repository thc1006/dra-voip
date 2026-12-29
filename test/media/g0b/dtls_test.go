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

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/srtp"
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
		s.relay = append(s.relay, capture.UDP{At: s.sip[0].At, Src: l[0], Dst: l[1], Payload: []byte{22, 254, 253, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}})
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

// The analysis reads M01-DTLS under the keys of both logs, those of RTCP
// too, which for a UA's RTCP are both of its keys. It has nil for the keys
// that a log lacks, also where there is no log, and none without all SDPs.
func TestDTLSMediaKeys(t *testing.T) {
	s, legs := newDTLSRun(t, t.TempDir())
	for _, ua := range []netip.AddrPort{legs.Caller, legs.Callee} {
		s.keys[rtcpOf(ua)] = slices.Concat(s.keys[rtcpOf(ua)], s.keys[ua])
	}
	keys := func() srtp.Keys {
		k, err := analysisInput(t, s.dir, baseline.Item{CaseID: "M01-DTLS"}).Keys(s.sip)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	if got := keys(); len(got) != 8 || !maps.EqualFunc(got, s.keys, bytes.Equal) {
		t.Errorf("keys %x, want %x", got, s.keys)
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

// A formal run of M01-DTLS passes only with its path-srtp judgment.
func TestJudgeFormalDTLS(t *testing.T) {
	dir := formalDir(t, "", "{}", 0)
	s, _ := newDTLSRun(t, dir)
	s.pcap(t, "relay-1", s.relay)
	srtpRunJSON(t, dir, "M01-DTLS", "")
	for _, want := range []runjson.VerdictValue{"PASS", "FAIL"} {
		r, err := JudgeFormal(dir, oracle.Params{}, srtpPath, srtpFiles, nil)
		if err != nil {
			t.Fatal(err)
		}
		if r.Verdict.Value != want {
			t.Errorf("verdict %+v, judgments %+v; want %s", r.Verdict, r.Judgments, want)
		}
		writeFile(t, filepath.Join(dir, "ua-b", "out", "pjsua.log"), pjsuaEnd)
	}
}

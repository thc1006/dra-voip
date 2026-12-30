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
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// refuse adds a re-INVITE of ua-a at 100 ms that ua-b refuses, which ua-a
// gets at 110 ms, and the BYE at 1000 ms, on the clock it returns. ua-a's tap
// is whole.
func (s *srtpRun) refuse() (at func(ms int) time.Time) {
	t0 := s.sip[len(s.sip)-1].At
	at = func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	ua, kam := s.sip[0].Src, s.sip[0].Dst
	ub := netip.AddrPortFrom(netip.MustParseAddr("10.77.0.22"), ua.Port())
	s.sip = append(s.sip, sipMsg(at(100), ua, kam, reINVITE, "99999 INVITE"), sipMsg(at(105), ub, kam, refused500, "99999 INVITE"),
		sipMsg(at(110), kam, ua, refused500, "99999 INVITE"), sipMsg(at(1000), ua, kam, "BYE sip:ua-b@10.77.0.22:5060 SIP/2.0", "100000 BYE"))
	h := s.r.CaptureHealth[0]
	h.Capture = "tap-lm-ua-1"
	s.r.CaptureHealth = append(s.r.CaptureHealth, h)
	return at
}

// Only a run whose relay began a handshake after the refusal, which ua-a had
// the time to answer and did not, and which no UA completed, holds. No other
// run fails: it is void.
func TestUnansweredJudgment(t *testing.T) {
	type dtls struct {
		ms          int
		way         string
		epoch, kind byte
	}
	const (
		toA, fromA, toB  = "relay to ua-a", "ua-a to relay", "relay to ua-b"
		toRTCP, fromRTCP = "relay to ua-a's RTCP", "ua-a's RTCP to relay"
		again            = "DTLS-SRTP negotiation for RTP channel completed!\n" + pjsuaEnd
		none             = "ua-a got no ClientHello of relay-1"
	)
	hello := dtls{530, toA, 0, 1}
	// sip drops the SIP that starts with start and goes to port 5060 of to.
	sip := func(start, to string) func(*testing.T, *srtpRun) {
		return func(t *testing.T, s *srtpRun) {
			s.pcap(t, "kamailio", slices.DeleteFunc(s.sip, func(u capture.UDP) bool {
				return u.Dst.Addr().String() == to && strings.HasPrefix(string(u.Payload), start)
			}))
		}
	}
	// file replaces the relay's capture b by edit's, or removes it for nil.
	file := func(edit func(b []byte) []byte) func(*testing.T, *srtpRun) {
		return func(t *testing.T, s *srtpRun) {
			name, _, _, _ := captureFiles(s.dir, "lm-worker-a")
			b, err := os.ReadFile(name)
			if err == nil {
				err = os.Remove(name)
			}
			if err != nil {
				t.Fatal(err)
			}
			if b = edit(b); b != nil {
				writeFile(t, name, string(b))
			}
		}
	}
	log := func(ua, end string) func(*testing.T, *srtpRun) {
		return func(t *testing.T, s *srtpRun) { s.editLog(t, ua, pjsuaEnd, end) }
	}
	for _, tc := range []struct {
		name string
		dtls []dtls
		edit func(*testing.T, *srtpRun)
		why  string // "" holds
	}{
		{"unanswered", []dtls{hello}, nil, ""},
		{"no ClientHello", nil, nil, none},
		{"a ClientHello before ua-a's refusal", []dtls{{107, toA, 0, 1}}, nil, none},
		{"a ClientHello before ua-b's refusal", []dtls{{103, toA, 0, 1}, hello}, nil, "relay-1 sent ua-a a ClientHello before ua-b's refusal"},
		{"a ClientHello for RTCP before ua-b's refusal", []dtls{{103, toRTCP, 0, 1}, hello}, nil, "relay-1 sent ua-a a ClientHello before ua-b's refusal"},
		{"a ClientHello before the re-INVITE", []dtls{{99, toA, 0, 1}, hello}, nil, ""},
		{"a round trip before the BYE", []dtls{{550, toA, 0, 1}}, nil, ""},
		{"just before the BYE", []dtls{{551, toA, 0, 1}}, nil, none},
		{"after the BYE", []dtls{{1130, toA, 0, 1}}, nil, none},
		{"a ClientHello to ua-b", []dtls{{530, toB, 0, 1}}, nil, none},
		{"a ClientHello for RTCP alone", []dtls{{530, toRTCP, 0, 1}}, nil, none},
		{"another message of the relay", []dtls{{530, toA, 0, 2}}, nil, none},
		{"not at ua-a", []dtls{hello}, func(t *testing.T, s *srtpRun) { s.pcap(t, "ua-a", s.relay[:1]) }, none},
		{"late at ua-a", []dtls{hello}, func(t *testing.T, s *srtpRun) {
			u := s.relay[len(s.relay)-1]
			u.At = u.At.Add(226 * time.Millisecond)
			s.pcap(t, "ua-a", []capture.UDP{u})
		}, none},
		{"an encrypted message of ua-a", []dtls{hello, {540, fromA, 1, 2}}, nil, ""},
		{"answered", []dtls{hello, {540, fromA, 0, 2}}, nil, "ua-a answered"},
		{"answered from another port", []dtls{hello, {540, fromRTCP, 0, 2}}, nil, "ua-a answered"},
		{"an answer that ua-a's tap alone has", []dtls{hello, {540, fromA, 0, 2}}, func(t *testing.T, s *srtpRun) {
			s.pcap(t, "relay-1", s.relay[:len(s.relay)-1])
		}, "ua-a answered"},
		{"completed by ua-a", []dtls{hello}, log("ua-a", again), "ua-a completed 3 handshakes"},
		{"completed by ua-b", []dtls{hello}, log("ua-b", again), "ua-b completed 3 handshakes"},
		{"a cut log", []dtls{hello}, log("ua-a", ""), "the pjsua.log of ua-a is cut"},
		{"a capture that lost packets", []dtls{hello}, func(_ *testing.T, s *srtpRun) { s.r.CaptureHealth[1].Drops.OK = false }, "may lack packets"},
		{"a cut capture", []dtls{hello, {1200, toB, 1, 1}}, file(func(b []byte) []byte { return b[:len(b)-5] }), "ends inside a record"},
		{"an empty capture", []dtls{hello}, file(func([]byte) []byte { return []byte{} }), "EOF"},
		{"no capture", []dtls{hello}, file(func([]byte) []byte { return nil }), "no such file"},
		{"no refusal to ua-a", []dtls{hello}, sip("SIP/2.0 500", "10.77.0.21"), "no refused re-INVITE"},
		{"no refusal of ua-b", []dtls{hello}, sip("SIP/2.0 500", "10.77.0.10"), "lacks ua-b's refusal"},
		{"no BYE", []dtls{hello}, sip("BYE", "10.77.0.10"), "or a BYE"},
		{"no answer to the call", []dtls{hello}, func(t *testing.T, s *srtpRun) { s.pcap(t, "kamailio", s.sip[:1]) }, "lacks an SDP"},
	} {
		s, legs := newDTLSRun(t, t.TempDir())
		at := s.refuse()
		ways := map[string][2]netip.AddrPort{toA: {legs.RelayForCaller, legs.Caller}, fromA: {legs.Caller, legs.RelayForCaller}, toB: {legs.RelayForCallee, legs.Callee},
			toRTCP: {rtcpOf(legs.RelayForCaller), rtcpOf(legs.Caller)}, fromRTCP: {rtcpOf(legs.Caller), rtcpOf(legs.RelayForCaller)}}
		var atUA []capture.UDP
		for _, d := range tc.dtls {
			u := handshake(at(d.ms), ways[d.way][0], ways[d.way][1], d.epoch, d.kind)
			s.relay = append(s.relay, u)
			if d.way != toB {
				atUA = append(atUA, u)
			}
		}
		s.pcap(t, "kamailio", s.sip)
		s.pcap(t, "relay-1", s.relay)
		s.pcap(t, "ua-a", atUA)
		if tc.edit != nil {
			tc.edit(t, s)
		}
		j := unansweredJudgment(s.dir, s.r)
		want := runjson.JudgmentResult("void")
		if tc.why == "" {
			want = "holds"
		}
		if j.ID != "path-handshake" || j.Result != want || !strings.Contains(fmt.Sprint(j.Reasons), tc.why) {
			t.Errorf("%s: %s %s %q, want %s for %q", tc.name, j.ID, j.Result, j.Reasons, want, tc.why)
		}
	}
}

// A formal run of NG15 passes only with path-handshake.
func TestJudgeFormalNG15(t *testing.T) {
	dir := formalDir(t, "", "{}", 0)
	s, legs := newDTLSRun(t, dir)
	at := s.refuse()
	s.pcap(t, "kamailio", s.sip)
	srtpRunJSON(t, dir, "NG15", "dtls")
	for _, want := range []runjson.VerdictValue{"INVALID", "PASS"} {
		s.pcap(t, "relay-1", s.relay)
		s.pcap(t, "ua-a", s.relay)
		relist(t, dir)
		r, err := JudgeFormal(dir, oracle.Params{}, srtpPath, srtpFiles, nil)
		if err != nil {
			t.Fatal(err)
		}
		if r.Verdict.Value != want {
			t.Errorf("verdict %+v, judgments %+v; want %s", r.Verdict, r.Judgments, want)
		}
		s.relay = append(s.relay, handshake(at(530), legs.RelayForCaller, legs.Caller, 0, 1))
	}
}

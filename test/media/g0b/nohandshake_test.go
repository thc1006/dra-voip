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
// gets at 110 ms, and the BYE at 1000 ms, on the clock it returns.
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

// A run with any handshake message between the relay and a UA from the
// re-INVITE to the BYE fails, as does one in which a UA completed another
// handshake. What its captures or logs cannot show voids it.
func TestNoHandshakeJudgment(t *testing.T) {
	type dtls struct {
		ms          int
		way         string
		epoch, kind byte
	}
	const (
		toA, fromA, toB, fromB = "relay to ua-a", "ua-a to relay", "relay to ua-b", "ua-b to relay"
		toRTCP                 = "relay to ua-a's RTCP"
		again                  = "DTLS-SRTP negotiation for RTP channel completed!\n" + pjsuaEnd
	)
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
		want runjson.JudgmentResult
		why  string
	}{
		{"none", nil, nil, "holds", ""},
		{"before the re-INVITE", []dtls{{99, toA, 0, 1}}, nil, "holds", ""},
		{"after the BYE", []dtls{{1001, toA, 0, 1}}, nil, "holds", ""},
		{"an encrypted message", []dtls{{530, toA, 1, 1}}, nil, "holds", ""},
		{"before the refusal", []dtls{{103, toA, 0, 1}}, nil, "fail", "3ms after the re-INVITE"},
		{"to ua-a", []dtls{{530, toA, 0, 1}}, nil, "fail", "a handshake message of type 1, 430ms after the re-INVITE"},
		{"to ua-a for RTCP", []dtls{{530, toRTCP, 0, 1}}, nil, "fail", "of type 1"},
		{"to ua-b", []dtls{{530, toB, 0, 2}}, nil, "fail", "of type 2"},
		{"of ua-a", []dtls{{530, fromA, 0, 1}}, nil, "fail", "of type 1"},
		{"of ua-b", []dtls{{530, fromB, 0, 1}}, nil, "fail", "of type 1"},
		{"completed by ua-a", nil, log("ua-a", again), "fail", "ua-a completed 3 handshakes"},
		{"completed by ua-b", nil, log("ua-b", again), "fail", "ua-b completed 3 handshakes"},
		{"a cut log", nil, log("ua-a", ""), "void", "the pjsua.log of ua-a is cut"},
		{"a capture that lost packets", nil, func(_ *testing.T, s *srtpRun) { s.r.CaptureHealth[1].Drops.OK = false }, "void", "may lack packets"},
		{"a cut capture", nil, file(func(b []byte) []byte { return b[:len(b)-5] }), "void", "ends inside a record"},
		{"an empty capture", nil, file(func([]byte) []byte { return []byte{} }), "void", "EOF"},
		{"no capture", nil, file(func([]byte) []byte { return nil }), "void", "no such file"},
		{"no refusal to ua-a", nil, sip("SIP/2.0 500", "10.77.0.21"), "void", "no refused re-INVITE"},
		{"no BYE", nil, sip("BYE", "10.77.0.10"), "void", "lacks a BYE"},
		{"no answer to the call", nil, func(t *testing.T, s *srtpRun) { s.pcap(t, "kamailio", s.sip[:1]) }, "void", "lacks an SDP"},
	} {
		s, legs := newDTLSRun(t, t.TempDir())
		at := s.refuse()
		ways := map[string][2]netip.AddrPort{toA: {legs.RelayForCaller, legs.Caller}, fromA: {legs.Caller, legs.RelayForCaller}, toB: {legs.RelayForCallee, legs.Callee},
			fromB: {legs.Callee, legs.RelayForCallee}, toRTCP: {rtcpOf(legs.RelayForCaller), rtcpOf(legs.Caller)}}
		for _, d := range tc.dtls {
			s.relay = append(s.relay, handshake(at(d.ms), ways[d.way][0], ways[d.way][1], d.epoch, d.kind))
		}
		s.pcap(t, "kamailio", s.sip)
		s.pcap(t, "relay-1", s.relay)
		if tc.edit != nil {
			tc.edit(t, s)
		}
		if j := noHandshakeJudgment(s.dir, s.r); j.ID != "path-no-handshake" || j.Result != tc.want || !strings.Contains(fmt.Sprint(j.Reasons), tc.why) {
			t.Errorf("%s: %s %s %q, want %s for %q", tc.name, j.ID, j.Result, j.Reasons, tc.want, tc.why)
		}
	}
}

// A formal run of NG15 passes only with path-no-handshake.
func TestJudgeFormalNG15(t *testing.T) {
	dir := formalDir(t, "", "{}", 0)
	s, legs := newDTLSRun(t, dir)
	at := s.refuse()
	s.pcap(t, "kamailio", s.sip)
	srtpRunJSON(t, dir, "NG15", "dtls")
	for _, want := range []runjson.VerdictValue{"PASS", "FAIL"} {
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

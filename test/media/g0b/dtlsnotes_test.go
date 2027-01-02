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
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
)

const (
	reINVITE   = "INVITE sip:ua-b@10.77.0.22:5060 SIP/2.0"
	refused500 = "SIP/2.0 500 SDP negotiation failed"
)

func sipMsg(at time.Time, src, dst netip.AddrPort, start, cseq string) capture.UDP {
	return capture.UDP{At: at, Src: src, Dst: dst, Payload: []byte(start + "\r\nCall-ID: c\r\nCSeq: " + cseq +
		"\r\nFrom: <sip:ua-a@10.77.0.10>;tag=a\r\nTo: <sip:ua-b@10.77.0.10>;tag=b\r\nContent-Length: 0\r\n\r\n")}
}

// handshake is a DTLS handshake datagram of kind.
func handshake(at time.Time, src, dst netip.AddrPort, epoch, kind byte) capture.UDP {
	return capture.UDP{At: at, Src: src, Dst: dst, Payload: []byte{22, 254, 253, 0, epoch, 0, 0, 0, 0, 0, 0, 0, 1, kind}}
}

// The notes have the DTLS from the re-INVITE on, not the setup's, other
// hosts' or an NG request to the gate, and the longest gap in the RTP each
// way up to the BYE, or without one to the end of the capture. A call
// without a refusal has none.
func TestDTLSNotes(t *testing.T) {
	s, legs := newDTLSRun(t, t.TempDir())
	s.pcap(t, "relay-1", s.relay)
	if notes, err := DTLSNotes(s.dir, s.r); err == nil {
		t.Errorf("without a refusal: %q, want an error", notes)
	}
	t0 := s.sip[len(s.sip)-1].At
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	ua, kam := s.sip[0].Src, s.sip[0].Dst
	ub := netip.AddrPortFrom(legs.Callee.Addr(), ua.Port())
	s.sip = append(s.sip, sipMsg(at(100), ua, kam, reINVITE, "99999 INVITE"), sipMsg(at(105), ub, kam, refused500, "99999 INVITE"),
		sipMsg(at(110), kam, ua, refused500, "99999 INVITE"), sipMsg(at(120), ub, kam, refused500, "99999 INVITE"))
	bye := sipMsg(at(1000), ua, kam, "BYE sip:ua-b@10.77.0.22:5060 SIP/2.0", "100000 BYE")
	rtp := func(src, dst netip.AddrPort, ms ...int) {
		for _, ms := range ms {
			u := s.pkt(t, src, dst, 9)
			u.At = at(ms)
			s.relay = append(s.relay, u)
		}
	}
	dtls := func(ms int, src, dst netip.AddrPort, epoch byte) {
		s.relay = append(s.relay, handshake(at(ms), src, dst, epoch, 1))
	}
	rtp(legs.Caller, legs.RelayForCaller, 20)
	rtp(legs.RelayForCaller, legs.Caller, 80, 130)
	rtp(legs.Callee, legs.RelayForCallee, 90, 400, 700, 990, 1400)
	dtls(530, legs.RelayForCaller, legs.Caller, 0)
	dtls(600, legs.Caller, legs.RelayForCaller, 1)
	dtls(610, legs.Callee, legs.Caller, 0)
	s.relay = append(s.relay, capture.UDP{At: at(620), Src: kam, Dst: netip.AddrPortFrom(legs.RelayForCaller.Addr(), 25001),
		Payload: []byte("2071_5 d7:command4:pinge")})
	slices.SortStableFunc(s.relay, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
	s.pcap(t, "relay-1", s.relay)
	if err := os.Remove(filepath.Join(s.dir, "ua-b", "out", "pjsua.log")); err != nil {
		t.Fatal(err)
	}
	way := func(src, dst netip.AddrPort) string { return src.String() + " to " + dst.String() + ": " }
	for _, tc := range []struct {
		name             string
		sip              []capture.UDP
		toCaller, callee string
	}{
		{"to the BYE", append(slices.Clone(s.sip), bye), "870ms", "310ms"},
		{"to the capture's end", s.sip, "1.27s", "410ms"},
	} {
		s.pcap(t, "kamailio", tc.sip)
		notes, err := DTLSNotes(s.dir, s.r)
		want := []string{
			"420ms after the refusal, " + way(legs.RelayForCaller, legs.Caller) + "DTLS content type 22, epoch 0, handshake type 1",
			"490ms after the refusal, " + way(legs.Caller, legs.RelayForCaller) + "DTLS content type 22, epoch 1",
			way(legs.Caller, legs.RelayForCaller) + "no RTP from the re-INVITE on",
			way(legs.RelayForCaller, legs.Caller) + "longest gap in the RTP " + tc.toCaller,
			way(legs.Callee, legs.RelayForCallee) + "longest gap in the RTP " + tc.callee,
			way(legs.RelayForCallee, legs.Callee) + "no RTP from the re-INVITE on",
			"ua-a logged 2 completed handshakes, 2 of them RTP's and RTCP's at the setup",
			"ua-b: handshakes not counted: open ./ua-b/out/pjsua.log: no such file or directory",
		}
		if err != nil || !slices.Equal(notes, want) {
			t.Errorf("%s: notes %q, %v; want %q", tc.name, notes, err, want)
		}
	}
}

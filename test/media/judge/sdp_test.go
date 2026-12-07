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

package judge_test

import (
	"fmt"
	"net/netip"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var (
	call  = judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	back  = judge.Direction{CallID: "c1", From: "ua-b", To: "ua-a"}
	relay = topology.Relay{Host: topology.Host{Name: "relay-1", IP: netip.MustParseAddr("10.77.10.11")}, MediaMin: 20000, MediaMax: 20255}
)

// sdp parses an audio SDP at addr and port, with rtcp as the value of
// a=rtcp, or none if empty.
func sdp(t *testing.T, addr string, port int, rtcp string) sipmsg.SDP {
	t.Helper()
	b := fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %s\r\ns=-\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\n", addr, addr, port)
	if rtcp != "" {
		b += "a=rtcp:" + rtcp + "\r\n"
	}
	s, err := sipmsg.ParseSDP([]byte(b))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// sdps are the four SDPs of a call through relay-1 as pjsua and
// rtpengine write them.
func sdps(t *testing.T) judge.CallSDPs {
	return judge.CallSDPs{
		Evidence:    "capture/bridge.pcap",
		Offer:       judge.SDPMsg{SDP: sdp(t, "10.77.10.21", 4000, "4001 IN IP4 10.77.10.21"), At: sec(0)},
		RelayOffer:  judge.SDPMsg{SDP: sdp(t, "10.77.10.11", 20170, "20171"), At: sec(0.01)},
		Answer:      judge.SDPMsg{SDP: sdp(t, "10.77.10.22", 4000, "4001 IN IP4 10.77.10.22"), At: sec(0.5)},
		RelayAnswer: judge.SDPMsg{SDP: sdp(t, "10.77.10.11", 20144, "20145"), At: sec(0.51)},
	}
}

func ap(s string) netip.AddrPort { return netip.MustParseAddrPort(s) }

func TestSDPLegs(t *testing.T) {
	legs, js := judge.JudgeSDP(call, sdps(t), relay)
	want := judge.Legs{
		Caller:         judge.Endpoint{RTP: ap("10.77.10.21:4000"), RTCP: ap("10.77.10.21:4001")},
		Callee:         judge.Endpoint{RTP: ap("10.77.10.22:4000"), RTCP: ap("10.77.10.22:4001")},
		RelayForCaller: judge.Endpoint{RTP: ap("10.77.10.11:20144"), RTCP: ap("10.77.10.11:20145")},
		RelayForCallee: judge.Endpoint{RTP: ap("10.77.10.11:20170"), RTCP: ap("10.77.10.11:20171")},
	}
	if legs != want {
		t.Errorf("legs %+v, want %+v", legs, want)
	}
	if len(js) != 2 {
		t.Fatalf("judgments %+v, want two sdp", js)
	}
	for i, w := range []struct {
		d  judge.Direction
		at float64
	}{{call, 0.51}, {back, 0.01}} {
		j := js[i]
		if j.Kind != judge.SDP || j.Result != judge.Holds || j.Direction != w.d || j.Evidence[0] != "capture/bridge.pcap" || !j.EvidenceFrom.Equal(sec(w.at)) {
			t.Errorf("judgment %d %+v, want sdp of %v holds at %v s", i, j, w.d, w.at)
		}
	}
}

// The RTCP port comes from a=rtcp, not the RTP port plus one, and an
// address in a=rtcp wins over c=.
func TestSDPRTCPAttr(t *testing.T) {
	s := sdps(t)
	s.RelayAnswer.SDP = sdp(t, "10.77.10.11", 20000, "20005")
	s.Answer.SDP = sdp(t, "10.77.10.22", 4000, "4001 IN IP4 10.77.10.99")
	legs, _ := judge.JudgeSDP(call, s, relay)
	if got := legs.RelayForCaller.RTCP; got != ap("10.77.10.11:20005") {
		t.Errorf("RTCP endpoint %v, want 10.77.10.11:20005", got)
	}
	if got := legs.Callee.RTCP; got != ap("10.77.10.99:4001") {
		t.Errorf("RTCP endpoint %v, want 10.77.10.99:4001", got)
	}
}

// Without a=rtcp a leg has no RTCP endpoint, and the RTCP of the direction
// it carries is void.
func TestSDPNoRTCPAttr(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*judge.CallSDPs)
		leg  func(judge.Legs) judge.Endpoint
		d    judge.Direction
		at   float64
	}{
		{"offer", func(s *judge.CallSDPs) { s.Offer.SDP = sdp(t, "10.77.10.21", 4000, "") }, func(l judge.Legs) judge.Endpoint { return l.Caller }, back, 0},
		{"offer to the callee", func(s *judge.CallSDPs) { s.RelayOffer.SDP = sdp(t, "10.77.10.11", 20170, "") }, func(l judge.Legs) judge.Endpoint { return l.RelayForCallee }, back, 0.01},
		{"answer", func(s *judge.CallSDPs) { s.Answer.SDP = sdp(t, "10.77.10.22", 4000, "") }, func(l judge.Legs) judge.Endpoint { return l.Callee }, call, 0.5},
		{"answer to the caller", func(s *judge.CallSDPs) { s.RelayAnswer.SDP = sdp(t, "10.77.10.11", 20144, "") }, func(l judge.Legs) judge.Endpoint { return l.RelayForCaller }, call, 0.51},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sdps(t)
			tc.edit(&s)
			legs, js := judge.JudgeSDP(call, s, relay)
			if ep := tc.leg(legs); ep.RTCP.IsValid() {
				t.Errorf("RTCP endpoint %v, want none", ep.RTCP)
			}
			if len(js) != 3 || js[0].Result != judge.Holds || js[1].Result != judge.Holds {
				t.Fatalf("judgments %+v, want two sdp that hold and one rtcp", js)
			}
			if j := js[2]; j.Kind != judge.RTCP || j.Result != judge.Void || j.Direction != tc.d ||
				judge.KeyOf(j.Reasons[0]) != judge.ObservationRTCPAttr || !j.EvidenceFrom.Equal(sec(tc.at)) {
				t.Errorf("judgment %+v, want void rtcp of %v for rtcp-attr at %v s", j, tc.d, tc.at)
			}
		})
	}
}

// The UAs' own SDPs name their own addresses; they are not judged
// against the relay.
func TestSDPUASide(t *testing.T) {
	s := sdps(t)
	s.Offer.SDP = sdp(t, "10.77.10.21", 30000, "30001")
	s.Answer.SDP = sdp(t, "10.77.10.22", 1, "2")
	if _, js := judge.JudgeSDP(call, s, relay); len(js) != 2 || js[0].Result != judge.Holds || js[1].Result != judge.Holds {
		t.Errorf("judgments %+v, want two sdp that hold", js)
	}
}

// A bad answer to the caller fails the caller's direction, and a bad
// offer to the callee the callee's.
func TestSDPRelay(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(*judge.CallSDPs)
		fails []judge.Direction
	}{
		{"lowest port", func(s *judge.CallSDPs) { s.RelayOffer.SDP = sdp(t, "10.77.10.11", 20000, "20001") }, nil},
		{"highest port", func(s *judge.CallSDPs) { s.RelayAnswer.SDP = sdp(t, "10.77.10.11", 20255, "20001") }, nil},
		{"port below", func(s *judge.CallSDPs) { s.RelayOffer.SDP = sdp(t, "10.77.10.11", 19999, "20001") }, []judge.Direction{back}},
		{"port above", func(s *judge.CallSDPs) { s.RelayAnswer.SDP = sdp(t, "10.77.10.11", 20256, "20001") }, []judge.Direction{call}},
		{"another address", func(s *judge.CallSDPs) { s.RelayAnswer.SDP = sdp(t, "10.77.10.12", 20144, "20145") }, []judge.Direction{call}},
		// Self-test 1: no relay, the UAs get each other's SDP.
		{"no relay", func(s *judge.CallSDPs) { s.RelayOffer, s.RelayAnswer = s.Offer, s.Answer }, []judge.Direction{call, back}},
		{"no audio", func(s *judge.CallSDPs) { s.RelayOffer.Audio = nil }, []judge.Direction{back}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sdps(t)
			tc.edit(&s)
			_, js := judge.JudgeSDP(call, s, relay)
			var got []judge.Direction
			for _, j := range js[:2] {
				if j.Result == judge.Fail && judge.KeyOf(j.Reasons[0]) == "content/sdp" {
					got = append(got, j.Direction)
				}
			}
			if !slices.Equal(got, tc.fails) {
				t.Errorf("sdp fails of %v, want %v", got, tc.fails)
			}
		})
	}
}

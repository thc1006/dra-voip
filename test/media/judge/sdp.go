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

package judge

import (
	"fmt"
	"net/netip"
	"time"

	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// SDPMsg is a session description and when the SIP trace saw it.
type SDPMsg struct {
	sipmsg.SDP
	At time.Time
}

// CallSDPs are the four SDPs of a call: the caller's offer and the
// callee's answer, and the offer the callee got and the answer the caller
// got, which the relay rewrote. Evidence is the SIP trace's ID.
type CallSDPs struct {
	Offer, RelayOffer, RelayAnswer, Answer SDPMsg
	Evidence                               string
}

// Endpoint is where a leg's RTP and RTCP go; RTCP is invalid without a=rtcp.
type Endpoint struct{ RTP, RTCP netip.AddrPort }

// Legs are the endpoints of a call's four legs: each UA's own, from its
// SDP, and the relay's for each UA, from the SDP the relay rewrote for it.
type Legs struct {
	Caller, Callee, RelayForCaller, RelayForCallee Endpoint
}

// JudgeSDP returns the legs of the call d, caller to callee, and an sdp
// judgment for each direction: it fails unless the SDP the relay rewrote
// for the direction's sender names one of r's media ports. The UAs' own
// SDPs are not judged. A leg whose SDP has no a=rtcp adds a void rtcp
// judgment of the direction the leg carries.
func JudgeSDP(d Direction, s CallSDPs, r topology.Relay) (Legs, []Judgment) {
	back := Direction{CallID: d.CallID, From: d.To, To: d.From}
	legs := Legs{
		Caller:         endpoint(s.Offer.SDP),
		Callee:         endpoint(s.Answer.SDP),
		RelayForCaller: endpoint(s.RelayAnswer.SDP),
		RelayForCallee: endpoint(s.RelayOffer.SDP),
	}
	out := []Judgment{
		viaRelay(d, "answer to the caller", s.RelayAnswer, r, s.Evidence),
		viaRelay(back, "offer to the callee", s.RelayOffer, r, s.Evidence),
	}
	for _, l := range []struct {
		what string
		ep   Endpoint
		d    Direction
		msg  SDPMsg
	}{
		{"caller to relay", legs.RelayForCaller, d, s.RelayAnswer},
		{"relay to callee", legs.Callee, d, s.Answer},
		{"callee to relay", legs.RelayForCallee, back, s.RelayOffer},
		{"relay to caller", legs.Caller, back, s.Offer},
	} {
		if !l.ep.RTCP.IsValid() {
			out = append(out, Judgment{Direction: l.d, Kind: RTCP, Result: Void,
				Reasons:  []string{ObservationRTCPAttr.Reason("the SDP of the leg " + l.what + " has no a=rtcp")},
				Evidence: []string{s.Evidence}, EvidenceFrom: l.msg.At, EvidenceTo: l.msg.At})
		}
	}
	return legs, out
}

// endpoint returns where s asks for RTP and RTCP.
func endpoint(s sipmsg.SDP) Endpoint {
	if s.Audio == nil {
		return Endpoint{}
	}
	e := Endpoint{RTP: netip.AddrPortFrom(s.ConnAddr, s.Audio.Port)}
	if s.Audio.RTCPPort != 0 {
		a := s.ConnAddr
		if s.Audio.RTCPAddr.IsValid() {
			a = s.Audio.RTCPAddr
		}
		e.RTCP = netip.AddrPortFrom(a, s.Audio.RTCPPort)
	}
	return e
}

// viaRelay judges m, the SDP the relay rewrote for the sender of d.
func viaRelay(d Direction, what string, m SDPMsg, r topology.Relay, evidence string) Judgment {
	j := Judgment{Direction: d, Kind: SDP, Result: Holds, Evidence: []string{evidence}, EvidenceFrom: m.At, EvidenceTo: m.At}
	switch {
	case m.Audio == nil:
		j.Result, j.Reasons = Fail, []string{Content(SDP).Reason("the " + what + " has no audio stream")}
	case !r.InMedia(netip.AddrPortFrom(m.ConnAddr, m.Audio.Port)):
		j.Result, j.Reasons = Fail, []string{Content(SDP).Reason(fmt.Sprintf("the %s has %v:%d, not a media port of %s",
			what, m.ConnAddr, m.Audio.Port, r.Name))}
	}
	return j
}

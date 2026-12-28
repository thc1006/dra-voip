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
	"fmt"
	"net/netip"
	"slices"

	"github.com/gopacket/gopacket/layers"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// directionLoss returns the RTP loss of both directions of call callID, c,
// in a capture of the G0a bridge, by the 5-tuples legs from its SDP. The
// bridge is the only capture point, so only the loss across the relay, end
// to end, can be estimated. A forced transcoding relay rewrites RTP, which
// leaves that unestimable too; self-test 5's plan judges it. A capture of
// another link type than the bridge's is refused.
func directionLoss(udps []capture.UDP, st capture.Stats, legs Legs, callID string, c Call) ([]runjson.Direction, error) {
	// Another type means another capture point, such as -i any, whose
	// copies of a packet the groups would have to tell apart.
	if want := layers.LinkTypeEthernet.String(); st.LinkType != want {
		return nil, fmt.Errorf("capture of link type %q, want %q from the bridge", st.LinkType, want)
	}
	groups, _ := rtp.Group("bridge", udps)
	var out []runjson.Direction
	for _, d := range []struct {
		from, to                     string
		src, toRelay, fromRelay, dst netip.AddrPort
	}{
		{c.Caller, c.Callee, legs.Caller, legs.RelayForCaller, legs.RelayForCallee, legs.Callee},
		{c.Callee, c.Caller, legs.Callee, legs.RelayForCallee, legs.RelayForCaller, legs.Caller},
	} {
		up, down := peerLeg(groups, d.src, d.toRelay), peerLeg(groups, d.fromRelay, d.dst)
		l := rtp.Direction(rtp.Hop{Near: up, Far: up}, rtp.Hop{Near: down, Far: down}, rtp.G0)
		out = append(out, runjson.Direction{CallID: callID, From: runjson.Name(d.from), To: runjson.Name(d.to),
			Loss: runjson.DirectionLoss{SenderToRelay: lossResult(l.SenderToRelay), RelayToReceiver: lossResult(l.RelayToReceiver),
				EndToEnd: lossResult(l.EndToEnd)},
			OtherSSRCs: otherSSRCs(groups, map[runjson.Leg]*rtp.Leg{"senderToRelay": up, "relayToReceiver": down})})
	}
	return out, nil
}

// otherSSRCs counts the packets on each leg's 5-tuple of SSRCs other
// than the leg's own, which the loss counts leave out.
func otherSSRCs(groups []rtp.Leg, legs map[runjson.Leg]*rtp.Leg) []runjson.OtherSSRC {
	var out []runjson.OtherSSRC
	for _, g := range groups {
		for _, name := range []runjson.Leg{"senderToRelay", "relayToReceiver"} {
			l := legs[name]
			if g.Key.Src != l.Key.Src || g.Key.Dst != l.Key.Dst || g.Key.SSRC == l.Key.SSRC {
				continue
			}
			i := slices.IndexFunc(out, func(o runjson.OtherSSRC) bool { return o.SSRC == g.Key.SSRC })
			if i < 0 {
				i, out = len(out), append(out, runjson.OtherSSRC{SSRC: g.Key.SSRC})
			}
			out[i].Packets += len(g.Packets)
			if !slices.Contains(out[i].Legs, name) {
				out[i].Legs = append(out[i].Legs, name)
			}
		}
	}
	return out
}

// peerLeg returns the leg from src to dst with the SSRC of its first
// packet, the one pjsua takes for its peer, or a leg without packets.
func peerLeg(groups []rtp.Leg, src, dst netip.AddrPort) *rtp.Leg {
	for i, g := range groups {
		if g.Key.Src == src && g.Key.Dst == dst {
			return &groups[i]
		}
	}
	return &rtp.Leg{Key: rtp.Key{CapturePoint: "bridge", IfIndex: -1, CaptureInterface: -1, Src: src, Dst: dst}}
}

// SIPCall returns the Call-ID of call c and the RTP addresses from its SDP,
// and whether the capture had all four. They are the same whatever relay is
// in the caller's set.
func SIPCall(udps []capture.UDP, t topology.Topology, c Call) (string, Legs, bool) {
	caller, _, err := c.check(t)
	if err != nil {
		return "", Legs{}, false
	}
	invite := callerInvite(udps, netip.AddrPortFrom(caller.IP, t.SIPPort), netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort))
	if invite == nil {
		return "", Legs{}, false
	}
	legs, _ := CheckSIP(udps, t.WithAnyRelay([]string{c.Caller}), c)
	ok := legs.Caller.IsValid() && legs.Callee.IsValid() && legs.RelayForCaller.IsValid() && legs.RelayForCallee.IsValid()
	return invite.m.CallID, legs, ok
}

// lossResult is r in run.json: with no sides if unestimable, and no sender
// if only the receiver was captured.
func lossResult(r rtp.Result) runjson.LossResult {
	l := runjson.LossResult{Unestimable: r.Unestimable, Lost: r.Lost, Denominator: r.Denominator, Extra: r.Extra,
		Segments: r.Segments, ReceiverOnly: r.ReceiverOnly, Gap: r.Gap}
	if r.Unestimable != "" {
		return l
	}
	recv := runjson.Side(r.Receiver)
	l.Receiver = &recv
	if !r.ReceiverOnly {
		send := runjson.Side(r.Sender)
		l.Sender = &send
	}
	return l
}

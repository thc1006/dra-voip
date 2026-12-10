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
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

// RTCPSeen judges the call's RTCP datagrams rtcp that capture point point
// saw, beside the RTP legs it saw. Each must not share a negotiated RTP
// 5-tuple; must go between the RTCP endpoints of one leg; must pass the
// header checks of RFC 3550 appendix A.2; and must start with the SSRC of
// RTP on the same leg at this point, unless there is none or the leg is
// not known. Each broken rule fails under its own key; RTCP muxed on RTP
// is not also counted as sent to a wrong endpoint. A failure's evidence
// runs from the first datagram that broke a rule to the last.
func RTCPSeen(d Direction, l Legs, rtcp []capture.UDP, legs []rtp.Leg, point string) Judgment {
	j := Judgment{Direction: d, Kind: RTCP, Result: Holds, Evidence: []string{point}}
	rtpPairs := [][2]netip.AddrPort{
		{l.Caller.RTP, l.RelayForCaller.RTP}, {l.RelayForCaller.RTP, l.Caller.RTP},
		{l.Callee.RTP, l.RelayForCallee.RTP}, {l.RelayForCallee.RTP, l.Callee.RTP},
	}
	rtcpPairs := [][2]netip.AddrPort{
		{l.Caller.RTCP, l.RelayForCaller.RTCP}, {l.RelayForCaller.RTCP, l.Caller.RTCP},
		{l.Callee.RTCP, l.RelayForCallee.RTCP}, {l.RelayForCallee.RTCP, l.Callee.RTCP},
	}
	bad := map[Key][]capture.UDP{}
	for _, u := range rtcp {
		pair := [2]netip.AddrPort{u.Src, u.Dst}
		leg := slices.Index(rtcpPairs, pair)
		switch {
		case slices.Contains(rtpPairs, pair):
			bad[ContentRTCPMux] = append(bad[ContentRTCPMux], u)
		case leg < 0:
			bad[ContentRTCPEndpoint] = append(bad[ContentRTCPEndpoint], u)
		}
		if !headerOK(u.Payload) {
			bad[ContentRTCPHeader] = append(bad[ContentRTCPHeader], u)
			continue
		}
		if leg < 0 {
			continue
		}
		ssrcs := rtpSSRCs(legs, point, rtpPairs[leg])
		if len(ssrcs) > 0 && !slices.Contains(ssrcs, binary.BigEndian.Uint32(u.Payload[4:8])) {
			bad[ContentRTCPSSRC] = append(bad[ContentRTCPSSRC], u)
		}
	}
	for _, k := range []Key{ContentRTCPMux, ContentRTCPEndpoint, ContentRTCPHeader, ContentRTCPSSRC} {
		us := bad[k]
		if us == nil {
			continue
		}
		j.Result = Fail
		j.Reasons = append(j.Reasons, k.Reason(fmt.Sprintf("%d datagrams, first %v to %v at %s",
			len(us), us[0].Src, us[0].Dst, us[0].At.Format("15:04:05.000"))))
		if j.EvidenceFrom.IsZero() || us[0].At.Before(j.EvidenceFrom) {
			j.EvidenceFrom = us[0].At
		}
		if last := us[len(us)-1].At; last.After(j.EvidenceTo) {
			j.EvidenceTo = last
		}
	}
	return j
}

// headerOK applies the header checks of RFC 3550 appendix A.2 to a
// compound: the first packet is version 2, without padding, an SR or an
// RR with its sender's SSRC; every packet is version 2; and the packets'
// lengths add up to the payload.
func headerOK(b []byte) bool {
	if len(b) < 8 || b[0]&0x20 != 0 || b[1] != 200 && b[1] != 201 {
		return false
	}
	off := 0
	for off+4 <= len(b) {
		if b[off]>>6 != 2 {
			return false
		}
		off += (int(binary.BigEndian.Uint16(b[off+2:off+4])) + 1) * 4
	}
	return off == len(b)
}

// rtpSSRCs returns the SSRCs of the RTP point saw from pair[0] to pair[1].
func rtpSSRCs(legs []rtp.Leg, point string, pair [2]netip.AddrPort) []uint32 {
	var out []uint32
	for _, l := range legs {
		if l.Key.CapturePoint == point && l.Key.Src == pair[0] && l.Key.Dst == pair[1] {
			out = append(out, l.Key.SSRC)
		}
	}
	return out
}

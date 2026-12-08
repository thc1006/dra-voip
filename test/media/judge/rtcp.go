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
	"net/netip"

	"github.com/thc1006/dra-voip/test/media/capture"
)

// RTCPDatagrams returns the datagrams of udps that are the call's RTCP:
// those sent to or from one of the call's negotiated RTCP endpoints, and
// those between two of its parties whose second byte is 192 to 223, an
// RTCP packet type and never a PCMU RTP byte (RFC 5761 section 4). A
// party here is a UA of the call or the relay's address for it, at any
// port, so RTCP sent to a wrong port or muxed with RTP is taken.
func RTCPDatagrams(l Legs, udps []capture.UDP) []capture.UDP {
	var out []capture.UDP
	for _, u := range udps {
		switch {
		case l.rtcpEndpoint(u.Src) || l.rtcpEndpoint(u.Dst):
			out = append(out, u)
		case l.near(u.Src.Addr()) && l.near(u.Dst.Addr()) && len(u.Payload) > 1 && u.Payload[1] >= 192 && u.Payload[1] <= 223:
			out = append(out, u)
		}
	}
	return out
}

func (l Legs) rtcpEndpoint(a netip.AddrPort) bool {
	return a.IsValid() && (a == l.Caller.RTCP || a == l.Callee.RTCP || a == l.RelayForCaller.RTCP || a == l.RelayForCallee.RTCP)
}

// near reports whether a is a UA of the call or the relay's address for
// it.
func (l Legs) near(a netip.Addr) bool {
	return l.ua(a) || a == l.RelayForCaller.RTP.Addr() || a == l.RelayForCallee.RTP.Addr()
}

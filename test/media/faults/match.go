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

// Package faults builds the faults G3 injects on the lab bridge: the
// drop of one SIP message with its retransmits, and the hold of a UA's
// RTP and RTCP.
package faults

import (
	"errors"
	"fmt"
	"net/netip"

	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// SIPMatch selects the SIP datagrams that the VM on tap sends to dst and
// whose payload starts with start: "BYE " selects a BYE to dst and each
// of its retransmits, which carry the same bytes, and "SIP/2.0 200 " each
// 200 response. One nft register holds at most 16 bytes of start.
func SIPMatch(tap string, dst netip.AddrPort, start string) (string, error) {
	if len(start) == 0 || len(start) > 16 {
		return "", fmt.Errorf("start %q is not 1 to 16 bytes", start)
	}
	return fmt.Sprintf(`iifname %q ip daddr %s udp dport %d @th,64,%d 0x%x`, tap, dst.Addr(), dst.Port(), 8*len(start), start), nil
}

// MediaMatch selects the RTP and RTCP that the UA on tap sends for the
// audio stream of its SDP s: from s's address, and from its RTP port and
// its RTCP port, a=rtcp's or the next one (RFC 3605), which must follow.
func MediaMatch(tap string, s sipmsg.SDP) (string, error) {
	if s.Audio == nil {
		return "", errors.New("the SDP has no audio stream")
	}
	rtp, rtcp := int(s.Audio.Port), int(s.Audio.Port)+1
	if s.Audio.RTCPPort != 0 {
		rtcp = int(s.Audio.RTCPPort)
	}
	if rtp == 0 || rtcp != rtp+1 || rtcp > 65535 || s.Audio.RTCPAddr.IsValid() && s.Audio.RTCPAddr != s.ConnAddr {
		return "", fmt.Errorf("RTCP at %v:%d does not follow RTP at %v:%d", s.Audio.RTCPAddr, rtcp, s.ConnAddr, rtp)
	}
	return fmt.Sprintf(`iifname %q ip saddr %s udp sport %d-%d`, tap, s.ConnAddr, rtp, rtcp), nil
}

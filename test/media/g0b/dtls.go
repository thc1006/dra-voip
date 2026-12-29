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
	"errors"
	"net/netip"
	"regexp"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

var fingerprintLine = regexp.MustCompile(`(?im)^a=fingerprint:(.*?)\r?$`)

// dtls checks that the relay ended DTLS-SRTP with each UA: every SDP of the
// call has one fingerprint and no SDES key, and the relay sends on neither
// UA's fingerprint.
func (s *srtpCheck) dtls() {
	// Where the capture lacks an SDP, the others are still judged.
	_, relay, sip, legs, _ := s.call()
	prints := fingerprints(sip)
	for _, at := range []netip.AddrPort{legs.Caller, legs.RelayForCaller, legs.Callee, legs.RelayForCallee} {
		if at.IsValid() && prints[at] == "" {
			s.fail("the SDP of %v is not of DTLS-SRTP with one fingerprint", at)
		}
	}
	for _, p := range [][2]netip.AddrPort{{legs.Caller, legs.RelayForCallee}, {legs.Callee, legs.RelayForCaller}} {
		if fp := prints[p[0]]; fp != "" && fp == prints[p[1]] {
			s.fail("%s gave the other side the fingerprint of %v", relay.Name, p[0])
		}
	}
	s.void(errors.New("the RTP of the legs is not judged"))
}

// fingerprints returns, by their audio address, the fingerprint of the SDPs
// in udps for DTLS-SRTP, and "" where one of an address has not just one,
// has an SDES key or differs from the one before.
func fingerprints(udps []capture.UDP) map[netip.AddrPort]string {
	out := map[netip.AddrPort]string{}
	for _, u := range udps {
		m, err := sipmsg.Parse(u.Payload)
		if err != nil {
			continue
		}
		sdp, err := sipmsg.ParseSDP(m.Body)
		if err != nil || sdp.Audio == nil {
			continue
		}
		fp := ""
		if l := fingerprintLine.FindAllSubmatch(m.Body, -1); len(l) == 1 && sdp.Audio.Proto == "UDP/TLS/RTP/SAVP" && !bytes.Contains(m.Body, []byte("a=crypto:")) {
			fp = string(bytes.ToLower(l[0][1]))
		}
		at := netip.AddrPortFrom(sdp.ConnAddr, sdp.Audio.Port)
		if had, ok := out[at]; ok && had != fp {
			fp = ""
		}
		out[at] = fp
	}
	return out
}

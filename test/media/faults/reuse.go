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

package faults

import (
	"net/netip"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// PortUse is a relay media port that an SDP of call CallID gave, first
// captured at At: the RTP port of an SDP whose address is a relay's.
type PortUse struct {
	CallID string         `json:"callID"`
	Port   netip.AddrPort `json:"port"`
	At     time.Time      `json:"at"`
}

// RelayPorts returns, in capture order, the first use of each relay media
// port by each call in sip, the SIP datagrams of a capture. relays are the
// relays' media addresses. A datagram that is not SIP with an audio SDP is
// skipped.
func RelayPorts(sip []capture.UDP, relays []netip.Addr) []PortUse {
	var uses []PortUse
	for _, u := range sip {
		m, err := sipmsg.Parse(u.Payload)
		if err != nil {
			continue
		}
		s, err := g0a.AudioSDP(m)
		if err != nil || !slices.Contains(relays, s.ConnAddr) {
			continue
		}
		use := PortUse{CallID: m.CallID, Port: netip.AddrPortFrom(s.ConnAddr, s.Audio.Port), At: u.At}
		if !slices.ContainsFunc(uses, func(p PortUse) bool { return p.CallID == use.CallID && p.Port == use.Port }) {
			uses = append(uses, use)
		}
	}
	return uses
}

// Reuse is a relay port of an earlier call that a later call's SDP gave
// again: First's use and Later's.
type Reuse struct {
	First PortUse `json:"first"`
	Later PortUse `json:"later"`
}

// FirstReuse returns the first use by another call of a relay port that
// call first used before it, and false if there is none: the reuse case's
// coverage is then short.
func FirstReuse(uses []PortUse, first string) (Reuse, bool) {
	for i, u := range uses {
		if u.CallID == first {
			continue
		}
		j := slices.IndexFunc(uses[:i], func(p PortUse) bool { return p.CallID == first && p.Port == u.Port })
		if j >= 0 {
			return Reuse{First: uses[j], Later: u}, true
		}
	}
	return Reuse{}, false
}

// Stale returns the datagrams that old, a sender of the first call that
// went on after it ended, sent to the reused port from the later call's
// use until until. None means the case did not see an old packet reach
// the relay: its coverage is short.
func Stale(media []capture.UDP, old netip.AddrPort, r Reuse, until time.Time) []capture.UDP {
	var s []capture.UDP
	for _, u := range media {
		if u.Src == old && u.Dst == r.Later.Port && !u.At.Before(r.Later.At) && !u.At.After(until) {
			s = append(s, u)
		}
	}
	return s
}

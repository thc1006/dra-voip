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
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"

	"github.com/gopacket/gopacket/layers"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// minPackets is one second of 20 ms packets: proof of media, not a loss
// threshold.
const minPackets = 50

// CheckRTP checks the RTP of call c in a capture of the G0a bridge. Each of
// the four legs between a UA and the relay address from the SDP must carry
// one SSRC and at least minPackets distinct packets, all PCMU and none
// empty, whose timestamps span as much media time as they should. No UDP
// may pass between the two UAs, and none of this call's, to or from one of
// its UAs or SDP addresses or with one of its legs' SSRCs, to or from
// another relay's media ports: another call may use that relay.
func CheckRTP(udps []capture.UDP, st capture.Stats, t topology.Topology, c Call, legs Legs) []Check {
	caller, callee, err := c.check(t)
	var relay topology.Relay
	if err == nil {
		relay, err = t.Relay(t.Sets[c.Caller])
	}
	names := []string{"rtp link type", "rtp " + c.Caller + " to " + relay.Name, "rtp " + relay.Name + " to " + c.Caller,
		"rtp " + c.Callee + " to " + relay.Name, "rtp " + relay.Name + " to " + c.Callee, "rtp no direct path", "rtp no other relay"}
	if err != nil {
		var checks []Check
		for _, n := range names {
			checks = append(checks, Check{Name: n, Err: err})
		}
		return checks
	}

	link := Check{Name: names[0]}
	if want := layers.LinkTypeEthernet.String(); st.LinkType != want {
		link.Err = fmt.Errorf("link type %q, want %q from the bridge", st.LinkType, want)
	}
	groups, _ := rtp.Group("bridge", udps)
	checks := []Check{link,
		legCheck(names[1], groups, udps, relay, legs.Caller, legs.RelayForCaller, legs.RelayForCaller),
		legCheck(names[2], groups, udps, relay, legs.RelayForCaller, legs.Caller, legs.RelayForCaller),
		legCheck(names[3], groups, udps, relay, legs.Callee, legs.RelayForCallee, legs.RelayForCallee),
		legCheck(names[4], groups, udps, relay, legs.RelayForCallee, legs.Callee, legs.RelayForCallee),
	}

	ends := []netip.AddrPort{legs.Caller, legs.Callee, legs.RelayForCaller, legs.RelayForCallee}
	ssrcs := map[uint32]bool{} // of the four legs
	for _, g := range groups {
		for _, l := range [][2]netip.AddrPort{{legs.Caller, legs.RelayForCaller}, {legs.RelayForCaller, legs.Caller},
			{legs.Callee, legs.RelayForCallee}, {legs.RelayForCallee, legs.Callee}} {
			if g.Key.Src == l[0] && g.Key.Dst == l[1] {
				ssrcs[g.Key.SSRC] = true
			}
		}
	}
	ours := func(u capture.UDP) bool {
		if h, _, err := rtp.Parse(u.Payload); err == nil && ssrcs[h.SSRC] {
			return true
		}
		return slices.Contains([]netip.Addr{caller.IP, callee.IP}, u.Src.Addr()) || slices.Contains([]netip.Addr{caller.IP, callee.IP}, u.Dst.Addr()) ||
			slices.Contains(ends, u.Src) || slices.Contains(ends, u.Dst)
	}
	direct, other, others := 0, 0, map[string]bool{}
	for _, u := range udps {
		s, d := u.Src.Addr(), u.Dst.Addr()
		if s == caller.IP && d == callee.IP || s == callee.IP && d == caller.IP {
			direct++
		}
		if !ours(u) {
			continue
		}
		for _, r := range t.Relays {
			if r.SetID != relay.SetID && (inMedia(r, u.Src) || inMedia(r, u.Dst)) {
				other++
				others[r.Name] = true
			}
		}
	}
	checks = append(checks, Check{Name: names[5]}, Check{Name: names[6]})
	if direct > 0 {
		checks[5].Err = fmt.Errorf("%d datagrams between %s and %s", direct, caller.IP, callee.IP)
	}
	if other > 0 {
		checks[6].Err = fmt.Errorf("%d datagrams to or from the media ports of %s", other, strings.Join(slices.Sorted(maps.Keys(others)), ", "))
	}
	return checks
}

func inMedia(r topology.Relay, a netip.AddrPort) bool {
	return a.Addr() == r.IP && a.Port() >= r.MediaMin && a.Port() <= r.MediaMax
}

// slots counts the 20 ms slots that relative timestamps fill: in order, a
// timestamp counts when it is at least 160 samples after the last counted.
func slots(rel []int32) int {
	sorted := slices.Sorted(slices.Values(rel))
	n := 0
	var last int32
	for i, d := range sorted {
		if i == 0 || int64(d)-int64(last) >= 160 {
			n, last = n+1, d
		}
	}
	return n
}

// legCheck checks the RTP from src to dst, one of which, end, must be on
// relay.
func legCheck(name string, groups []rtp.Leg, udps []capture.UDP, relay topology.Relay, src, dst, end netip.AddrPort) Check {
	c := Check{Name: name}
	if !src.IsValid() || !dst.IsValid() {
		c.Err = errors.New("no RTP addresses from the SDP")
		return c
	}
	if !inMedia(relay, end) {
		c.Err = fmt.Errorf("the SDP named %s, not a media port of %s", end, relay.Name)
		return c
	}
	var ssrcs []string
	n := 0
	// A packet captured twice counts once: by sequence number and timestamp.
	type id struct {
		seq uint16
		ts  uint32
	}
	distinct := map[id]bool{}
	var rel []int32 // timestamps relative to the first
	var first uint32
	var lo, hi int32 // timestamps relative to the first, across a wrap
	for _, g := range groups {
		if g.Key.Src != src || g.Key.Dst != dst {
			continue
		}
		ssrcs = append(ssrcs, fmt.Sprintf("%#x", g.Key.SSRC))
		n += len(g.Packets)
		for _, p := range g.Packets {
			if len(distinct) == 0 {
				first = p.Timestamp
			}
			distinct[id{p.Seq, p.Timestamp}] = true
			d := int32(p.Timestamp - first)
			rel = append(rel, d)
			lo, hi = min(lo, d), max(hi, d)
		}
	}
	bad, badPT, empty := 0, uint8(0), 0
	for _, u := range udps {
		h, payload, err := rtp.Parse(u.Payload)
		if err != nil || u.Src != src || u.Dst != dst {
			continue
		}
		if h.PayloadType != 0 {
			bad, badPT = bad+1, h.PayloadType
		}
		if len(payload) == 0 {
			empty++
		}
	}
	tuple := fmt.Sprintf("UDP %s to %s", src, dst)
	span := int64(hi) - int64(lo)
	c.Detail = fmt.Sprintf("%d packets, %d distinct, timestamps span %d (%.2f s), SSRC %s",
		n, len(distinct), span, float64(span)/sampleRate, strings.Join(ssrcs, " "))
	switch {
	case n == 0:
		c.Err, c.Detail = fmt.Errorf("no RTP on %s", tuple), ""
	case len(ssrcs) > 1:
		c.Err = fmt.Errorf("%d SSRCs on %s", len(ssrcs), tuple)
	case len(distinct) < minPackets:
		c.Err = fmt.Errorf("%d distinct packets on %s, want at least %d", len(distinct), tuple, minPackets)
	// As many 20 ms packets must span at least this much media time, each
	// in a 20 ms slot of its own.
	case span < (minPackets-1)*160:
		c.Err = fmt.Errorf("RTP timestamps on %s span %d, want at least %d", tuple, span, (minPackets-1)*160)
	case slots(rel) < minPackets:
		c.Err = fmt.Errorf("RTP timestamps on %s fill %d slots of 20 ms, want at least %d", tuple, slots(rel), minPackets)
	case empty > 0:
		c.Err = fmt.Errorf("%d packets on %s with no payload", empty, tuple)
	case bad > 0:
		c.Err = fmt.Errorf("%d packets on %s with payload type %d, want 0 (PCMU)", bad, tuple, badPT)
	}
	return c
}

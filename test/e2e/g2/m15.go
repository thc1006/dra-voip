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

package g2

import (
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/sipua"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// sipHop is the SIP of one hop of a call in a capture: the messages
// between ua and Kamailio, in the order captured, each with its sender.
type sipHop struct {
	ua   netip.AddrPort
	msgs []sipua.Msg
	from []netip.AddrPort
}

// timers returns why m asks for session timers (RFC 4028): a
// Session-Expires or Min-SE header, or timer in Supported or Require.
func timers(m sipua.Msg) []string {
	var why []string
	for _, h := range []string{"session-expires", "min-se"} {
		if v := m.All(h); len(v) > 0 {
			why = append(why, fmt.Sprintf("%s %q", h, v))
		}
	}
	for _, h := range []string{"supported", "require"} {
		for _, v := range m.All(h) {
			if slices.ContainsFunc(strings.Split(v, ","), func(o string) bool { return strings.EqualFold(strings.TrimSpace(o), "timer") }) {
				why = append(why, fmt.Sprintf("%s %q", h, v))
			}
		}
	}
	return why
}

// isInvite2xx reports whether m is a 2xx response to an INVITE.
func isInvite2xx(m sipua.Msg) bool {
	f := strings.Fields(m.Get("cseq"))
	return strings.HasPrefix(m.Start, "SIP/2.0 2") && len(f) == 2 && f[1] == "INVITE"
}

// sessionTimers judges M15-MVP's m15-session-timers on the hops of a
// call, the caller's first and the callee's second, read with st: it is
// void when the capture may have missed a message or a hop has no INVITE
// and 2xx, and fails for each message that asks for session timers, on
// either side of Kamailio.
func sessionTimers(hops [2]sipHop, st capture.Stats) g1.Observation {
	var fails, voids []string
	if st.Truncated > 0 || st.FragmentsDropped > 0 {
		voids = append(voids, fmt.Sprintf("the capture lost datagrams: %d frames cut short, %d fragments not put together", st.Truncated, st.FragmentsDropped))
	}
	if st.IncompleteTail {
		voids = append(voids, "the capture ends inside a record")
	}
	for i, h := range hops {
		if !slices.ContainsFunc(h.msgs, func(m sipua.Msg) bool { return strings.HasPrefix(m.Start, "INVITE ") }) ||
			!slices.ContainsFunc(h.msgs, isInvite2xx) {
			voids = append(voids, fmt.Sprintf("hop %d, %s and Kamailio, has no INVITE and 2xx", i+1, h.ua))
		}
		for j, m := range h.msgs {
			if why := timers(m); len(why) > 0 {
				fails = append(fails, fmt.Sprintf("%q from %s on hop %d has %s", m.Start, h.from[j], i+1, strings.Join(why, ", ")))
			}
		}
	}
	return g1.NewObservation("m15-session-timers", fails, voids)
}

// hopsOf splits the SIP in udps between Kamailio k and PathCall's caller
// and callee in t.
func hopsOf(udps []capture.UDP, t topology.Topology, k netip.AddrPort) ([2]sipHop, error) {
	var hops [2]sipHop
	for i, name := range []string{PathCall.Caller, PathCall.Callee} {
		j := slices.IndexFunc(t.UAs, func(u topology.UA) bool { return u.Name == name })
		if j < 0 {
			return hops, fmt.Errorf("the topology has no UA %s", name)
		}
		hops[i].ua = netip.AddrPortFrom(t.UAs[j].IP, t.SIPPort)
	}
	for _, u := range udps {
		for i := range hops {
			h := &hops[i]
			if u.Src != h.ua && u.Dst != h.ua || u.Src != k && u.Dst != k {
				continue
			}
			if _, err := sipmsg.Parse(u.Payload); errors.Is(err, sipmsg.ErrKeepAlive) {
				continue
			}
			m, err := sipua.Parse(u.Payload)
			if err != nil {
				return hops, fmt.Errorf("SIP from %s at %s: %w", u.Src, u.At, err)
			}
			h.msgs, h.from = append(h.msgs, m), append(h.from, u.Src)
		}
	}
	return hops, nil
}

// M15 judges M15-MVP from the bridge capture of the formal M01 run in
// call, whose UAs run pjsua with --use-timer=0.
func M15(call string) ([]g1.Observation, error) {
	var t topology.Topology
	if err := ReadJSON(call, "topology.json", &t); err != nil {
		return nil, err
	}
	udps, st, err := capture.ReadUDP(filepath.Join(call, "capture", "bridge.pcap"))
	if err != nil {
		return nil, err
	}
	hops, err := hopsOf(udps, t, netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort))
	if err != nil {
		return nil, err
	}
	return []g1.Observation{sessionTimers(hops, st)}, nil
}

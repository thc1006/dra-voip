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

// Package m05 judges runs of case M05 of docs/cases/g2.md: a planned
// drain of relay R with calls in flight.
package m05

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// callNames are the calls of an M05 run. Each Call-ID starts with "m05",
// the call's name and a dash.
var callNames = []string{"c1", "c2", "c3", "c5", "n1"}

// sipPacket is a SIP message of a capture.
type sipPacket struct {
	at       time.Time
	src, dst netip.AddrPort
	m        sipmsg.Message
}

// call is what the bridge capture shows of one call: its Call-IDs, one
// for each try in the order they were first seen, its SIP messages, and
// Kamailio's NG requests to each relay's gate, by relay.
type call struct {
	ids []string
	sip []sipPacket
	ng  map[string][]ngstream.Message
}

// calls returns the calls of an M05 run by name, from udps, its bridge
// capture of t's SIP and of the NG requests to gates, each relay's gate
// by relay. A SIP datagram that does not parse, or a datagram to a gate
// that is not an NG request, is an error.
func calls(udps []capture.UDP, t topology.Topology, gates map[string]netip.AddrPort) (map[string]call, error) {
	byName := map[string]call{}
	unparsed := 0
	for _, u := range udps {
		if u.Src.Port() != t.SIPPort && u.Dst.Port() != t.SIPPort {
			continue
		}
		m, err := sipmsg.Parse(u.Payload)
		if err != nil {
			if !errors.Is(err, sipmsg.ErrKeepAlive) {
				unparsed++
			}
			continue
		}
		i := slices.IndexFunc(callNames, func(n string) bool { return strings.HasPrefix(m.CallID, "m05"+n+"-") })
		if i < 0 {
			continue
		}
		c := byName[callNames[i]]
		if !slices.Contains(c.ids, m.CallID) {
			c.ids = append(c.ids, m.CallID)
		}
		c.sip = append(c.sip, sipPacket{u.At, u.Src, u.Dst, m})
		byName[callNames[i]] = c
	}
	if unparsed > 0 {
		return nil, fmt.Errorf("SIP datagrams that did not parse: %d", unparsed)
	}
	for name, c := range byName {
		c.ng = map[string][]ngstream.Message{}
		for relay, gate := range gates {
			for _, id := range c.ids {
				reqs, err := g2.KamailioRequests(udps, t.Kamailio.IP, gate, id)
				if err != nil {
					return nil, err
				}
				c.ng[relay] = append(c.ng[relay], reqs...)
			}
		}
		byName[name] = c
	}
	return byName, nil
}

// backendOf returns the messages of dirs, a gate's connections to
// RTPengine, that name one of the Call-IDs ids, as call-id or in a list
// of calls, and the other messages under their cookies, such as
// RTPengine's replies, in the order they were captured.
func backendOf(dirs []ngstream.Direction, ids []string) []ngstream.Message {
	cookies := map[string]bool{}
	for _, d := range dirs {
		for _, m := range d.Messages {
			calls, _ := m.Value["calls"].([]any)
			if slices.ContainsFunc(ids, func(id string) bool { return m.Value["call-id"] == id || slices.Contains(calls, any(id)) }) {
				cookies[m.Cookie] = true
			}
		}
	}
	var out []ngstream.Message
	for _, d := range dirs {
		for _, m := range d.Messages {
			if cookies[m.Cookie] {
				out = append(out, m)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b ngstream.Message) int { return a.At.Compare(b.At) })
	return out
}

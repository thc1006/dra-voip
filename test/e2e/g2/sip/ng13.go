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

package sip

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/sipua"
)

// ng13Reasons are the reasons of Kamailio's 488 to NG13's two
// re-INVITEs: one changes PCMU to PCMA, the other adds video.
var ng13Reasons = []string{"Codec Change", "Outside Profile"}

// ng13SIP returns why a and b, ua-a's and ua-b's sip.log, do not show
// each of ua-a's re-INVITEs cs refused with 488 for its reason of
// ng13Reasons, without reaching ua-b, and the call up until ua-a's BYE
// at t0 plus 30 s, by clocks at most eps apart; lacks says what is not in
// a.
func ng13SIP(a, b []SIPLine, t0 time.Time, cs []uint32, eps time.Duration) (fails, lacks []string) {
	switch why := fmt.Sprintf("ua-a sent re-INVITEs %v, want %d", cs, len(ng13Reasons)); {
	case len(cs) < len(ng13Reasons):
		lacks = append(lacks, why)
	case len(cs) > len(ng13Reasons):
		fails = append(fails, why)
	}
	for _, c := range cs[:min(len(cs), len(ng13Reasons))] {
		if reached(b, c) {
			fails = append(fails, fmt.Sprintf("re-INVITE %d reached ua-b", c))
		}
		want := ng13Reasons[nth(c, len(ng13Reasons))]
		switch got := final(a, false, c); got.Start {
		case "SIP/2.0 488 " + want:
		case "":
			lacks = append(lacks, fmt.Sprintf("ua-a got no final response to re-INVITE %d", c))
		default:
			fails = append(fails, fmt.Sprintf("ua-a got %q to re-INVITE %d, want 488 %s", got.Start, c, want))
		}
	}
	// A log without a BYE may be cut short, which cut voids.
	if err := byeFirst(a, true, t0.Add(ng13Length)); err != nil && !errors.Is(err, errNoBYE) {
		fails = append(fails, "ua-a: "+err.Error())
	}
	if err := byeFirst(b, false, t0.Add(ng13Length-eps)); err != nil && !errors.Is(err, errNoBYE) {
		fails = append(fails, "ua-b: "+err.Error())
	}
	return fails, lacks
}

// passedOn returns which re-INVITEs cs of call callID Kamailio, kam, sent
// ua-b, b, in udps.
func passedOn(udps []capture.UDP, kam, b netip.AddrPort, callID string, cs []uint32) []string {
	var fails []string
	for _, c := range cs {
		if _, ok := firstSIP(udps, kam, b, callID, func(m sipmsg.Message) bool { return m.IsRequest && m.Method == "INVITE" && m.CSeqNum == c }); ok {
			fails = append(fails, fmt.Sprintf("the bridge capture has re-INVITE %d to ua-b", c))
		}
	}
	return fails
}

// unsent returns why udps show Kamailio, kam, sending any of relays an
// NG request of call callID while it held each re-INVITE cs from ua-a,
// a, until its final response, or an offer for any re-INVITE at any time;
// and why the capture lacks a re-INVITE or its final response, or holds
// a datagram from Kamailio to a relay that is not an NG request.
func unsent(udps []capture.UDP, kam, a netip.AddrPort, relays []netip.AddrPort, callID string, cs []uint32) (fails, voids []string) {
	var reqs []ngstream.Message
	for _, relay := range relays {
		rs, err := requests(udps, kam.Addr(), relay, callID)
		if err != nil {
			voids = append(voids, "the bridge capture: "+err.Error())
		}
		reqs = append(reqs, rs...)
	}
	for _, c := range cs {
		in, ok := firstSIP(udps, a, kam, callID, func(m sipmsg.Message) bool { return m.IsRequest && m.Method == "INVITE" && m.CSeqNum == c })
		out, done := firstSIP(udps, kam, a, callID, func(m sipmsg.Message) bool {
			return m.Status >= 200 && m.CSeqMethod == "INVITE" && m.CSeqNum == c
		})
		if !ok || !done {
			voids = append(voids, fmt.Sprintf("the bridge capture lacks re-INVITE %d or its final response", c))
		}
		for _, r := range reqs {
			if ok && done && !r.At.Before(in.At) && !r.At.After(out.At) {
				fails = append(fails, fmt.Sprintf("a %s at %s, while Kamailio held re-INVITE %d", ngString(r, "command"), r.At.Format("15:04:05.000"), c))
			}
		}
	}
	for _, r := range reqs {
		id := ngString(r, "dra-request-id")
		// sipua's first INVITE has CSeq 1.
		if ngString(r, "command") == "offer" && id != "" && !strings.HasPrefix(id, requestPrefix(callID, 1)) {
			fails = append(fails, fmt.Sprintf("an offer %s for a re-INVITE", id))
		}
	}
	return fails, voids
}

// timerFree returns why a SIP message of call callID in udps has a
// Session-Expires or Min-SE header, or timer in Supported or Require.
func timerFree(udps []capture.UDP, callID string) []string {
	var fails []string
	for _, u := range udps {
		m, err := sipua.Parse(u.Payload)
		if err != nil || m.Get("call-id") != callID {
			continue
		}
		for _, h := range m.Hdrs {
			timer := slices.ContainsFunc(strings.Split(h[1], ","), func(s string) bool { return strings.EqualFold(strings.TrimSpace(s), "timer") })
			if h[0] == "session-expires" || h[0] == "min-se" || (timer && (h[0] == "supported" || h[0] == "require")) {
				fails = append(fails, fmt.Sprintf("%q from %s has %s: %s", m.Start, u.Src, h[0], h[1]))
			}
		}
	}
	return fails
}

// ng13Length is how long NG13's call lasts from t0.
const ng13Length = 30 * time.Second

// NG13 judges a run of NG13's variant refused: Kamailio refuses ua-a's
// two re-INVITEs outside the profile with 488 before any NG request,
// the call and its media stay, and no session timer appears. notes are
// what the case records and does not judge.
func NG13(r Run) (obs []g1.Observation, notes []string) {
	r = r.untilStop(ng13Length)
	t0, cs, c := r.setUp(ng13Length)
	t := r.Topology
	a, _ := t.UA(r.A.Name)
	b, _ := t.UA(r.B.Name)
	kam, aSIP, bSIP := netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort), netip.AddrPortFrom(a.IP, t.SIPPort), netip.AddrPortFrom(b.IP, t.SIPPort)
	var relays []netip.AddrPort
	for _, relay := range t.Relays {
		relays = append(relays, netip.AddrPortFrom(relay.IP, relay.NGPort))
	}
	ng, ngVoids := unsent(r.Bridge, kam, aSIP, relays, c.ID, cs)
	// A message the capture lost may be an NG request or a session timer.
	sip, lacks := ng13SIP(r.answers(c.ID, cs), r.B.SIP, t0, cs, r.Clock)
	sip, sipVoids := r.logged(sip, lacks, nil)
	early, unclocked := r.ownBYE(ng13Length)
	sip, sipVoids = append(sip, early...), append(sipVoids, unclocked...)
	for _, why := range []string{c.Refused, c.Early} {
		if why != "" {
			sip = append(sip, why)
		}
	}
	sip = append(sip, r.byeKept(c)...)
	sip = slices.Concat(sip, passedOn(r.Bridge, kam, bSIP, c.ID, cs), timerFree(r.Bridge, c.ID))
	lost := c.Lost
	if _, ok := firstSIP(r.Bridge, aSIP, kam, c.ID, func(m sipmsg.Message) bool { return m.IsRequest && m.Method == "BYE" }); !ok {
		lost = cmp.Or(lost, "the bridge capture has no BYE from ua-a")
	}
	if lost != "" {
		ngVoids, sipVoids = append(ngVoids, lost), append(sipVoids, lost)
	}
	media, mediaVoids, notes := r.callMedia(c, t0, ng13Length)
	block, blockVoids := r.kept(c)
	return []g1.Observation{
		g1.NewObservation("ng13-sip", sip, sipVoids),
		g1.NewObservation("ng13-ng", ng, ngVoids),
		g1.NewObservation("ng13-media", media, mediaVoids),
		g1.NewObservation("ng13-block", block, blockVoids),
	}, notes
}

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
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// ErrForkInput is ForkBranch's error on a check that has no call to check.
var ErrForkInput = errors.New("no call to check")

// ErrForkMissing is in ForkBranch's error on a message the capture lacks,
// which may have been sent if the capture is not whole.
var ErrForkMissing = errors.New("not in the capture")

// branchDeleteIn bounds the time from the relay's ok to the answer to the
// delete of the other branch's side. Kamailio sends deletes once a second.
const branchDeleteIn = 2 * time.Second

// ForkBranch checks the branch of call c that Kamailio forked to UA ring,
// which only rang. In udps, a capture of Kamailio's SIP and NG, ring got
// the caller's INVITE and a CANCEL and sent 180 and 487 as its one final
// answer, and the relay deleted the branch's side: within branchDeleteIn of
// its ok to the answer a delete names the via-branch of the offer the
// answer does not name, and the relay replied ok before the BYE. In
// ringTap, a capture at ring, no datagram but SIP went to or from it: one
// that did fails its check even when udps lacks the call.
func ForkBranch(udps, ringTap []capture.UDP, t topology.Topology, c Call, ring string) []Check {
	checks := []Check{{Name: "fork sip canceled"}, {Name: "fork ng deleted"}, {Name: "fork no media"}}
	caller, _, err := c.check(t)
	var ru topology.UA
	if err == nil {
		ru, err = t.UA(ring)
	}
	n := 0
	for _, d := range ringTap {
		if d.Src.Addr() == ru.IP && d.Src.Port() != t.SIPPort || d.Dst.Addr() == ru.IP && d.Dst.Port() != t.SIPPort {
			n++
		}
	}
	if n > 0 {
		checks[2].Err = fmt.Errorf("%d datagrams to or from %s off the SIP port", n, ring)
	}
	var relay topology.Relay
	if err == nil {
		relay, err = t.Relay(t.Sets[c.Caller])
	}
	callerSIP, kamSIP := netip.AddrPortFrom(caller.IP, t.SIPPort), netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort)
	var invite *SIPPacket
	if err == nil {
		if invite = callerInvite(udps, callerSIP, kamSIP); invite == nil {
			err = fmt.Errorf("no INVITE from %s to %s", callerSIP, kamSIP)
		}
	}
	if err != nil {
		for i := range checks {
			if checks[i].Err == nil {
				checks[i].Err = fmt.Errorf("%w: %w", ErrForkInput, err)
			}
		}
		return checks
	}
	call, unparsed := CallMessages(udps, t.SIPPort, func(id string) bool { return id == invite.m.CallID })
	checks[0].Err = errors.Join(canceled(call, invite.m.CSeqNum, kamSIP, netip.AddrPortFrom(ru.IP, t.SIPPort)), unparsed)
	_, _, bye, _ := CallTimes(udps, t, c)
	checks[1].Err = branchDeleted(udps, t.Kamailio.IP, relay, invite.m.CallID, bye)
	return checks
}

// canceled checks the branch to ring of the INVITE transaction cseq: Kamailio
// sent it the INVITE and a CANCEL, and it sent 180 and 487. As an INVITE has
// one final answer, another one shows that no 487 was sent.
func canceled(call []SIPPacket, cseq uint32, kam, ring netip.AddrPort) error {
	other := 0 // a final answer other than 487
	seen := map[string]bool{}
	for _, p := range call {
		m := p.m
		switch {
		case m.CSeqNum != cseq:
		case m.IsRequest && p.on(kam, ring):
			seen[m.Method] = true
		case !m.IsRequest && m.CSeqMethod == "INVITE" && p.on(ring, kam):
			seen[strconv.Itoa(m.Status)] = true
			if m.Status >= 200 && m.Status != 487 {
				other = m.Status
			}
		}
	}
	if other != 0 {
		return fmt.Errorf("%s answered the INVITE with %d", ring, other)
	}
	for _, k := range []string{"INVITE", "180", "CANCEL", "487"} {
		if !seen[k] {
			return fmt.Errorf("%w: no %s between %s and %s", ErrForkMissing, k, kam, ring)
		}
	}
	return nil
}

// branchDeleted checks that kam sent relay two offers of call callID with
// distinct via-branches, an answer naming one of them, and a delete naming
// the other, and none naming the one answered. The first such delete came
// within branchDeleteIn of the relay's ok to the answer, and the relay
// replied ok to one before bye, unless bye is zero.
func branchDeleted(udps []capture.UDP, kam netip.Addr, relay topology.Relay, callID string, bye time.Time) error {
	ng := netip.AddrPortFrom(relay.IP, relay.NGPort)
	type command struct {
		ngMessage
		at time.Time
	}
	vias, sent := map[string][]string{}, map[string][]command{} // by command, in order
	ok := map[string][]time.Time{}                              // when ok replies came, by cookie
	for _, u := range udps {
		toNG, fromNG := u.Dst == ng && u.Src.Addr() == kam, u.Src == ng && u.Dst.Addr() == kam
		if !toNG && !fromNG {
			continue
		}
		m, err := parseNG(u.Payload)
		switch {
		case err != nil:
		case fromNG:
			if m.dict["result"] == "ok" {
				ok[m.cookie] = append(ok[m.cookie], u.At)
			}
		case m.dict["call-id"] == callID:
			cmd := m.dict["command"]
			vias[cmd], sent[cmd] = append(vias[cmd], m.dict["via-branch"]), append(sent[cmd], command{m, u.At})
		}
	}
	if len(vias) == 0 {
		return fmt.Errorf("%w: no NG command of the call", ErrForkMissing)
	}
	for _, d := range sent["delete"] {
		if via := d.dict["via-branch"]; via != "" && slices.Contains(vias["answer"], via) {
			return fmt.Errorf("a delete to %s names via-branch %s, which answered", relay.Name, via)
		}
	}
	offers := slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(vias["offer"]))), func(v string) bool { return v == "" })
	if len(offers) != 2 {
		err := fmt.Errorf("the offers to %s name via-branches %q, want two", relay.Name, offers)
		// Two offers with one via-branch may be one that Kamailio sent
		// twice, with the other branch's offer missing.
		if len(offers) < 2 {
			err = fmt.Errorf("%w: %w", ErrForkMissing, err)
		}
		return err
	}
	i := slices.IndexFunc(vias["answer"], func(v string) bool { return slices.Contains(offers, v) })
	if i < 0 {
		return fmt.Errorf("%w: no answer to %s names one of the offers' via-branches %q", ErrForkMissing, relay.Name, offers)
	}
	other := offers[0]
	if other == vias["answer"][i] {
		other = offers[1]
	}
	// Kamailio repeats a delete the relay refused for up to delmax, so
	// after a refusal the one it accepted may be missing.
	var first time.Time
	var accepted []time.Time
	for _, d := range sent["delete"] {
		if d.dict["via-branch"] != other {
			continue
		}
		if first.IsZero() {
			first = d.at
		}
		accepted = append(accepted, ok[d.cookie]...)
	}
	// Kamailio sends the answer again when the relay's ok does not reach it.
	answered := ok[sent["answer"][i].cookie]
	switch {
	case len(answered) == 0:
		return fmt.Errorf("%w: no ok of %s to the answer of via-branch %s", ErrForkMissing, relay.Name, vias["answer"][i])
	case len(accepted) == 0:
		return fmt.Errorf("%w: no delete of via-branch %s that %s replied ok to", ErrForkMissing, other, relay.Name)
	case first.Before(answered[0]) || first.Sub(answered[len(answered)-1]) > branchDeleteIn:
		return fmt.Errorf("%w: no delete of via-branch %s within %v of the ok to the answer, the first came %v after it",
			ErrForkMissing, other, branchDeleteIn, first.Sub(answered[len(answered)-1]))
	case !bye.IsZero() && !slices.MinFunc(accepted, time.Time.Compare).Before(bye):
		return fmt.Errorf("%w: no delete of via-branch %s that %s replied ok to before the BYE", ErrForkMissing, other, relay.Name)
	}
	return nil
}

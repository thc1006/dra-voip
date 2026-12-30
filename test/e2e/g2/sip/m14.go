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
	"bytes"
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const (
	// m14Length is how long M14's bystander call lasts at least.
	m14Length = 40 * time.Second
	// The gate holds the first offer longer than T1, SIP's 500 ms, after
	// which a UA sends its INVITE again, and replies before the 1000 ms
	// after which Kamailio sends the offer again.
	m14HoldMin  = 700 * time.Millisecond
	m14ReplyMax = 900 * time.Millisecond
	// Kamailio ends a call without an ACK after noack_timeout, 60 s of its
	// clock of whole seconds.
	m14NoACK = 59 * time.Second
)

// An m14Variant is what the call of one of M14's variants does: the final
// response to its CSeq, and whether the gate holds the first offer.
type m14Variant struct {
	cseq   uint32
	status int
	held   bool
}

var m14Variants = map[string]m14Variant{
	"retransmit":            {1, 200, true},
	"cancel-in-offer":       {1, 487, true},
	"crossing-cancel-first": {1, 200, false},
	"crossing-200-first":    {1, 200, false},
	"reinvite-cancel":       {2, 487, false},
}

// arrivals returns the messages of call callID from src to dst in the
// bridge capture that is takes.
func (r Run) arrivals(src, dst netip.AddrPort, callID string, is func(sipmsg.Message) bool) []sipMessage {
	var out []sipMessage
	for _, u := range r.Bridge {
		if m, ok := firstSIP([]capture.UDP{u}, src, dst, callID, is); ok {
			out = append(out, m)
		}
	}
	return out
}

// firstOffers returns the NG offers of call callID's first INVITE that
// Kamailio sent relay's gate, once each.
func (r Run) firstOffers(callID string, relay topology.Relay) (offers []ngstream.Message) {
	reqs, _ := requests(r.Bridge, r.Topology.Kamailio.IP, netip.AddrPortFrom(relay.IP, relay.NGPort), callID)
	for _, m := range reqs {
		if ngString(m, "command") == "offer" && strings.HasPrefix(ngString(m, "dra-request-id"), requestPrefix(callID, 1)) {
			offers = append(offers, m)
		}
	}
	return offers
}

// hold returns how long relay's gate held offer, call id's first: from its
// arrival to the gate's request to RTPengine, both on the relay's host.
// answered is when RTPengine had answered, counted from the same arrival, or
// 0. ok is false if the captures there lack the offer or the request.
func (r BesideRun) hold(id string, offer ngstream.Message, relay topology.Relay) (held, answered time.Duration, ok bool) {
	i := slices.IndexFunc(r.Gate, func(u capture.UDP) bool {
		return u.Dst == netip.AddrPortFrom(relay.IP, relay.NGPort) && bytes.HasPrefix(u.Payload, []byte(offer.Cookie+" "))
	})
	sent := exchanges(r.Backend, id, "offer")
	if i < 0 || len(sent) == 0 {
		return 0, 0, false
	}
	if at := sent[0].reply.At; !at.IsZero() {
		answered = at.Sub(r.Gate[i].At)
	}
	return sent[0].req.At.Sub(r.Gate[i].At), answered, true
}

// repliedInTime reports whether captured has gate's reply to offer within
// m14ReplyMax of the offer there.
func repliedInTime(captured []capture.UDP, offer ngstream.Message, gate netip.AddrPort) bool {
	first := func(is func(capture.UDP) bool) int {
		return slices.IndexFunc(captured, func(u capture.UDP) bool { return is(u) && bytes.HasPrefix(u.Payload, []byte(offer.Cookie+" ")) })
	}
	i, j := first(func(u capture.UDP) bool { return u.Dst == gate }), first(func(u capture.UDP) bool { return u.Src == gate })
	return i >= 0 && j >= 0 && captured[j].At.Sub(captured[i].At) <= m14ReplyMax
}

// dropped reports whether relay's gate lost call id's first offer after it
// held it: whole captures show nothing of the offer from the gate, but its
// reply to a request that came later. The gate reads one request at a time,
// so by then its hold had ended.
func (r BesideRun) dropped(id string, offer ngstream.Message, gate netip.AddrPort) bool {
	if r.GateErr != nil || r.BackendErr != nil || len(exchanges(r.Backend, id, "offer")) > 0 {
		return false
	}
	held, went := false, false
	later := map[string]bool{} // cookies of what came after the offer
	for _, u := range r.Gate {
		cookie, _, _ := strings.Cut(string(u.Payload), " ")
		switch {
		case u.Dst == gate && cookie == offer.Cookie:
			held = true
		case u.Src == gate && cookie == offer.Cookie:
			return false
		case u.Dst == gate && held:
			later[cookie] = true
		case u.Src == gate && later[cookie]:
			went = true
		}
	}
	return went
}

// heldScene returns why the gate of relay did not hold call e's first
// offer for the time M14 needs, or why nothing of e's that the variant
// sends in the hold reached Kamailio within it; and why that is not known.
// A gate that had RTPengine's answer in time and did not pass it on is at
// fault itself, and so is one that lost the offer after the hold, so the call
// is judged. The bridge sees the offer before the
// gate does, so there the hold lasts at least its length from the offer.
// whole is as for answered.
func (r BesideRun) heldScene(e BesideCall, relay topology.Relay, whole bool) (wrong, unknown string) {
	offers := r.firstOffers(e.ID, relay)
	if err := cmp.Or(r.GateErr, r.BackendErr); err != nil {
		unknown = fmt.Sprintf("the captures on the relay's host: %v", err)
	}
	if len(offers) == 0 {
		return "", cmp.Or(unknown, "the bridge capture has no first offer to the bystander's relay")
	}
	offer, gate := offers[0], netip.AddrPortFrom(relay.IP, relay.NGPort)
	held, answered, ok := r.hold(e.ID, offer, relay)
	arrived, sent := repliedInTime(r.Bridge, offer, gate), repliedInTime(r.Gate, offer, gate)
	switch {
	case ok && held < m14HoldMin:
		return fmt.Sprintf("the gate held the first offer for %v, want at least %v", held, m14HoldMin), unknown
	case !arrived && sent && whole:
		return "the gate's reply to the first offer was lost on its way to Kamailio", unknown
	case !arrived && r.dropped(e.ID, offer, gate):
		return "", unknown
	case !arrived && !sent && (answered == 0 || answered > m14ReplyMax):
		return fmt.Sprintf("neither the gate nor RTPengine is seen to answer the first offer within %v", m14ReplyMax), unknown
	case !ok:
		return "", cmp.Or(unknown, "the captures on the relay's host lack the first offer, or the gate's request for it")
	}
	method := "INVITE"
	if e.Name == "cancel-in-offer" {
		method = "CANCEL"
	}
	kam, a := r.kamailio(e.A.Name)
	if !slices.ContainsFunc(r.arrivals(a, kam, e.ID, requestOf(method)), func(m sipMessage) bool { return m.At.After(offer.At) && m.At.Before(offer.At.Add(held)) }) {
		return fmt.Sprintf("no %s from %s reached Kamailio while the gate held the offer", method, e.A.Name), unknown
	}
	return "", unknown
}

// m14Scene returns why call e is not the one its variant needs, begun
// beside the bystander's call c, with its callee's part done and with the
// messages that meet the hold or cross in the order of its name, and why
// that is not known. whole is as for answered.
func (r BesideRun) m14Scene(e BesideCall, c call, t0 time.Time, whole bool) (wrong, unknown string) {
	if why := r.begun(e, c, t0); why != "" {
		return why, ""
	}
	m := m14Variants[e.Name]
	for cseq := uint32(1); cseq <= m.cseq; cseq++ {
		status, want := 200, 200
		if cseq == m.cseq && m.status == 487 {
			status, want = 0, 487
		}
		if why := r.calleeWrong(e, cseq, status, want, whole); why != "" {
			return why, ""
		}
	}
	if m.held {
		return r.heldScene(e, c.Relay, whole)
	}
	kam, a := r.kamailio(e.A.Name)
	_, b := r.kamailio(e.B.Name)
	cancel, canceled := firstSIP(r.Bridge, a, kam, e.ID, func(s sipmsg.Message) bool {
		return requestOf("CANCEL")(s) && s.CSeqNum == m.cseq
	})
	ok, answered := firstSIP(r.Bridge, b, kam, e.ID, responseOf(200))
	switch {
	case !canceled:
		return "no CANCEL from " + e.A.Name + " in the bridge capture", ""
	case e.Name == "reinvite-cancel":
	case !answered:
		return "", "the bridge capture has no 200 of " + e.B.Name
	case cancel.At.Before(ok.At) != (e.Name == "crossing-cancel-first"):
		return fmt.Sprintf("the CANCEL reached Kamailio %v after the 200", cancel.At.Sub(ok.At)), ""
	}
	return "", ""
}

// placed judges that call e was placed once: one offer over all the gates,
// which the journals show sent on to RTPengine once, and one INVITE
// transaction at the callee. met is whether the call met the scene of its
// variant: without it, one that was not placed at all may be right.
func (r Run) placed(e BesideCall, whole, met bool) (v verdict) {
	kam, a := r.kamailio(e.A.Name)
	_, b := r.kamailio(e.B.Name)
	_, sent := firstSIP(r.Bridge, a, kam, e.ID, requestOf("INVITE"))
	whole = whole && met && sent
	var ids []string
	offers := 0
	for _, relay := range r.Topology.Relays {
		if _, err := requests(r.Bridge, r.Topology.Kamailio.IP, netip.AddrPortFrom(relay.IP, relay.NGPort), e.ID); err != nil {
			v.void("the bridge capture: %v", err)
			whole = false
		}
		for _, m := range r.firstOffers(e.ID, relay) {
			offers++
			ids = append(ids, ngString(m, "dra-request-id"))
		}
	}
	once := func(n int, whole bool, what string) {
		if n > 1 {
			v.fail("%d %s, want one", n, what)
		} else if n == 0 {
			v.lack(whole, "no %s", what)
		}
	}
	once(offers, whole, "offers of the first INVITE")
	n, kept := 0, true
	for _, relay := range r.Topology.Relays {
		records, ok := r.Journals[relay.Name]
		if !ok {
			v.voids = append(v.voids, r.unread("journals/"+relay.Name+".journal")...)
			v.void("no journal of %s", relay.Name)
			kept = false
		}
		for _, j := range records {
			if j.Kind == journal.Request && slices.Contains(ids, j.ID) {
				n++
			}
		}
	}
	once(n, met && kept && offers > 0, "requests for the offer in the relays' journals")
	var vias []string
	for _, m := range r.arrivals(kam, b, e.ID, requestOf("INVITE")) {
		if m.CSeqNum == 1 && !slices.Contains(vias, m.Via) {
			vias = append(vias, m.Via)
		}
	}
	once(len(vias), whole, "first INVITEs at "+e.B.Name)
	return v
}

// m14SIP judges that call e got the final responses of its variant m, and
// that its CANCEL ended its own transaction alone. The CANCEL of
// crossing-200-first comes too late to reach the callee.
func (r Run) m14SIP(e BesideCall, m m14Variant, whole bool) (v verdict) {
	e.placedBy(&v)
	for cseq := uint32(1); cseq < m.cseq; cseq++ {
		r.answered(&v, e, cseq, 200, whole)
	}
	r.answered(&v, e, m.cseq, m.status, whole)
	passed := e.Name != "retransmit" && e.Name != "crossing-200-first"
	if passed {
		w := r.cancelReached(e, m.cseq, whole)
		v.fails, v.voids = append(v.fails, w.fails...), append(v.voids, w.voids...)
	}
	kam, b := r.kamailio(e.B.Name)
	for _, c := range r.arrivals(kam, b, e.ID, requestOf("CANCEL")) {
		if !passed || c.CSeqNum != m.cseq {
			v.fail("a CANCEL of INVITE %d reached %s at %s", c.CSeqNum, e.B.Name, c.At.Format("15:04:05.000"))
		}
	}
	return v
}

// wholeDelete reports whether m is a delete of all of its call's branches.
func wholeDelete(m ngstream.Message) bool {
	return ngString(m, "command") == "delete" && ngString(m, "via-branch") == ""
}

// noBYE reports whether the sip.logs of e's UAs are whole and neither has a
// BYE that the UA sent.
func (e BesideCall) noBYE() bool {
	return len(e.Unread) == 0 && !slices.ContainsFunc([]UA{e.A, e.B}, func(u UA) bool {
		return u.Exit != "0" || len(u.SIP) == 0 || slices.ContainsFunc(u.SIP, func(l SIPLine) bool {
			return l.Missing > 0 || l.Sent && l.Status == 0 && l.Method == "BYE"
		})
	})
}

// m14NG judges that the NG requests of call e at the bystander's relay go
// with m, what became of the call: a pending delete of a call that
// failed, and else no delete of the call before a UA's BYE, with the last
// exchange restored after the re-INVITE's 487 and the relay's ok to that.
func (r BesideRun) m14NG(e BesideCall, m m14Variant, c call, whole bool) (v verdict, notes []string) {
	if m.cseq == 1 && m.status >= 300 {
		return r.endedDelete(e, c.Relay, m.status, whole), nil
	}
	kam, a := r.kamailio(e.A.Name)
	relay := netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	records, kept := r.Journals[c.Relay.Name]
	// offered says why a request cannot be read.
	reqs, err := requests(r.Bridge, kam.Addr(), relay, e.ID)
	whole = whole && err == nil
	var missing []string
	_, b := r.kamailio(e.B.Name)
	bye, ended := firstSIP(r.Bridge, a, kam, e.ID, requestOf("BYE"))
	if !ended {
		v.void("the bridge capture has no BYE from %s", e.A.Name)
	}
	if other, ok := firstSIP(r.Bridge, b, kam, e.ID, requestOf("BYE")); ok && (!ended || other.At.Before(bye.At)) {
		bye, ended = other, true
	}
	_, acked := firstSIP(r.Bridge, a, kam, e.ID, func(s sipmsg.Message) bool { return requestOf("ACK")(s) && s.CSeqNum == 1 })
	acked = acked || !whole && slices.ContainsFunc(e.A.SIP, func(l SIPLine) bool { return l.Sent && l.Method == "ACK" && l.CSeq == 1 })
	ok, answered := firstSIP(r.Bridge, kam, a, e.ID, responseOf(200))
	switch i := slices.IndexFunc(reqs, wholeDelete); {
	case ended:
		if !kept {
			v.void("no journal of %s", c.Relay.Name)
		}
		v.fails, missing, notes = deleted(reqs, records, kept, bye.At)
	case i >= 0 && (acked || answered && reqs[i].At.Sub(ok.At) < m14NoACK):
		// A BYE before the delete is in the capture unless that lost frames.
		v.lack(c.Lost == "" && err == nil || e.noBYE(), "a delete of the call at %s, and neither UA had sent a BYE", reqs[i].At.Format("15:04:05.000"))
	}
	if m.cseq == 2 {
		wrong, lacks, stood := restored(reqs, e.ID, []uint32{m.cseq}, nil)
		denied, noReply := restoreReplies(reqs, records, r.Bridge, relay)
		v.fails, missing, notes = slices.Concat(v.fails, wrong, denied), append(missing, lacks...), append(notes, stood...)
		if kept {
			missing = append(missing, noReply...)
		}
	}
	for _, why := range missing {
		v.lack(whole, "%s", why)
	}
	return v, notes
}

// M14 judges a run of M14's variant: beside a bystander's call, one call
// whose INVITE, CANCEL and answers interleave as the variant's name says
// is placed once, each CANCEL ends its own transaction, and no delete
// reaches the bystander's call. NG12 is judged by the variants that cancel
// no re-INVITE. If the messages did not interleave so, only what holds of
// any call is judged. notes are what the case records and does not judge.
func M14(r BesideRun, variant string) (obs []g1.Observation, notes []string) {
	m, ok := m14Variants[variant]
	if !ok || len(r.Calls) != 1 || r.Calls[0].Name != variant {
		why := fmt.Sprintf("the run has not the one call of variant %q", variant)
		return []g1.Observation{g1.NewObservation("m14-precondition", nil, []string{why})}, nil
	}
	r.Run = r.untilStop(m14Length)
	t0, _, c := r.setUp(m14Length)
	lost, run := r.besideLost(c), r
	r, e, early, known := r.tillStop(r.Calls[0])
	whole := lost == "" && early == ""
	scene, unknown := r.m14Scene(e, c, t0, whole)
	wrong := cmp.Or(early, scene)
	placed := r.placed(e, whole, wrong == "")
	ng, onIt := r.offered(e.ID, c, whole)
	// The deletes follow what became of the call, however its messages met.
	became := m
	// A stop does not excuse what was wrong before it.
	before := known && scene == ""
	if got := r.callerGot(e, 1); got >= 300 || wrong != "" {
		became = m14Variant{cseq: 1, status: got}
		if before && got == 200 {
			became.cseq = m.cseq
		}
	}
	var sip, deletes verdict
	// The gate reads no request while it holds one. If RTPengine got neither
	// the offer nor a delete, the hold may not have ended, so the gate need not
	// have the delete.
	stuck := wrong != "" && m.held && len(exchanges(r.Backend, e.ID, "offer"))+len(exchanges(r.Backend, e.ID, "delete")) == 0
	switch {
	case !onIt || became.status == 0:
	case stuck && became.status >= 300:
		deletes = r.sentDelete(e, c.Relay, became.status, whole)
	default:
		deletes, notes = r.m14NG(e, became, c, whole)
	}
	if wrong == "" {
		sip = r.m14SIP(e, m, whole)
		ng = verdict{append(ng.fails, deletes.fails...), append(ng.voids, deletes.voids...)}
	} else {
		ng = verdict{fails: deletes.fails}
		if before {
			sip.fails = r.m14SIP(e, m, false).fails
		}
	}
	for _, v := range []*verdict{&placed, &sip, &ng} {
		for _, why := range []string{wrong, unknown, lost} {
			if why != "" {
				v.void("%s", why)
			}
		}
	}
	others, media := run.others(c, t0, m14Length, lost, nil)
	return []g1.Observation{placed.row("m14-placed"), sip.row("m14-sip"), ng.row("m14-ng"), others.row("m14-others")}, append(notes, media...)
}

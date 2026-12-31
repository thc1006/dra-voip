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

package m05

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// unread returns, as voids, why R's journal is not whole, if it is not.
func unread(cut error) []string {
	if cut == nil {
		return nil
	}
	return []string{cut.Error()}
}

// lostReply reports whether R's journal of l may have lost a reply to the
// request id. An unknown outcome may come before a reply.
func lostReply(l gatefault.Late, id any) bool {
	return !g2.ReadToEnd(l.Journal, l.JournalCut) && !slices.ContainsFunc(l.Journal, func(j journal.Record) bool {
		return j.Kind == journal.Reply && j.ID == id
	})
}

// gateRefused reports whether R's gate, in l's messages, refused the
// request under cookie: it answered no copy ok, and one with an error that
// does not leave the outcome unknown.
func gateRefused(l gatefault.Late, cookie string) bool {
	refused := false
	for _, u := range l.Gate {
		c, d, ok := gatefault.Datagram(u.Payload)
		if !ok || c != cookie {
			continue
		}
		if d["result"] == "ok" {
			return false
		}
		why, _ := d["error-reason"].(string)
		refused = refused || d["result"] == "error" && !strings.Contains(why, "outcome unknown")
	}
	return refused
}

// reached returns why c fails unless Kamailio sent R at least one request
// of command for c after td, and R accepted each in its journal records
// and forwarded it once to RTPengine, of l's messages for c. A request
// that a capture of l may have lost is a void, and so is an unknown td. A
// reply that R's journal may have lost is no fail, unless the gate refused
// the request. It voids too when Kamailio gave up on R, as gave says, and
// may for that have sent R none; a request that it sent R2 before that has
// no excuse. It voids as well when no UA of c asked for the request.
func reached(c call, command string, td time.Time, gave giveUp, l gatefault.Late) (fails, voids []string) {
	if td.IsZero() {
		return nil, []string{"no time of R's cutoff is known, so no " + command + " after it either"}
	}
	backend := backendOf(l.Backend, c.ids)
	n := 0
	for _, r := range c.ng["R"] {
		if r.Value["command"] != command || !r.At.After(td) {
			continue
		}
		n++
		id := r.Value["dra-request-id"]
		accepted := slices.ContainsFunc(l.Journal, func(j journal.Record) bool {
			return j.ID == id && j.Result == "ok" && !j.Warning
		})
		if !accepted && (!lostReply(l, id) || gateRefused(l, r.Cookie)) {
			fails = append(fails, fmt.Sprintf("no accepted reply to the %s under cookie %s in R's journal", command, r.Cookie))
		}
		f := g2.Forwards(r, backend)
		if l.BackendErr != nil {
			// Beside missed bytes, a message sent again over TCP may be there twice.
			f = slices.CompactFunc(f, func(a, b int) bool { return backend[a].Cookie == backend[b].Cookie })
		}
		switch {
		case len(f) == 0 && l.BackendErr != nil:
			voids = append(voids, fmt.Sprintf("the %s under cookie %s to R's RTPengine: %v", command, r.Cookie, l.BackendErr))
		case len(f) != 1:
			fails = append(fails, fmt.Sprintf("the %s under cookie %s reached R's RTPengine %d times, want once", command, r.Cookie, len(f)))
		}
	}
	if n > 0 {
		return fails, voids
	}
	none := fmt.Sprintf("no %s of Call-IDs %q from Kamailio to R after the cutoff", command, c.ids)
	switch {
	case l.GateErr != nil:
		return fails, append(voids, fmt.Sprintf("%s: %v", none, l.GateErr))
	case gave.excuses(c.asked(command, td)) && !slices.ContainsFunc(c.ng["R2"], func(r ngstream.Message) bool {
		return r.Value["command"] == command && r.At.After(td) && r.At.Before(gave.at)
	}):
		return fails, append(voids, none+": it gave up on R")
	case c.asked(command, td).IsZero():
		return fails, append(voids, none+": no UA asked for one")
	}
	return append(fails, none), voids
}

// answered judges m05-c2-answer: c2's answer after the cutoff td reached
// R, as reached says, and c2 was not refused. The INVITE timer's 408 is
// not R's. It voids when R did not accept c2, for a refusal that may have
// come of Kamailio giving up on R, and for a journal that is not whole.
func answered(c2 call, td time.Time, gave giveUp, l gatefault.Late) g1.Observation {
	if c2 = c2.on(l.Journal); len(c2.ids) == 0 {
		return g1.NewObservation("m05-c2-answer", nil, []string{"no try of c2 is known that R accepted"})
	}
	fails, voids := reached(c2, "answer", td, gave, l)
	if i := slices.IndexFunc(c2.sip, func(p sipPacket) bool {
		return !p.m.IsRequest && p.m.CSeqMethod == "INVITE" && p.m.Status >= 200
	}); i >= 0 && c2.sip[i].m.Status >= 300 && c2.sip[i].m.Status != 408 {
		why := fmt.Sprintf("c2 was refused with %d", c2.sip[i].m.Status)
		if gave.excuses(c2.sip[i].at) {
			voids = append(voids, why+", and Kamailio gave up on R")
		} else {
			fails = append(fails, why)
		}
	}
	return g1.NewObservation("m05-c2-answer", fails, append(voids, unread(l.JournalCut)...))
}

// refusedN1 judges m05-n1: n1 left no record in R's journal records and
// no message on R's backend connections dirs, and has no try in n1.taken.
// It voids when n1 sent no INVITE, and when its first offer to R, or its
// INVITE without one, did not come after the cutoff td: R may then take n1.
// It voids too for cut, why records are not all. It also fails when bridge
// has more than an NG timeout after n1's INVITE but no offer of n1 to R2, a
// candidate since before the drain, and voids then for lost, why bridge is
// not whole, or for givenUp, the requests to R and R2 that Kamailio gave up
// on: it offers a call to no other relay after that, and sends a relay
// nothing for disabled.
func refusedN1(n1 call, td time.Time, records []journal.Record, cut error, dirs []ngstream.Direction, bridge []capture.UDP, lost error, givenUp map[string][]unanswered) g1.Observation {
	fails, voids := []string(nil), unread(cut)
	at := sent(n1, "INVITE", "")
	if ng := n1.ng["R"]; len(ng) > 0 {
		at = ng[0].At
	}
	switch {
	case td.IsZero():
		return g1.NewObservation("m05-n1", nil, []string{"no time of R's cutoff is known"})
	case !at.IsZero() && !at.After(td):
		return g1.NewObservation("m05-n1", nil, []string{"n1 was not placed after R's admission closed"})
	case at.IsZero():
		voids = append(voids, "the bridge capture has no INVITE of n1")
	case slices.ContainsFunc(n1.ng["R2"], func(m ngstream.Message) bool { return m.Value["command"] == "offer" }):
	case slices.ContainsFunc(givenUp["R"], func(u unanswered) bool {
		id, _ := u.value["call-id"].(string)
		return u.value["command"] == "offer" && slices.Contains(n1.ids, id)
	}):
		voids = append(voids, "R did not answer n1's offer, and Kamailio gave up on R")
	case slices.ContainsFunc(givenUp["R2"], func(u unanswered) bool {
		return !at.Before(u.last) && at.Before(u.last.Add(ngTimeout+disabled))
	}):
		voids = append(voids, "Kamailio gave up on R2 less than a minute before n1")
	case lost != nil:
		voids = append(voids, fmt.Sprintf("no offer of n1 to R2 is seen, and the bridge capture is not whole: %v", lost))
	case !slices.ContainsFunc(bridge, func(u capture.UDP) bool { return u.At.After(at.Add(ngTimeout)) }):
		voids = append(voids, "the bridge capture ends before n1 could be offered to R2")
	default:
		fails = append(fails, "Kamailio sent R2 no offer of n1")
	}
	if slices.ContainsFunc(records, func(r journal.Record) bool { return slices.Contains(n1.ids, r.CallID) }) {
		fails = append(fails, fmt.Sprintf("R's journal has a record of n1, Call-IDs %q", n1.ids))
	}
	if len(n1.taken) > 0 {
		fails = append(fails, fmt.Sprintf("R's gate answered n1's offer ok, Call-IDs %q", n1.taken))
	}
	if m := backendOf(dirs, n1.ids); len(m) > 0 {
		fails = append(fails, "R's connection to RTPengine carries n1 under cookie "+m[0].Cookie)
	}
	return g1.NewObservation("m05-n1", fails, voids)
}

// journaled judges m05-journal: R's journal has an accepted reply to each
// offer and answer that gate, R's gate, answered ok, in l's messages. The
// drain waits for the calls that the journal has. The gate may answer a
// delete ok without a record. A journal that is not whole voids it, and a
// reply that it may have lost is no fail.
func journaled(l gatefault.Late, gate netip.AddrPort) g1.Observation {
	asked := map[string]map[string]any{}
	var fails []string
	for _, u := range l.Gate {
		cookie, d, ok := gatefault.Datagram(u.Payload)
		if !ok {
			continue
		}
		if u.Dst == gate {
			asked[cookie] = d
			continue
		}
		r := asked[cookie]
		if d["result"] != "ok" || r["command"] != "offer" && r["command"] != "answer" {
			continue
		}
		delete(asked, cookie) // a copy of the reply says nothing new
		if !lostReply(l, r["dra-request-id"]) && !slices.ContainsFunc(l.Journal, func(j journal.Record) bool {
			return j.Kind == journal.Reply && j.ID == r["dra-request-id"] && j.Result == "ok"
		}) {
			fails = append(fails, fmt.Sprintf("R's gate accepted the %v of %v under cookie %s, but its journal has no such reply", r["command"], r["call-id"], cookie))
		}
	}
	return g1.NewObservation("m05-journal", fails, unread(l.JournalCut))
}

// dialog judges m05-c1-dialog: c1's offers, answers and delete after the
// cutoff td, those of its hold and resume and its end, reached R, as
// reached says, and Kamailio sent R2 no request of c1. It voids when R did
// not accept c1, and for a journal that is not whole. A request that went
// to R2 once Kamailio gave up on R is a void.
func dialog(c1 call, td time.Time, gave giveUp, l gatefault.Late) g1.Observation {
	if c1 = c1.on(l.Journal); len(c1.ids) == 0 {
		return g1.NewObservation("m05-c1-dialog", nil, []string{"no try of c1 is known that R accepted"})
	}
	var fails, voids []string
	for _, command := range []string{"offer", "answer", "delete"} {
		f, v := reached(c1, command, td, gave, l)
		fails, voids = append(fails, f...), append(voids, v...)
	}
	for _, r := range c1.ng["R2"] {
		s := fmt.Sprintf("Kamailio sent R2 c1's %v under cookie %s", r.Value["command"], r.Cookie)
		if gave.yes && !r.At.Before(gave.at) {
			voids = append(voids, s+": it gave up on R")
		} else {
			fails = append(fails, s)
		}
	}
	return g1.NewObservation("m05-c1-dialog", fails, append(voids, unread(l.JournalCut)...))
}

// replyHeld is the hit that holds the reply to c4's offer past the gate's
// deadline.
const replyHeld = fault.GateOfferReplyHeld + " delay"

// unsettled judges m05-c4: the outcome of c4's offer was unknown, c4 had an
// open tombstone at the cutoff, as gatefault.Tombstoned says, and R's drain
// waited until it was cleared. Kamailio's delete of c4 comes after c3's offer,
// so the gate reads it only once that is released. When held, the reply came
// too late, and it also fails if gate, R's gate, answered the offer ok or R's
// sealed journal does not have the outcome as unknown.
func unsettled(c4 call, l gatefault.Late, gate netip.AddrPort, held bool) g1.Observation {
	ids := accepted(l, "c4")
	if len(ids) == 0 {
		return g1.NewObservation("m05-c4", nil, append(unread(l.JournalCut), "R passed no offer of c4 to RTPengine"))
	}
	id := ids[0]
	fails, voids := gatefault.Tombstoned(id, "released "+fault.GateRequestRead, l, false)
	if held {
		if slices.Contains(answeredOK(c4, l.Gate, gate), id) {
			fails = append(fails, "R's gate answered the offer of "+id+" ok after its deadline")
		}
		offer := slices.IndexFunc(l.Journal, func(r journal.Record) bool { return r.Kind == journal.Request && r.CallID == id })
		unknown := offer >= 0 && slices.ContainsFunc(l.Journal, func(r journal.Record) bool {
			return r.Kind == journal.Unknown && r.CallID == id && r.ID == l.Journal[offer].ID
		})
		if !unknown && slices.ContainsFunc(l.Journal, func(r journal.Record) bool { return r.Kind == journal.Seal }) {
			fails = append(fails, "R's journal does not say that the outcome of "+id+"'s offer is unknown")
		}
	}
	return g1.NewObservation("m05-c4", fails, append(voids, unread(l.JournalCut)...))
}

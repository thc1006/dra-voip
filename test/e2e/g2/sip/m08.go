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

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// m08Status is the final response that the caller of each of M08's calls
// must get. The callee rings in ringing and early, and its caller
// cancels, in early before any response. The callee of busy refuses the
// call, and that of timeout never answers.
var m08Status = map[string]int{"ringing": 487, "busy": 486, "timeout": 408, "early": 487}

// m08Length is how long M08's bystander call is planned to last: past
// timeout's 30 s and the 40 s before the queries.
const m08Length = 2 * time.Minute

// BesideCall is a call that A places to B beside a bystander's. Name says
// which of its case's calls it is, and Unread why files of A and B could
// not be read.
type BesideCall struct {
	Name, ID string
	A, B     UA
	Unread   []string
}

// BesideRun is the evidence of a case whose Calls come and go beside the
// bystander's call of Run, which lasts throughout.
type BesideRun struct {
	Run
	Calls []BesideCall
	// Backend are the messages between the bystander's relay's gate and
	// its RTPengine, and BackendErr why they are not all there.
	Backend    []ngstream.Direction
	BackendErr error
	// RelayClock is how far the clock of the captures on the relay's host may
	// be off the bridge capture's.
	RelayClock time.Duration
	// Gate are the datagrams of that gate's NG port, seen on the relay's
	// host as Backend is, and GateErr why they are not all there.
	Gate    []capture.UDP
	GateErr error
}

const (
	// deleteWithin is how soon after a call's final response Kamailio must
	// have sent the relay its delete.
	deleteWithin = 5 * time.Second
	// goneAfter is how long after its delete's ok a call is queried:
	// RTPengine keeps a deleted session for about 30 s.
	goneAfter = 40 * time.Second
	// endedWithin is how soon after its INVITE every call of M08 and M14 has
	// ended, also by Kamailio's timers of 30 s and 60 s.
	endedWithin = 2 * time.Minute
)

// verdict is why a check fails, and why it is void.
type verdict struct{ fails, voids []string }

func (v *verdict) fail(format string, args ...any) {
	v.fails = append(v.fails, fmt.Sprintf(format, args...))
}
func (v *verdict) void(format string, args ...any) {
	v.voids = append(v.voids, fmt.Sprintf(format, args...))
}

// lack fails for what the evidence does not show, or is void if the
// evidence is not whole.
func (v *verdict) lack(whole bool, format string, args ...any) {
	if whole {
		v.fail(format, args...)
	} else {
		v.void(format, args...)
	}
}

// add adds what w says of call name to v.
func (v *verdict) add(name string, w verdict) {
	for _, why := range w.fails {
		v.fail("%s: %s", name, why)
	}
	for _, why := range w.voids {
		v.void("%s: %s", name, why)
	}
}

func (v verdict) row(kind string) g1.Observation { return g1.NewObservation(kind, v.fails, v.voids) }

// kamailio returns Kamailio's SIP address and that of UA name.
func (r Run) kamailio(name string) (kam, ua netip.AddrPort) {
	u, _ := r.Topology.UA(name)
	return netip.AddrPortFrom(r.Topology.Kamailio.IP, r.Topology.SIPPort), netip.AddrPortFrom(u.IP, r.Topology.SIPPort)
}

// requestOf returns whether a SIP message is a request of method, and
// responseOf whether it is a response to an INVITE with status, or with
// any for 0.
func requestOf(method string) func(sipmsg.Message) bool {
	return func(m sipmsg.Message) bool { return m.IsRequest && m.Method == method }
}

func responseOf(status int) func(sipmsg.Message) bool {
	return func(m sipmsg.Message) bool {
		return !m.IsRequest && m.CSeqMethod == "INVITE" && (status == 0 || m.Status == status)
	}
}

// begun returns why call e is not known to have started after the
// bystander's call c, answered at t0 by ua-a's clock, stood, or "".
func (r Run) begun(e BesideCall, c call, t0 time.Time) string {
	kam, a := r.kamailio(e.A.Name)
	inv, ok := firstSIP(r.Bridge, a, kam, e.ID, requestOf("INVITE"))
	stood, _, answered := established(r.onBridge(c.ID))
	if !answered {
		stood = t0.Add(c.Slack + r.Clock)
	}
	switch {
	case !ok:
		return "no INVITE from " + e.A.Name + " in the bridge capture"
	case !answered && (t0.IsZero() || r.unclocked() != nil):
		return "it is not known when the bystander's call stood"
	case !inv.At.After(stood):
		return "its INVITE came before the bystander's call stood"
	}
	return ""
}

// calleeSent reports whether e's callee sent a response to INVITE cseq that
// is takes, by the bridge capture or, if that is not whole, its sip.log.
func (r Run) calleeSent(e BesideCall, cseq uint32, whole bool, is func(status int) bool) bool {
	kam, b := r.kamailio(e.B.Name)
	_, ok := firstSIP(r.Bridge, b, kam, e.ID, func(m sipmsg.Message) bool {
		return responseOf(0)(m) && m.CSeqNum == cseq && is(m.Status)
	})
	return ok || !whole && slices.ContainsFunc(e.B.SIP, func(l SIPLine) bool {
		return l.Sent && l.Status > 0 && l.Method == "INVITE" && l.CSeq == cseq && is(l.Status)
	})
}

// unanswered reports whether a UA that fell silent explains the final response
// got: none, or Kamailio's 408.
func unanswered(got int) bool { return got == 0 || got == 408 }

// calleeWrong returns why e's callee did not do its part for the caller to
// get want to INVITE cseq: it sent no response status, or none at all for
// 0, or no final response after a CANCEL. It returns "" too where Kamailio
// may be at fault: the INVITE is not known to have reached the callee, or
// the caller got a final response that the callee neither sent nor explains
// by its silence.
func (r Run) calleeWrong(e BesideCall, cseq uint32, status, want int, whole bool) string {
	kam, b := r.kamailio(e.B.Name)
	of := func(method string) func(sipmsg.Message) bool {
		return func(m sipmsg.Message) bool { return requestOf(method)(m) && m.CSeqNum == cseq }
	}
	inv, invited := firstSIP(r.Bridge, kam, b, e.ID, of("INVITE"))
	logged := reached(e.B.SIP, cseq) && !slices.ContainsFunc(e.B.SIP, func(l SIPLine) bool { return l.Missing > 0 })
	if whole && !invited || !whole && !logged {
		return ""
	}
	got := r.callerGot(e, cseq)
	sent := func(status int) bool {
		return r.calleeSent(e, cseq, whole, func(s int) bool { return s == status })
	}
	switch {
	case got != want && !unanswered(got) && !sent(got):
		return ""
	case status == 0 && !r.calleeSent(e, cseq, whole, func(int) bool { return true }):
		return fmt.Sprintf("%s sent no response to INVITE %d", e.B.Name, cseq)
	case status != 0 && !sent(status):
		return fmt.Sprintf("%s sent no %d to INVITE %d", e.B.Name, status, cseq)
	}
	c, canceled := firstSIP(r.Bridge, kam, b, e.ID, of("CANCEL"))
	if canceled && c.Via == inv.Via && !r.calleeSent(e, cseq, whole, func(s int) bool { return s >= 200 }) {
		return fmt.Sprintf("%s sent no final response to INVITE %d after its CANCEL", e.B.Name, cseq)
	}
	return ""
}

// m08Scene returns why the UAs did not make call e the one of its name, or
// "": begun, with its callee's part done, ringing's CANCEL sent after the
// 180 and early's before any response, and no answer from timeout's callee.
// whole is as for answered.
func (r Run) m08Scene(e BesideCall, c call, t0 time.Time, whole bool) string {
	if why := r.begun(e, c, t0); why != "" {
		return why
	}
	kam, a := r.kamailio(e.A.Name)
	_, b := r.kamailio(e.B.Name)
	cancel, canceled := firstSIP(r.Bridge, a, kam, e.ID, requestOf("CANCEL"))
	switch e.Name {
	case "ringing":
		if why := r.calleeWrong(e, 1, 180, 487, whole); why != "" {
			return why
		}
		_, rang := firstSIP(r.Bridge, kam, a, e.ID, responseOf(180))
		if !whole {
			rang = slices.ContainsFunc(e.A.SIP, func(l SIPLine) bool { return !l.Sent && l.Status == 180 })
			canceled = canceled || slices.ContainsFunc(e.A.SIP, func(l SIPLine) bool { return l.Sent && l.Status == 0 && l.Method == "CANCEL" })
		}
		if rang && !canceled && unanswered(r.callerGot(e, 1)) {
			return "no CANCEL from " + e.A.Name + " after the 180"
		}
	case "busy":
		return r.calleeWrong(e, 1, 486, 486, whole)
	case "early":
		got, answered := firstSIP(r.Bridge, kam, a, e.ID, responseOf(0))
		if !canceled || answered && !cancel.At.Before(got.At) {
			return "no CANCEL before Kamailio's first response"
		}
		return r.calleeWrong(e, 1, 0, 487, whole)
	case "timeout":
		if got, answered := firstSIP(r.Bridge, b, kam, e.ID, responseOf(0)); answered {
			return fmt.Sprintf("%s answered %d", e.B.Name, got.Status)
		}
	}
	return ""
}

// tillStop returns r and call e without what e has from the time the driver
// first stopped one of its UAs, which then ends the call itself. early says
// that it is not known to have come after the call should have ended, and
// known is whether what is left is all from before it.
func (r BesideRun) tillStop(e BesideCall) (cut BesideRun, _ BesideCall, early string, known bool) {
	var at time.Time
	for _, u := range []UA{e.A, e.B} {
		if i := slices.IndexFunc(e.Unread, func(why string) bool { return strings.HasPrefix(why, u.Name+"/stopped: ") }); i >= 0 {
			return r, e, e.Unread[i], false
		}
		if !u.Stopped.IsZero() && (at.IsZero() || u.Stopped.Before(at)) {
			at, early = u.Stopped, u.stopped()
		}
	}
	if at.IsZero() {
		return r, e, "", true
	}
	kam, a := r.kamailio(e.A.Name)
	if inv, ok := firstSIP(r.Bridge, a, kam, e.ID, requestOf("INVITE")); ok && at.Sub(inv.At) > endedWithin {
		early = ""
	}
	r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), func(u capture.UDP) bool {
		return !u.At.Before(at) && bytes.Contains(u.Payload, []byte(e.ID))
	})
	for _, u := range []*UA{&e.A, &e.B} {
		u.SIP = slices.DeleteFunc(slices.Clone(u.SIP), func(l SIPLine) bool { return !l.At.Before(at.Add(-r.Clock)) })
	}
	return r, e, early, true
}

// placedBy voids v if the files of e's UAs may lack something.
func (e BesideCall) placedBy(v *verdict) {
	v.voids = append(v.voids, e.Unread...)
	for _, u := range []UA{e.A, e.B} {
		if u.Exit != "0" {
			v.void("%s's sipua exited with %q, want 0", u.Name, u.Exit)
		}
		if !u.Stopped.IsZero() {
			v.void("%s", u.stopped())
		}
	}
}

// callerGot returns the final response that call e's caller got to its
// INVITE cseq, by its sip.log or else by the bridge capture, or 0.
func (r Run) callerGot(e BesideCall, cseq uint32) int {
	if got := final(e.A.SIP, false, cseq).Status; got != 0 {
		return got
	}
	kam, a := r.kamailio(e.A.Name)
	m, _ := firstSIP(r.Bridge, kam, a, e.ID, func(m sipmsg.Message) bool {
		return responseOf(0)(m) && m.CSeqNum == cseq && m.Status >= 200
	})
	return m.Status
}

// answered judges that callerGot has status for call e's INVITE cseq. whole
// is whether the bridge capture has all messages of the call.
func (r Run) answered(v *verdict, e BesideCall, cseq uint32, status int, whole bool) {
	switch got := r.callerGot(e, cseq); got {
	case status:
	case 0:
		v.lack(whole, "%s got no final response to INVITE %d, want %d", e.A.Name, cseq, status)
	default:
		v.fail("%s got %d to INVITE %d, want %d", e.A.Name, got, cseq, status)
	}
}

// endedWith judges that call e's INVITE reached its callee and that its
// caller got status. whole is as for answered.
func (r Run) endedWith(e BesideCall, status int, whole bool) (v verdict) {
	e.placedBy(&v)
	kam, b := r.kamailio(e.B.Name)
	if _, ok := firstSIP(r.Bridge, kam, b, e.ID, requestOf("INVITE")); !ok {
		v.lack(whole, "no INVITE reached %s", e.B.Name)
	}
	r.answered(&v, e, 1, status, whole)
	return v
}

// m08SIP judges the SIP of call e, which is the one of its name. whole is as
// for answered.
func (r Run) m08SIP(e BesideCall, whole bool) verdict {
	v := r.endedWith(e, m08Status[e.Name], whole)
	if e.Name == "ringing" || e.Name == "early" {
		w := r.cancelReached(e, 1, whole)
		v.fails, v.voids = append(v.fails, w.fails...), append(v.voids, w.voids...)
	}
	return v
}

// cancelReached judges that a CANCEL of call e's INVITE cseq reached the
// callee on that INVITE's transaction: a CANCEL has the INVITE's top Via
// (RFC 3261 section 9.1). whole is as for answered.
func (r Run) cancelReached(e BesideCall, cseq uint32, whole bool) (v verdict) {
	kam, b := r.kamailio(e.B.Name)
	of := func(method string) func(sipmsg.Message) bool {
		return func(m sipmsg.Message) bool { return requestOf(method)(m) && m.CSeqNum == cseq }
	}
	inv, invited := firstSIP(r.Bridge, kam, b, e.ID, of("INVITE"))
	c, canceled := firstSIP(r.Bridge, kam, b, e.ID, of("CANCEL"))
	switch {
	case !canceled:
		v.lack(whole, "no CANCEL reached %s", e.B.Name)
	case invited && c.Via != inv.Via:
		v.fail("the CANCEL to %s has Via %q, its INVITE %q", e.B.Name, c.Via, inv.Via)
	}
	return v
}

// besideLost returns why r's bridge capture may lack a message of its calls,
// or "". ua-a's BYE of the bystander's call c comes after all of them.
func (r Run) besideLost(c call) string {
	kam, a := r.kamailio(r.A.Name)
	if _, ok := firstSIP(r.Bridge, a, kam, c.ID, requestOf("BYE")); !ok {
		return cmp.Or(c.Lost, r.Stopped, "the bridge capture has no BYE from "+r.A.Name)
	}
	return c.Lost
}

// M08 judges a run of M08: beside a bystander's call, four calls on its
// relay end before an answer, each with its final response, and the
// pending delete clears each from RTPengine and no other. A call that is
// not the one of its name is void in the checks of it. notes say when each
// call was queried, and what the case records of the bystander's media.
func M08(r BesideRun) (obs []g1.Observation, notes []string) {
	r.Run = r.untilStop(m08Length)
	t0, _, c := r.setUp(m08Length)
	lost := r.besideLost(c)
	var missing []string
	for name := range m08Status {
		if n := len(slices.DeleteFunc(slices.Clone(r.Calls), func(e BesideCall) bool { return e.Name != name })); n != 1 {
			missing = append(missing, fmt.Sprintf("the run has %d calls %s, want one", n, name))
		}
	}
	slices.Sort(missing)
	sip, deletes, gone := verdict{voids: slices.Clone(missing)}, verdict{voids: slices.Clone(missing)}, verdict{voids: slices.Clone(missing)}
	whole := lost == ""
	if !whole {
		sip.void("%s", lost)
		deletes.void("%s", lost)
	}
	for _, e := range r.Calls {
		r, e, early, known := r.tillStop(e)
		whole := whole && early == ""
		scene := r.m08Scene(e, c, t0, whole)
		if why := cmp.Or(early, scene); why != "" {
			for _, v := range []*verdict{&sip, &deletes, &gone} {
				v.void("%s: %s", e.Name, why)
			}
			// A stop does not excuse what was wrong before it.
			if known && scene == "" {
				sip.add(e.Name, verdict{fails: r.m08SIP(e, false).fails})
			}
			// What is wrong with the delete is so however the call ended.
			if got := r.callerGot(e, 1); got >= 300 {
				if _, onIt := r.offered(e.ID, c, whole); onIt {
					deletes.add(e.Name, verdict{fails: r.endedDelete(e, c.Relay, got, whole).fails})
					v, _ := r.gone(e.ID)
					gone.add(e.Name, verdict{fails: v.fails})
				}
			}
			continue
		}
		sip.add(e.Name, r.m08SIP(e, whole))
		v, onIt := r.offered(e.ID, c, whole)
		deletes.add(e.Name, v)
		if !onIt {
			gone.void("%s: it is not known to have been on the bystander's relay", e.Name)
			continue
		}
		deletes.add(e.Name, r.endedDelete(e, c.Relay, m08Status[e.Name], whole))
		v, note := r.gone(e.ID)
		gone.add(e.Name, v)
		notes = append(notes, e.Name+": "+note)
	}
	others, media := r.others(c, t0, m08Length, lost, missing)
	return []g1.Observation{sip.row("m08-sip"), deletes.row("m08-delete"), gone.row("m08-gone"), others.row("m08-others")}, append(notes, media...)
}

// exchange is a request the gate sent RTPengine, and the reply, if any.
type exchange struct{ req, reply ngstream.Message }

// exchanges returns the exchanges of cmd for call callID in backend.
func exchanges(backend []ngstream.Direction, callID, cmd string) []exchange {
	var all []ngstream.Message
	for _, d := range backend {
		all = append(all, d.Messages...)
	}
	var out []exchange
	for _, m := range all {
		if ngString(m, "command") != cmd || ngString(m, "call-id") != callID {
			continue
		}
		e := exchange{req: m}
		if i := slices.IndexFunc(all, func(r ngstream.Message) bool { return r.Cookie == m.Cookie && ngString(r, "result") != "" }); i >= 0 {
			e.reply = all[i]
		}
		out = append(out, e)
	}
	return out
}

// offered judges that Kamailio offered call callID to the relay of the
// bystander's call c and to no other. onIt is whether that relay got it.
func (r Run) offered(callID string, c call, whole bool) (v verdict, onIt bool) {
	if c.Lacks != "" {
		v.void("the bystander's relay is not known: %s", c.Lacks)
		return v, false
	}
	var to []string
	for _, relay := range r.Topology.Relays {
		reqs, err := requests(r.Bridge, r.Topology.Kamailio.IP, netip.AddrPortFrom(relay.IP, relay.NGPort), callID)
		if err != nil {
			v.void("the bridge capture: %v", err)
			whole = false
		}
		if slices.ContainsFunc(reqs, func(m ngstream.Message) bool { return ngString(m, "command") == "offer" }) {
			to = append(to, relay.Name)
		}
	}
	onIt = slices.Contains(to, c.Relay.Name)
	if len(to) == 0 {
		v.lack(whole, "no relay got an offer")
	} else if !onIt || len(to) > 1 {
		v.void("its offer went to %v, the bystander's to %s", to, c.Relay.Name)
	}
	return v, onIt
}

// pendingID is the request ID of g2.cfg's route[KEEP_DELETE] for the delete
// of call callID at relay.
func pendingID(callID string, relay topology.Relay) string {
	return requestPrefix(callID, 1) + fmt.Sprintf("%d-d", relay.SetID)
}

// sentDelete judges that Kamailio sent relay, which got its offer, the
// delete of call e, soon after its final response, status: one of the whole
// call, under pendingID and the offer's from-tag, Claim UID and epoch. A
// delete sent again has the same ID.
func (r Run) sentDelete(e BesideCall, relay topology.Relay, status int, whole bool) (v verdict) {
	kam, a := r.kamailio(e.A.Name)
	reqs, err := requests(r.Bridge, kam.Addr(), netip.AddrPortFrom(relay.IP, relay.NGPort), e.ID)
	first := func(cmd string) int {
		return slices.IndexFunc(reqs, func(m ngstream.Message) bool { return ngString(m, "command") == cmd })
	}
	id := pendingID(e.ID, relay)
	if i := first("delete"); i < 0 {
		v.lack(whole && err == nil, "Kamailio sent no delete")
	} else {
		offer, del := reqs[first("offer")], reqs[i]
		for _, d := range reqs[i:] {
			if got := ngString(d, "dra-request-id"); ngString(d, "command") == "delete" && got != id {
				v.fail("a delete has request ID %q, want %q", got, id)
			}
		}
		for _, k := range []string{"from-tag", "dra-claim-uid", "dra-relay-epoch"} {
			if got, want := ngString(del, k), ngString(offer, k); got != want {
				v.fail("the delete has %s %q, the offer %q", k, got, want)
			}
		}
		for _, k := range []string{"via-branch", "to-tag"} {
			if got, ok := del.Value[k]; ok {
				v.fail("the delete has %s %q, so it may leave the call's other branches", k, got)
			}
		}
		end, ok := firstSIP(r.Bridge, kam, a, e.ID, responseOf(status))
		if d := del.At.Sub(end.At); !ok {
			v.void("the bridge capture has no %d to count the delete from", status)
		} else if d > deleteWithin {
			v.fail("the delete came %v after the final response, want at most %v", d, deleteWithin)
		}
	}
	return v
}

// endedDelete judges sentDelete, and that the gate and RTPengine accepted
// the delete.
func (r BesideRun) endedDelete(e BesideCall, relay topology.Relay, status int, whole bool) (v verdict) {
	v = r.sentDelete(e, relay, status, whole)
	if records, kept := r.Journals[relay.Name]; !kept {
		v.voids = append(v.voids, r.unread("journals/"+relay.Name+".journal")...)
		v.void("no journal of %s", relay.Name)
	} else if !replied(records, pendingID(e.ID, relay)) {
		v.fail("the relay's journal has no ok reply to the delete")
	}
	if r.deletedAt(e.ID).IsZero() {
		v.lack(r.BackendErr == nil, "RTPengine did not accept the delete")
	}
	r.backendLost(&v)
	return v
}

// backendLost voids v if the backend capture is not whole.
func (r BesideRun) backendLost(v *verdict) {
	if r.BackendErr != nil {
		v.void("the capture of the gate's connection to RTPengine: %v", r.BackendErr)
	}
}

// deletedAt returns when RTPengine first accepted a delete of call callID,
// or the zero time.
func (r BesideRun) deletedAt(callID string) time.Time {
	for _, x := range exchanges(r.Backend, callID, "delete") {
		if ngString(x.reply, "result") == "ok" {
			return x.reply.At
		}
	}
	return time.Time{}
}

// unknownCall is RTPengine's error-reason for a call it does not have.
const unknownCall = "Unknown call-id"

// gone judges that RTPengine no longer had call callID at the last query
// for it. note says how long after the delete's ok the gate sent that
// query, by the backend capture's clock.
func (r BesideRun) gone(callID string) (v verdict, note string) {
	r.backendLost(&v)
	at, qs := r.deletedAt(callID), exchanges(r.Backend, callID, "query")
	if at.IsZero() {
		v.void("no delete that RTPengine accepted to count from")
		return v, "no delete accepted"
	}
	if len(qs) == 0 {
		v.void("no query reached RTPengine")
		return v, "not queried"
	}
	q := qs[len(qs)-1]
	after := q.req.At.Sub(at)
	note = fmt.Sprintf("queried %v after the delete's ok", after)
	switch result, reason := ngString(q.reply, "result"), ngString(q.reply, "error-reason"); {
	case after < goneAfter:
		v.void("%s, want at least %v", note, goneAfter)
	case result == "ok":
		v.fail("%s, RTPengine still had the session", note)
	case reason != unknownCall:
		v.void("%s, RTPengine replied %q %q", note, result, reason)
	}
	return v, note
}

// others judges that no delete reached a call other than r's Calls, and
// that the bystander's call c, answered at t0, went on for length, until
// ua-a's BYE: no delete, media heard both ways, stillThere, and its relay's
// block not quarantined. missing says which calls r lacks. notes are of the media.
func (r BesideRun) others(c call, t0 time.Time, length time.Duration, lost string, missing []string) (v verdict, notes []string) {
	kam, a := r.kamailio(r.A.Name)
	bye, ok := firstSIP(r.Bridge, a, kam, c.ID, requestOf("BYE"))
	end := bye.At
	if i := slices.IndexFunc(r.A.SIP, func(l SIPLine) bool { return l.Sent && l.Status == 0 && l.Method == "BYE" }); !ok && i >= 0 {
		end = r.A.SIP[i].At.Add(-r.Clock)
	}
	if !ok && r.Stopped != "" {
		end = r.Stop
		v.void("%s", r.Stopped)
	}
	if end.IsZero() {
		v.void("it is not known when %s sent its BYE", r.A.Name)
	}
	// Any message the capture lost may be a delete.
	if lost != "" {
		v.void("%s", lost)
	}
	v.fails = append(v.fails, r.wrongEnd(c, t0, length)...)
	// Else a delete of an unknown call may be of a call that may have one.
	all := c.ID != "" && missing == nil && !slices.ContainsFunc(r.Calls, func(e BesideCall) bool { return e.ID == "" })
	for _, gate := range r.gates() {
		reqs, err := gateRequests(r.Bridge, kam.Addr(), gate)
		if err != nil {
			v.void("the bridge capture: %v", err)
		}
		for _, m := range reqs {
			id := ngString(m, "call-id")
			if ngString(m, "command") != "delete" || slices.ContainsFunc(r.Calls, func(e BesideCall) bool { return e.ID == id }) {
				continue
			}
			known := all
			if id == c.ID {
				if known = !end.IsZero(); known && !m.At.Before(end) {
					continue
				}
			}
			v.lack(known, "a delete of call %s at %s", id, m.At.Format("15:04:05.000"))
		}
	}
	v.voids = append(v.voids, missing...)
	r.stillThere(&v, c, end)
	if !end.IsZero() {
		went := end.Sub(t0)
		if at, _, answered := established(r.onBridge(c.ID)); (ok || r.Stopped != "") && answered {
			went = end.Sub(at)
		} else if r.unclocked() != nil {
			went = length
		}
		var fails, voids []string
		fails, voids, notes = r.callMedia(c, t0, went)
		v.fails, v.voids = append(v.fails, fails...), append(v.voids, voids...)
	}
	fails, voids := r.kept(c)
	v.fails, v.voids = append(v.fails, fails...), append(v.voids, voids...)
	return v, notes
}

// stillThere judges that RTPengine had the bystander's call c at each query
// for it before end, its BYE, the last of them after the queries for r's
// Calls. Where the clocks do not tell which came first, a query before the
// first delete of c at RTPengine is one before the BYE.
func (r BesideRun) stillThere(v *verdict, c call, end time.Time) {
	r.backendLost(v)
	var last time.Time
	for _, d := range r.Backend {
		for _, m := range d.Messages {
			if m.At.After(last) && slices.ContainsFunc(r.Calls, func(e BesideCall) bool { return e.ID == ngString(m, "call-id") }) {
				last = m.At
			}
		}
	}
	deletes := exchanges(r.Backend, c.ID, "delete")
	found, gone := false, false
	for _, x := range exchanges(r.Backend, c.ID, "query") {
		undeleted := r.BackendErr == nil && (len(deletes) == 0 || x.req.At.Before(deletes[0].req.At))
		if at := x.req.At; !at.Before(end.Add(-r.RelayClock)) && (!undeleted || !at.Before(end.Add(r.RelayClock))) {
			continue
		}
		if ngString(x.reply, "error-reason") == unknownCall {
			gone = true
			v.fail("RTPengine did not have the bystander's call at %s", x.req.At.Format("15:04:05.000"))
		}
		found = found || ngString(x.reply, "result") == "ok" && !last.IsZero() && x.req.At.After(last)
	}
	if !found && !gone {
		v.void("no query after the other calls' last request found the bystander's call")
		v.voids = append(v.voids, r.unread(relayClock)...)
	}
}

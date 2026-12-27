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
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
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
}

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
// bystander's call c, answered at t0, stood, or "".
func (r Run) begun(e BesideCall, c call, t0 time.Time) string {
	kam, a := r.kamailio(e.A.Name)
	inv, ok := firstSIP(r.Bridge, a, kam, e.ID, requestOf("INVITE"))
	switch {
	case !ok:
		return "no INVITE from " + e.A.Name + " in the bridge capture"
	case t0.IsZero():
		return "it is not known when the bystander's call stood"
	case !inv.At.After(t0.Add(c.Slack)):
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

// placedBy voids v if the files of e's UAs may lack something.
func (e BesideCall) placedBy(v *verdict) {
	v.voids = append(v.voids, e.Unread...)
	for _, u := range []UA{e.A, e.B} {
		if u.Exit != "0" {
			v.void("%s's sipua exited with %q, want 0", u.Name, u.Exit)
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
		return cmp.Or(c.Lost, "the bridge capture has no BYE from "+r.A.Name)
	}
	return c.Lost
}

// M08 judges a run of M08: beside a bystander's call, four calls on its
// relay end before an answer, each with its final response. A call that is
// not the one of its name is void.
func M08(r BesideRun) []g1.Observation {
	t0, _, c := r.setUp(m08Length)
	lost := r.besideLost(c)
	var missing []string
	for name := range m08Status {
		if n := len(slices.DeleteFunc(slices.Clone(r.Calls), func(e BesideCall) bool { return e.Name != name })); n != 1 {
			missing = append(missing, fmt.Sprintf("the run has %d calls %s, want one", n, name))
		}
	}
	slices.Sort(missing)
	sip := verdict{voids: missing}
	whole := lost == ""
	if !whole {
		sip.void("%s", lost)
	}
	for _, e := range r.Calls {
		if why := r.m08Scene(e, c, t0, whole); why != "" {
			sip.void("%s: %s", e.Name, why)
			continue
		}
		sip.add(e.Name, r.endedWith(e, m08Status[e.Name], whole))
		if e.Name == "ringing" || e.Name == "early" {
			sip.add(e.Name, r.cancelReached(e, 1, whole))
		}
	}
	return []g1.Observation{sip.row("m08-sip")}
}

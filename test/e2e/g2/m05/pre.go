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
	"bytes"
	"cmp"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// The bounds of the schedule: c5's BYE comes at most byeBound before the
// cutoff, inside RTPengine's 30 s delete delay. c2's INVITE gets its final
// response within c2Bound, 20 s less than tm's fr_inv_timer in g2.cfg,
// which ends it with a 408.
const (
	byeBound = 25 * time.Second
	c2Bound  = 100 * time.Second
)

// step is one step of the schedule, as the driver's trigger log has it:
// when the driver saw its trigger and when it acted.
type step struct {
	trigger, action time.Time
}

// scheduleSteps is the schedule's length. c3's INVITE is step 5's action.
// Step 8's trigger is the end of the calls, and its action the end of the
// driver's wait for R's end.
const scheduleSteps = 8

// steps returns the steps of the driver's trigger log, which has the
// format of hold.log: "trigger N" when the driver saw step N's trigger
// and "action N" when it acted, each maybe followed by a note. The list
// ends before the first step without both lines.
func steps(log []gatefault.HoldEvent) []step {
	var s []step
	for i := range scheduleSteps {
		trigger, ok1 := gatefault.At(log, fmt.Sprintf("trigger %d", i+1))
		action, ok2 := gatefault.At(log, fmt.Sprintf("action %d", i+1))
		if !ok1 || !ok2 {
			break
		}
		s = append(s, step{trigger, action})
	}
	return s
}

// schedule judges m05-schedule: each step acted after its trigger, which
// came after the step before acted, and c2, c3 and c5 came at the times of
// timeC2, timeC3 and timeC5, with td the cutoff. Its void hides no other
// row's fail. The times of a call that R's journal records do not show as
// accepted are not judged: placement voids. With lost, the capture is not
// whole, and captures voids the run for a message it lacks.
func schedule(steps []step, cs map[string]call, records []journal.Record, td time.Time, lost bool) g1.Observation {
	var voids []string
	if len(steps) != scheduleSteps {
		voids = append(voids, fmt.Sprintf("the trigger log has %d steps, want %d", len(steps), scheduleSteps))
	}
	for i, s := range steps {
		if s.action.Before(s.trigger) || i > 0 && s.trigger.Before(steps[i-1].action) {
			voids = append(voids, fmt.Sprintf("step %d acted at %s on a trigger at %s, out of order", i+1, s.action.Format(time.RFC3339Nano), s.trigger.Format(time.RFC3339Nano)))
		}
	}
	if len(cs["c2"].on(records).ids) > 0 {
		voids = append(voids, timeC2(cs["c2"], td, lost)...)
	}
	voids = append(voids, timeC3(cs["c3"], lost)...)
	if len(cs["c5"].on(records).ids) > 0 {
		voids = append(voids, timeC5(cs["c5"], td, lost)...)
	}
	return g1.NewObservation("m05-schedule", nil, voids)
}

// timeC2 returns why c2 did not come in time: it did not ring at td, or
// the INVITE timer ended it, or its answer came c2Bound or more after its
// INVITE. Another refusal is m05-c2-answer's. Without a td, only the timer
// and the bound are judged.
func timeC2(c2 call, td time.Time, lost bool) (voids []string) {
	ringing := td.IsZero() || lost
	for _, p := range c2.sip {
		if p.m.IsRequest || p.m.CSeqMethod != "INVITE" {
			continue
		}
		ringing = ringing || p.m.Status == 180 && p.at.Before(td)
		if p.m.Status < 200 {
			continue
		}
		switch d := p.at.Sub(sent(c2, "INVITE", "")); {
		case p.m.Status >= 300 && p.m.Status != 408:
			return nil
		case p.m.Status == 408 || p.at.Before(td):
			voids = append(voids, fmt.Sprintf("c2 was not ringing until its answer: it got %d after %v", p.m.Status, d))
		case d >= c2Bound:
			voids = append(voids, fmt.Sprintf("c2's INVITE got its final response %d after %v, not within %v", p.m.Status, d, c2Bound))
		}
		break
	}
	if !ringing {
		voids = append(voids, "c2 was not ringing at the cutoff: no 180")
	}
	return voids
}

// timeC3 returns why c3 did not land on R, if so.
func timeC3(c3 call, lost bool) []string {
	if !c3.landed() && !lost {
		return []string{fmt.Sprintf("c3 did not land on R: Call-IDs %q", c3.ids)}
	}
	return nil
}

// timeC5 returns why RTPengine may not have had c5 when the drain began at
// td: c5 sent no BYE, or sent it more than byeBound before.
func timeC5(c5 call, td time.Time, lost bool) []string {
	switch bye := sent(c5, "BYE", ""); {
	case bye.IsZero() && lost:
	case bye.IsZero():
		return []string{"c5's BYE is not in the bridge capture"}
	case bye.Before(td.Add(-byeBound)):
		return []string{fmt.Sprintf("c5's BYE at %s is not within %v before the cutoff at %s", bye.Format(time.RFC3339Nano), byeBound, td.Format(time.RFC3339Nano))}
	}
	return nil
}

// landed reports whether Kamailio offered the last try of c to R.
func (c call) landed() bool {
	return slices.ContainsFunc(c.ng["R"], func(m ngstream.Message) bool {
		return m.Value["command"] == "offer" && m.Value["call-id"] == c.ids[len(c.ids)-1]
	})
}

// captures judges m05-captures: the captures of l are whole. Its void
// does not decide the run alone, for what they do show may fail it.
func captures(l gatefault.Late) g1.Observation {
	var voids []string
	for _, err := range []error{l.GateErr, l.BackendErr} {
		if err != nil {
			voids = append(voids, "captures: "+err.Error())
		}
	}
	return g1.NewObservation("m05-captures", nil, voids)
}

// files judges m05-files: each file of dir that the judge can do without
// was read. errs are why not.
func files(dir string, errs ...error) g1.Observation {
	var voids []string
	for _, err := range errs {
		if err != nil {
			voids = append(voids, g0a.MaskText(dir, err.Error()))
		}
	}
	return g1.NewObservation("m05-files", nil, voids)
}

// sent returns when c's first request of method was captured, of Call-ID
// id when id is set, or the zero time.
func sent(c call, method, id string) time.Time {
	for _, p := range c.sip {
		if p.m.Method == method && (id == "" || p.m.CallID == id) {
			return p.at
		}
	}
	return time.Time{}
}

// timeoutLine is what Kamailio logs as it disables a relay for 60 s (g2.cfg).
var timeoutLine = regexp.MustCompile(`send_rtpp_command\(\): timeout waiting reply for command "[^"]*" from RTPEngine <udp:([^>]+)>`)

// ngTimeout is how long Kamailio waits for the reply to each copy of a
// request (rtpengine_tout_ms in g2.cfg).
const ngTimeout = time.Second

// disabled is how long Kamailio sends nothing to a relay that it gave up on
// (rtpengine_disable_tout in g2.cfg).
const disabled = time.Minute

// timeouts returns how often Kamailio's log says it gave up on R's gate.
func timeouts(kamailioLog []byte, gate netip.AddrPort) int {
	n := 0
	for line := range bytes.Lines(kamailioLog) {
		if m := timeoutLine.FindSubmatch(line); m != nil && string(m[1]) == gate.String() {
			n++
		}
	}
	return n
}

// unanswered is a request that R's gate did not answer within ngTimeout of
// its last copy.
type unanswered struct {
	first, last time.Time
	value       map[string]any
	answer      time.Time // the zero time for none
}

// executorCookie matches the executor's pings; Kamailio's have an underscore.
var executorCookie = regexp.MustCompile(`^[A-Z2-7]{26}$`)

// unansweredBy returns the requests of Kamailio in udps that gate left
// unanswered.
func unansweredBy(gate netip.AddrPort, udps []capture.UDP) []unanswered {
	reqs := map[string]*unanswered{}
	var cookies []string
	for _, u := range udps {
		cookie, d, ok := gatefault.Datagram(u.Payload)
		if !ok || u.Dst != gate || executorCookie.MatchString(cookie) {
			continue
		}
		if reqs[cookie] == nil {
			reqs[cookie] = &unanswered{first: u.At, value: d}
			cookies = append(cookies, cookie)
		}
		reqs[cookie].last = u.At
	}
	var late []unanswered
	for _, cookie := range cookies {
		r := *reqs[cookie]
		if a := answers(udps, gate, cookie); len(a) > 0 {
			r.answer = a[0].At
		}
		if r.answer.IsZero() || r.answer.After(r.last.Add(ngTimeout)) {
			late = append(late, r)
		}
	}
	return late
}

// giveUp is the first time that Kamailio gave up on R: at is when, and
// asked is when it first sent a request that R left unanswered. Both are
// zero when the capture does not show them.
type giveUp struct {
	yes       bool
	asked, at time.Time
}

// firstGiveUp returns the first of the n times that Kamailio's log says it
// gave up on R, which left reqs unanswered.
func firstGiveUp(n int, reqs []unanswered) giveUp {
	g := giveUp{yes: n > 0}
	if n == 0 || len(reqs) < n {
		return g
	}
	byFirst := func(a, b unanswered) int { return a.first.Compare(b.first) }
	byLast := func(a, b unanswered) int { return a.last.Compare(b.last) }
	g.asked, g.at = slices.MinFunc(reqs, byFirst).first, slices.MinFunc(reqs, byLast).last.Add(ngTimeout)
	return g
}

// excuses reports whether Kamailio may have kept from R what a UA asked
// for at t, or never if t is zero. While it waits for R, the UA's message
// may wait too, so only one from before that wait was due at R.
func (g giveUp) excuses(t time.Time) bool {
	return g.yes && (t.IsZero() || !t.Before(g.asked))
}

// stall judges m05-stall: Kamailio did not give up on R's gate, as its log
// says n times. unread is why that log is missing or not whole. The void
// has each of reqs, which the gate left unanswered, and says whether that
// came of the hold of c3's offer, which M05 makes, or of R. It hides no
// other row's fail.
func stall(n int, reqs []unanswered, l gatefault.Late, unread error) g1.Observation {
	if unread != nil && n == 0 {
		return g1.NewObservation("m05-stall", nil, []string{"no whole log of Kamailio says how often it gave up on R"})
	}
	if n == 0 {
		return g1.NewObservation("m05-stall", nil, nil)
	}
	hit, held := gatefault.At(l.Hold, "hit "+fault.GateRequestRead)
	released, _ := gatefault.At(l.Hold, "released "+fault.GateRequestRead)
	var voids []string
	for _, r := range reqs {
		whose, answer := "R", "never"
		if !held {
			whose = "R, or a hold whose hit hold.log lacks"
		} else if !r.first.Add(ngTimeout).Before(hit) && !r.last.Add(ngTimeout).After(released) {
			whose = "environment, the hold of c3's offer"
		}
		if !r.answer.IsZero() {
			answer = "at " + r.answer.Format(time.RFC3339Nano)
		}
		journaled := slices.ContainsFunc(l.Journal, func(j journal.Record) bool { return j.ID != "" && j.ID == r.value["dra-request-id"] })
		voids = append(voids, fmt.Sprintf("%s: Kamailio gave up on the %v of %v, which reached R from %s to %s; R answered %s; in R's journal: %t",
			whose, r.value["command"], r.value["call-id"], r.first.Format(time.RFC3339Nano), r.last.Format(time.RFC3339Nano), answer, journaled))
	}
	if len(reqs) < n {
		voids = append(voids, fmt.Sprintf("environment: Kamailio gave up on R %d times, but the capture has %d requests that R did not answer in time", n, len(reqs)))
	}
	return g1.NewObservation("m05-stall", nil, voids)
}

// cutoff judges m05-cutoff: R's admission closed at td, after the hold
// helper's hit of c3's offer and before its release. Its void does not
// hide another row's fail: only m05-c3-refused needs the hold.
func cutoff(hold []gatefault.HoldEvent, td time.Time) g1.Observation {
	var voids []string
	hit, ok1 := gatefault.At(hold, "hit "+fault.GateRequestRead)
	released, ok2 := gatefault.At(hold, "released "+fault.GateRequestRead)
	if !ok1 || !ok2 || !hit.Before(td) || !td.Before(released) {
		voids = append(voids, fmt.Sprintf("admission closed at %s, not inside the hold of c3's offer from %s to %s",
			td.Format(time.RFC3339Nano), hit.Format(time.RFC3339Nano), released.Format(time.RFC3339Nano)))
	}
	return g1.NewObservation("m05-cutoff", nil, voids)
}

// placement judges m05-placement: R accepted c1, c2 and c5 by l's journal.
// Its void says whether the environment kept a call from R's gate, or R
// had its offer and did not accept it, and hides no other row's fail. For
// a journal that was not read to its end, it says why instead. A call that
// l's capture lacks is no void when it is not whole.
func placement(cs map[string]call, l gatefault.Late, gate netip.AddrPort) g1.Observation {
	var voids []string
	for _, name := range []string{"c1", "c2", "c5"} {
		c := cs[name]
		if l.GateErr != nil && len(c.ids) == 0 || len(c.on(l.Journal).ids) > 0 {
			continue
		}
		var got []string
		for _, m := range c.ng["R"] {
			if m.Value["command"] != "offer" {
				continue
			}
			got = append(got, fmt.Sprintf("offer of %v at %s", m.Value["call-id"], m.At.Format(time.RFC3339Nano)))
			for _, a := range answers(l.Gate, gate, m.Cookie) {
				got = append(got, fmt.Sprintf("its gate answered %v", a.Value))
			}
			for _, r := range l.Journal {
				if r.Kind != journal.Request && r.ID != "" && r.ID == m.Value["dra-request-id"] {
					got = append(got, fmt.Sprintf("its journal has the outcome %q", cmp.Or(r.Result, "unknown")))
				}
			}
		}
		switch {
		case len(got) > 0:
			voids = append(voids, fmt.Sprintf("R: it did not accept %s: %s", name, strings.Join(got, "; ")))
		case l.GateErr != nil:
			voids = append(voids, fmt.Sprintf("no offer of %s to R in a capture that is not whole, Call-IDs %q", name, c.ids))
		default:
			voids = append(voids, fmt.Sprintf("environment: Kamailio sent R no offer of %s, Call-IDs %q", name, c.ids))
		}
	}
	if len(voids) > 0 && !g2.ReadToEnd(l.Journal, l.JournalCut) {
		voids = unread(l.JournalCut)
	}
	return g1.NewObservation("m05-placement", nil, voids)
}

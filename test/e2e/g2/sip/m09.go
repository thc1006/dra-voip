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
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// m09Length is how long M09-MVP's call lasts from t0.
const m09Length = 50 * time.Second

// m09Moved are the CSeqs of ua-a's hold and resume, and m09Refused those
// of its codec change and added video. sipua counts from 1.
var m09Moved, m09Refused = []uint32{2, 3}, []uint32{4, 5}

// redirected returns why a and b, ua-a's and ua-b's sip.log, do not show
// ua-a's re-INVITEs cs reach ua-b and get 200. lacksA and lacksB say what
// is not in a and b.
func redirected(a, b []SIPLine, cs []uint32) (fails, lacksA, lacksB []string) {
	for _, c := range cs {
		if !reached(b, c) {
			lacksB = append(lacksB, fmt.Sprintf("re-INVITE %d did not reach ua-b", c))
		} else if final(b, true, c).Status == 0 {
			lacksB = append(lacksB, fmt.Sprintf("ua-b sent no final response to re-INVITE %d", c))
		}
		switch got := final(a, false, c); got.Status {
		case 200:
		case 0:
			lacksA = append(lacksA, fmt.Sprintf("ua-a got no final response to re-INVITE %d", c))
		default:
			fails = append(fails, fmt.Sprintf("ua-a got %q to re-INVITE %d, want 200", got.Start, c))
		}
	}
	return fails, lacksA, lacksB
}

// exchanged returns why reqs, the NG requests of call callID to its
// relay, do not hold one offer and then one answer for each re-INVITE of
// cs, a resend counted once, that the relay's journal, records, shows
// accepted if it was kept; missing names the requests that reqs lacks.
func exchanged(reqs []ngstream.Message, records []journal.Record, kept bool, callID string, cs []uint32) (fails, missing []string) {
	for _, c := range cs {
		var order []string
		for _, cmd := range []string{"offer", "answer"} {
			var ids []string
			for _, r := range reqs {
				id := ngString(r, "dra-request-id")
				if ngString(r, "command") == cmd && strings.HasPrefix(id, requestPrefix(callID, c)) && !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
			switch {
			case len(ids) == 0:
				missing = append(missing, fmt.Sprintf("re-INVITE %d: no %s", c, cmd))
				continue
			case len(ids) > 1:
				fails = append(fails, fmt.Sprintf("re-INVITE %d: %ss %q, want one", c, cmd, ids))
			case kept && !replied(records, ids[0]):
				fails = append(fails, fmt.Sprintf("re-INVITE %d: the relay did not accept the %s %s", c, cmd, ids[0]))
			}
			order = append(order, ids[0])
		}
		first := func(id string) int {
			return slices.IndexFunc(reqs, func(r ngstream.Message) bool { return ngString(r, "dra-request-id") == id })
		}
		if len(order) == 2 && first(order[1]) < first(order[0]) {
			fails = append(fails, fmt.Sprintf("re-INVITE %d: its answer came before its offer", c))
		}
	}
	return fails, missing
}

// quiet returns why ua-b sent media, out, while it was on hold: from its
// 200 to ua-a's hold, in b, its sip.log, until it got the resume.
func quiet(b []SIPLine, out []Packet) (fails, voids []string) {
	hold, resume := m09Moved[0], m09Moved[1]
	from := final(b, true, hold).At
	i := slices.IndexFunc(b, func(l SIPLine) bool { return !l.Sent && l.Status == 0 && l.Method == "INVITE" && l.CSeq == resume })
	if from.IsZero() || i < 0 {
		return nil, []string{"ua-b's sip.log does not show when its hold began and ended"}
	}
	n := 0
	for _, p := range out {
		if p.At.After(from) && p.At.Before(b[i].At) {
			n++
		}
	}
	if n > 0 {
		fails = []string{fmt.Sprintf("ua-b sent %d packets while it was on hold", n)}
	}
	return fails, nil
}

// aroundHold returns the parts of w in which ua-a hears ua-b, by the clock of
// a, ua-a's messages: until early before it sent the hold, if a is known to
// have the first copy of that, and from a second after the 200 to the resume.
// why says what of w is not judged.
func aroundHold(w window, a []SIPLine, known bool, early time.Duration) (until, after window, why []string) {
	part := func(from, to time.Time) window {
		if w.from.IsZero() || !from.Before(to) {
			why = append(why, "no time to judge ua-b's media in")
			return window{}
		}
		return window{from, to}
	}
	if i := slices.IndexFunc(a, func(l SIPLine) bool { return l.Sent && l.Status == 0 && l.Method == "INVITE" && l.CSeq == m09Moved[0] }); i < 0 || !known {
		why = append(why, "it is not known when ua-a sent the hold")
	} else {
		until = part(w.from, a[i].At.Add(-early))
	}
	if got := final(a, false, m09Moved[1]); got.Status != 200 {
		why = append(why, "ua-a got no 200 to the resume, so no window follows it")
	} else {
		after = part(got.At.Add(time.Second), w.to)
	}
	if slices.ContainsFunc(a, func(l SIPLine) bool { return l.Sent && l.Method == "INVITE" && l.At.After(w.to.Add(-2*time.Second)) }) {
		why = append(why, "ua-a sent a re-INVITE too late for the media after it to be judged")
	}
	return until, after, why
}

// strayLog returns why ua-b's sip.log is not of r's call callID, or "": with
// a bound for the clocks, its 200 to the hold is from between ua-a's
// re-INVITE and ua-a's 200 in the bridge capture.
func (r Run) strayLog(callID string) string {
	seen, at := r.onBridge(callID), final(r.B.SIP, true, m09Moved[0]).At
	if r.unclocked() != nil || at.IsZero() {
		return ""
	}
	i := slices.IndexFunc(seen, func(l SIPLine) bool { return l.Sent && l.Status == 0 && l.Method == "INVITE" && l.CSeq == m09Moved[0] })
	got := final(seen, false, m09Moved[0])
	if i >= 0 && at.Before(seen[i].At.Add(-r.Clock)) || got.Status != 0 && at.After(got.At.Add(r.Clock)) {
		return fmt.Sprintf("ua-b's sip.log answers the hold at %s, which the bridge capture does not", at.Format(time.DateTime))
	}
	return ""
}

// heldMedia returns why the media of r's call c, for length from t0 on,
// did not follow the hold and the resume: ua-b hears ua-a throughout, and
// ua-a hears ua-b but for the hold.
func (r Run) heldMedia(c call, t0 time.Time, length time.Duration) (fails, voids, notes []string) {
	b, bLog := r.B.SIP, r.Unread[r.B.Name+"/out/sip.log"] == ""
	if why := r.strayLog(c.ID); why != "" {
		voids, b, bLog = append(voids, why), nil, false
	} else {
		fails, voids = quiet(r.B.SIP, r.B.Out)
	}
	w, unsure := r.span(c, t0, length)
	voids = append(voids, unsure...)
	var until, after windows
	bridge, aLog := r.bridgeLost() == "", r.Unread[r.A.Name+"/out/sip.log"] == ""
	if r.own() == nil {
		a, known := r.A.SIP, true
		if r.cut(r.A) != nil {
			// Its first copy of a message may be a later one.
			a = slices.Concat(a, r.onBridge(c.ID), peerOf(b))
			slices.SortStableFunc(a, func(x, y SIPLine) int { return x.At.Compare(y.At) })
			known = bridge || bLog && reached(b, m09Moved[0])
		}
		u, f, why := aroundHold(w.a, a, known, r.Clock)
		until, after, voids = windows{u, u, u}, windows{f, f, f}, append(voids, why...)
	} else {
		for _, p := range []struct {
			by     string
			w      window
			a      []SIPLine
			known  bool
			before *window
			behind *window
		}{
			{"ua-a's sip.log", w.a, r.A.SIP, aLog, &until.a, &after.a},
			{"ua-b's sip.log", w.b, peerOf(b), bLog, &until.b, &after.b},
			{"the bridge capture", w.bridge, r.onBridge(c.ID), bridge, &until.bridge, &after.bridge},
		} {
			var why []string
			whole := p.known && !slices.ContainsFunc(p.a, func(l SIPLine) bool { return l.Missing > 0 })
			*p.before, *p.behind, why = aroundHold(p.w, p.a, whole, 0)
			for _, s := range why {
				voids = append(voids, "by "+p.by+": "+s)
			}
		}
	}
	var ds []direction
	if w != (windows{}) {
		ds = append(ds, direction{r.A.Name, w})
	}
	for _, w := range []windows{until, after} {
		if w != (windows{}) {
			ds = append(ds, direction{r.B.Name, w})
		}
	}
	// The windows leave the hold out, which apartGaps could not place.
	if r.unclocked() == nil {
		c.Holds = m09Moved[:1]
	}
	f, v, notes := r.mediaIn(c, ds...)
	return append(fails, f...), append(voids, v...), notes
}

// dueMoves returns which offers and answers reqs lack for ua-a's hold and
// resume in r's call c, if ua-a got its final response a second or more
// before the Stop: Kamailio sends the NG requests before that.
func (r Run) dueMoves(c call, reqs []ngstream.Message) []string {
	seen := r.onBridge(c.ID)
	done := slices.DeleteFunc(slices.Clone(m09Moved), func(cseq uint32) bool {
		got := final(seen, false, cseq)
		return got.Status == 0 || !got.At.Before(r.Stop.Add(-time.Second))
	})
	_, missing := exchanged(reqs, nil, false, c.ID, done)
	return missing
}

// moved returns why ua-a's hold and resume in r's call c, for length from t0
// on, did not succeed, each with an offer and an answer at the call's relay,
// or how the call ended wrongly; or why that is not known. lost says why the
// bridge capture may lack a message, or is "".
func (r Run) moved(c call, t0 time.Time, length time.Duration, lost string) (fails, voids []string) {
	fails, lacksA, lacksB := redirected(r.answers(c.ID, m09Moved), r.B.SIP, m09Moved)
	stray := r.strayLog(c.ID)
	if stray != "" {
		lacksB = nil
	}
	fails, voids = r.logged(fails, lacksA, lacksB)
	reqs, err := requests(r.Bridge, r.Topology.Kamailio.IP, netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort), c.ID)
	records, kept := r.Journals[c.Relay.Name]
	more, missing := exchanged(reqs, records, kept, c.ID, m09Moved)
	early, unclocked := r.shortAtB(length), r.unclocked()
	if stray != "" {
		early, unclocked = nil, append(unclocked, stray)
	}
	fails, voids = slices.Concat(fails, r.wrongEnd(c, t0, length), early, more, r.byeKept(c)), append(voids, unclocked...)
	if !kept {
		voids = append(voids, "no journal of "+cmp.Or(c.Relay.Name, "the call's relay"))
		voids = append(voids, r.unread("journals/"+c.Relay.Name+".journal")...)
	}
	if err != nil {
		voids = append(voids, "the bridge capture: "+err.Error())
	}
	if r.Stopped != "" && c.Lost == "" && err == nil {
		due := r.dueMoves(c, reqs)
		fails = append(fails, due...)
		missing = slices.DeleteFunc(missing, func(why string) bool { return slices.Contains(due, why) })
	}
	// A lost datagram may be a second offer.
	if lost != "" {
		voids = append(voids, lost)
	}
	if lost != "" || err != nil {
		voids = append(voids, missing...)
	} else {
		fails = append(fails, missing...)
	}
	return fails, voids
}

// M09 judges a run of M09-MVP: ua-a's hold and resume succeed, each with
// an offer and an answer at the relay, and its codec change and added
// video get 488 before any NG request. The media follows the hold and
// stays on the relay the call started with. notes are what the case
// records and does not judge.
func M09(r Run) (obs []g1.Observation, notes []string) {
	r = r.untilStop(m09Length)
	t0, cs, c := r.setUp(m09Length)
	t := r.Topology
	a, _ := t.UA(r.A.Name)
	b, _ := t.UA(r.B.Name)
	kam, aSIP, bSIP := netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort), netip.AddrPortFrom(a.IP, t.SIPPort), netip.AddrPortFrom(b.IP, t.SIPPort)
	lost := r.besideLost(c)
	fails, voids := r.moved(c, t0, m09Length, lost)
	refusals, lacks := refused488(r.answers(c.ID, m09Refused), r.B.SIP, m09Refused, m09Refused[0])
	refusals, refusedVoids := r.logged(refusals, lacks, nil)
	if n := len(m09Moved) + len(m09Refused); len(cs) > n {
		refusals = append(refusals, fmt.Sprintf("ua-a sent re-INVITEs %v, want %d", cs, n))
	}
	refusals = append(refusals, passedOn(r.Bridge, kam, bSIP, c.ID, m09Refused)...)
	ng, ngVoids := unsent(r.Bridge, kam, aSIP, r.gates(), c.ID, m09Refused, m09Moved...)
	if lost != "" {
		refusedVoids, ngVoids = append(refusedVoids, lost), append(ngVoids, lost)
	}
	media, mediaVoids, notes := r.heldMedia(c, t0, m09Length)
	block, blockVoids := r.kept(c)
	return []g1.Observation{
		g1.NewObservation("m09-direction", fails, voids),
		g1.NewObservation("m09-refused", refusals, refusedVoids),
		g1.NewObservation("m09-ng", ng, ngVoids),
		g1.NewObservation("m09-media", media, mediaVoids),
		g1.NewObservation("m09-block", block, blockVoids),
	}, notes
}

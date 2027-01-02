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
	"crypto/md5"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// m13Codes are the codes ua-b refuses M13's two re-INVITEs with.
var m13Codes = []int{488, 491}

// m13Length is how long M13's call lasts from t0.
const m13Length = 30 * time.Second

// established returns t0, when ua-a got the 200 to its first INVITE, and
// that INVITE's CSeq, from a, ua-a's sip.log; ok is false without both in
// this order, or if the first 200 is another INVITE's or comes after an ACK,
// and so is a later one.
func established(a []SIPLine) (t0 time.Time, cseq uint32, ok bool) {
	i := slices.IndexFunc(a, func(l SIPLine) bool { return l.Sent && l.Status == 0 && l.Method == "INVITE" })
	if i < 0 {
		return time.Time{}, 0, false
	}
	j := slices.IndexFunc(a, func(l SIPLine) bool { return !l.Sent && l.Status == 200 && l.Method == "INVITE" })
	if j < i || a[j].CSeq != a[i].CSeq || slices.ContainsFunc(a[:j], func(l SIPLine) bool { return l.Sent && l.Method == "ACK" }) {
		return time.Time{}, 0, false
	}
	return a[j].At, a[i].CSeq, true
}

// refused returns which final response other than a 200 ua-a got to its
// first INVITE, by a, its sip.log, or "".
func refused(a []SIPLine) string {
	// sipua counts from 1, and a re-INVITE's 488 does not end the call.
	if got := final(a, false, 1); got.Status >= 300 {
		return fmt.Sprintf("ua-a got %d to its INVITE", got.Status)
	}
	return ""
}

// reinvites returns the CSeq of each INVITE ua-a sent after its first.
func reinvites(a []SIPLine, first uint32) []uint32 {
	var cs []uint32
	for _, l := range a {
		if l.Sent && l.Status == 0 && l.Method == "INVITE" && l.CSeq != first && !slices.Contains(cs, l.CSeq) {
			cs = append(cs, l.CSeq)
		}
	}
	return cs
}

// nth returns which of ua-a's n re-INVITEs from CSeq first on has CSeq
// cseq, from 0.
func nth(cseq, first uint32, n int) int { return min(max(int(cseq)-int(first), 0), n-1) }

// final returns the first final response to INVITE cseq that a UA's
// lines show it sent, or received.
func final(lines []SIPLine, sent bool, cseq uint32) SIPLine {
	i := slices.IndexFunc(lines, func(l SIPLine) bool {
		return l.Sent == sent && l.Status >= 200 && l.Method == "INVITE" && l.CSeq == cseq
	})
	if i < 0 {
		return SIPLine{}
	}
	return lines[i]
}

// reached reports whether a UA's lines show it got INVITE cseq.
func reached(lines []SIPLine, cseq uint32) bool {
	return slices.ContainsFunc(lines, func(l SIPLine) bool { return !l.Sent && l.Status == 0 && l.Method == "INVITE" && l.CSeq == cseq })
}

var errNoBYE = errors.New("no BYE")

// byeFirst returns an error unless the first BYE, CANCEL, 408 or 481 of
// a UA's lines is a BYE it sent, as sent says, or the answer to that BYE,
// no earlier than end. cut voids a log that lost the BYE itself.
func byeFirst(lines []SIPLine, sent bool, end time.Time) error {
	i := slices.IndexFunc(lines, func(l SIPLine) bool {
		return l.Method == "BYE" || l.Method == "CANCEL" || l.Status == 408 || l.Status == 481
	})
	switch {
	case i < 0:
		return errNoBYE
	case lines[i].Method != "BYE" || lines[i].Status == 408 || lines[i].Status == 481 || lines[i].Sent != (sent == (lines[i].Status == 0)):
		return fmt.Errorf("%q (%d %s) came first", lines[i].Start, lines[i].CSeq, lines[i].Method)
	case lines[i].At.Before(end):
		what := "BYE"
		if lines[i].Status != 0 {
			what = "answer to the BYE"
		}
		return fmt.Errorf("the %s at %s came before %s", what, lines[i].At.Format("15:04:05.000"), end.Format("15:04:05.000"))
	}
	return nil
}

// byCode returns which of re-INVITEs cs end with a 200 by codes, and which not.
func byCode(cs []uint32, codes []int) (accepted, refused []uint32) {
	for _, c := range cs {
		if codes[nth(c, 2, len(codes))] == 200 {
			accepted = append(accepted, c)
		} else {
			refused = append(refused, c)
		}
	}
	return accepted, refused
}

// m13SIP returns why a and b, ua-a's and ua-b's sip.log, do not show M13
// from t0 with re-INVITEs cs: each reached ua-b, which refused it with
// its code of codes, and ua-a got that code; then the call ended with
// ua-a's BYE at t0 plus length, and no CANCEL, 408 or 481 before it.
// eps is how far the UAs' clocks may be apart. lacksA and lacksB say what
// is not in a and b.
func m13SIP(a, b []SIPLine, t0 time.Time, length time.Duration, cs []uint32, codes []int, eps time.Duration) (fails, lacksA, lacksB []string) {
	switch why := fmt.Sprintf("ua-a sent re-INVITEs %v, want %d", cs, len(codes)); {
	case len(cs) < len(codes):
		lacksA = append(lacksA, why)
	case len(cs) > len(codes):
		fails = append(fails, why)
	}
	for _, c := range cs[:min(len(cs), len(codes))] {
		if !reached(b, c) {
			lacksB = append(lacksB, fmt.Sprintf("re-INVITE %d did not reach ua-b", c))
		}
		want := codes[nth(c, 2, len(codes))]
		switch sent := final(b, true, c); {
		case !reached(b, c):
		case sent.Status == 0:
			lacksB = append(lacksB, fmt.Sprintf("ua-b sent no final response to re-INVITE %d", c))
		case sent.Status != want:
			fails = append(fails, fmt.Sprintf("ua-b answered re-INVITE %d with %d, want %d", c, sent.Status, want))
		}
		switch got := final(a, false, c); got.Status {
		case want:
		case 0:
			lacksA = append(lacksA, fmt.Sprintf("ua-a got no final response to re-INVITE %d", c))
		default:
			fails = append(fails, fmt.Sprintf("ua-a got %d to re-INVITE %d, want %d", got.Status, c, want))
		}
	}
	// A log without a BYE may be cut short, which cut voids.
	if err := byeFirst(a, true, t0.Add(length)); err != nil && !errors.Is(err, errNoBYE) {
		fails = append(fails, "ua-a: "+err.Error())
	}
	if err := byeFirst(b, false, t0.Add(length-eps)); err != nil && !errors.Is(err, errNoBYE) {
		fails = append(fails, "ua-b: "+err.Error())
	}
	return fails, lacksA, lacksB
}

// requestPrefix is how g2.cfg starts the dra-request-id of each NG
// request it sends for INVITE cseq of call callID.
func requestPrefix(callID string, cseq uint32) string {
	return fmt.Sprintf("%x-%d-", md5.Sum([]byte(callID)), cseq)
}

// restored returns why reqs, the NG requests of call callID to its
// relay, do not hold after each refused re-INVITE cs's offer the restore of
// the call's last exchange: an offer and an answer with its SDPs and the
// dialog's tags, under the request IDs of TestG2ReinviteRestore. That is the
// exchange of the last re-INVITE of accepted before it, or the call's first,
// and the IDs number it, the first as 1.
// missing names the requests that reqs lacks. notes says how long each
// refused offer stood.
func restored(reqs []ngstream.Message, callID string, cs, accepted []uint32) (fails, missing, notes []string) {
	// Also a call without a re-INVITE needs its first exchange.
	if offer, answer, what := lastExchange(reqs, callID, 0, slices.Concat(cs, accepted), nil); offer < 0 || answer < 0 {
		missing = append(missing, "no offer and answer of "+what)
	}
	for _, c := range cs {
		offer, answer, what := lastExchange(reqs, callID, c, slices.Concat(cs, accepted), accepted)
		if offer < 0 || answer < 0 {
			if why := "no offer and answer of " + what; !slices.Contains(missing, why) {
				missing = append(missing, why)
			}
			continue
		}
		tags := [2]string{ngString(reqs[answer], "from-tag"), ngString(reqs[answer], "to-tag")}
		prefix := requestPrefix(callID, c)
		version := 1
		for _, a := range accepted {
			if a < c {
				version++
			}
		}
		var at []time.Time
		i := 0
		for _, s := range []struct{ cmd, suffix, sdp string }{
			{"offer", "-ro", ""},
			{"offer", fmt.Sprintf("-v%d-xo", version), ngString(reqs[offer], "sdp")},
			{"answer", fmt.Sprintf("-v%d-xa", version), ngString(reqs[answer], "sdp")},
		} {
			step := func(r ngstream.Message) bool {
				id := ngString(r, "dra-request-id")
				return ngString(r, "command") == s.cmd && strings.HasPrefix(id, prefix) && strings.HasSuffix(id, s.suffix)
			}
			j := slices.IndexFunc(reqs[i:], step)
			switch {
			case j < 0 && slices.ContainsFunc(reqs[:i], step):
				fails = append(fails, fmt.Sprintf("re-INVITE %d: the %s %s...%s came before the %s %s",
					c, s.cmd, prefix, s.suffix, ngString(reqs[i], "command"), ngString(reqs[i], "dra-request-id")))
				continue
			case j < 0:
				missing = append(missing, fmt.Sprintf("re-INVITE %d: no %s %s...%s", c, s.cmd, prefix, s.suffix))
				continue
			}
			i += j
			r := reqs[i]
			if s.sdp != "" && (ngString(r, "sdp") != s.sdp || [2]string{ngString(r, "from-tag"), ngString(r, "to-tag")} != tags) {
				fails = append(fails, fmt.Sprintf("re-INVITE %d: the restore's %s has not the SDP and tags %q of the %s of %s", c, s.cmd, tags, s.cmd, what))
			}
			at = append(at, r.At)
		}
		if len(at) == 3 {
			notes = append(notes, fmt.Sprintf("re-INVITE %d: %v from its offer to the restore's answer", c, at[2].Sub(at[0])))
		}
	}
	return fails, missing, notes
}

// replied reports whether a relay's journal, records, has an ok reply
// without a warning to request id.
func replied(records []journal.Record, id string) bool {
	return slices.ContainsFunc(records, func(j journal.Record) bool {
		return j.Kind == journal.Reply && j.ID == id && j.Result == "ok" && !j.Warning
	})
}

// lastExchange returns where reqs hold the offer and the answer of call callID's
// last exchange before re-INVITE c, each -1 if they do not, and its name. It
// is that of the last of the re-INVITEs accepted before c, or else the first
// offer and answer of none of the re-INVITEs all.
func lastExchange(reqs []ngstream.Message, callID string, c uint32, all, accepted []uint32) (offer, answer int, what string) {
	last := uint32(0)
	for _, a := range accepted {
		if a < c {
			last = max(last, a)
		}
	}
	if last == 0 {
		first := func(cmd string) int {
			return slices.IndexFunc(reqs, func(r ngstream.Message) bool {
				id := ngString(r, "dra-request-id")
				return ngString(r, "command") == cmd && !slices.ContainsFunc(all, func(c uint32) bool { return strings.HasPrefix(id, requestPrefix(callID, c)) })
			})
		}
		return first("offer"), first("answer"), "the call"
	}
	of := func(cmd, suffix string) int {
		return slices.IndexFunc(reqs, func(r ngstream.Message) bool {
			id := ngString(r, "dra-request-id")
			return ngString(r, "command") == cmd && strings.HasPrefix(id, requestPrefix(callID, last)) && strings.HasSuffix(id, suffix)
		})
	}
	return of("offer", "-ro"), of("answer", "-a"), fmt.Sprintf("re-INVITE %d", last)
}

// restoreReplies returns why the replies to the restores among reqs, a call's
// NG requests to relay, are not ok, by their request IDs in the relay's
// journal, records, and by their cookies in udps. missing names each restore
// without a reply.
func restoreReplies(reqs []ngstream.Message, records []journal.Record, udps []capture.UDP, relay netip.AddrPort) (fails, missing []string) {
	for _, q := range reqs {
		id := ngString(q, "dra-request-id")
		if !strings.HasSuffix(id, "-xo") && !strings.HasSuffix(id, "-xa") {
			continue
		}
		var got []string
		for _, j := range records {
			if j.Kind == journal.Reply && j.ID == id {
				got = append(got, j.Result)
			}
		}
		got = append(got, ngResults(q, udps, relay)...)
		if i := slices.IndexFunc(got, func(s string) bool { return s != "ok" }); i >= 0 {
			fails = append(fails, fmt.Sprintf("the relay answered the %s %s with %q, want ok", ngString(q, "command"), id, got[i]))
		} else if len(got) == 0 {
			missing = append(missing, fmt.Sprintf("no reply of the relay to the %s %s", ngString(q, "command"), id))
		}
	}
	return fails, missing
}

// ngResults returns the results of relay's replies to q in udps.
func ngResults(q ngstream.Message, udps []capture.UDP, relay netip.AddrPort) (got []string) {
	for _, u := range udps {
		cookie, rest, _ := bytes.Cut(u.Payload, []byte(" "))
		if u.Src != relay || string(cookie) != q.Cookie {
			continue
		}
		v, _, _ := offline.DecodeBencode(rest, 0)
		d, _ := v.(map[string]any)
		if result, ok := d["result"].(string); ok {
			got = append(got, result)
		}
	}
	return got
}

// deleted returns why reqs, the NG requests of a call to its relay, hold
// a delete of the call before bye, Kamailio's receipt of the BYE, or
// only deletes of the call after it, each with a request ID, that the
// relay's journal, records, does not show accepted; else missing says
// when they hold no delete after it that the relay accepted. Without a
// journal, not kept, it says only when they hold no delete after it.
// notes names each delete of a via-branch before bye.
func deleted(reqs []ngstream.Message, records []journal.Record, kept bool, bye time.Time) (fails, missing, notes []string) {
	sent, accepted := false, false
	for _, r := range reqs {
		id, branch := ngString(r, "dra-request-id"), ngString(r, "via-branch")
		switch {
		case ngString(r, "command") != "delete":
		case r.At.Before(bye) && branch != "":
			notes = append(notes, fmt.Sprintf("a delete of via-branch %s at %s", branch, r.At.Format("15:04:05.000")))
		case r.At.Before(bye):
			fails = append(fails, fmt.Sprintf("a delete of the call at %s, before the BYE", r.At.Format("15:04:05.000")))
		case branch == "" && id != "":
			sent = true
			accepted = accepted || replied(records, id)
		}
	}
	// A resend keeps the request ID, so the journal shows its reply even
	// when the capture lost it.
	switch {
	case sent && !accepted && len(records) > 0:
		fails = append(fails, "the relay did not accept the delete of the call after the BYE")
	case !accepted && (kept || !sent):
		missing = append(missing, "no delete of the call after the BYE that the relay accepted")
	}
	return fails, missing, notes
}

// relayed returns why the re-INVITEs cs of call callID that Kamailio,
// kam, sent ua-b, b, in udps do not carry the relay's address for ua-b,
// and in missing which of them udps lacks.
func relayed(udps []capture.UDP, kam, b netip.AddrPort, callID string, cs []uint32, relay netip.AddrPort) (fails, missing []string) {
	for _, c := range cs {
		m, ok := firstSIP(udps, kam, b, callID, func(m sipmsg.Message) bool { return m.IsRequest && m.Method == "INVITE" && m.CSeqNum == c })
		if !ok {
			missing = append(missing, fmt.Sprintf("no re-INVITE %d to %s", c, b))
			continue
		}
		s, err := sipmsg.ParseSDP(m.Body)
		if err != nil || s.Audio == nil || netip.AddrPortFrom(s.ConnAddr, s.Audio.Port) != relay {
			fails = append(fails, fmt.Sprintf("re-INVITE %d reached %s without the relay's %s", c, b, relay))
		}
	}
	return fails, missing
}

// due returns what undone and relayed miss of each re-INVITE cs that ua-b,
// b, refused, and that Kamailio, kam, had to send before the Stop, or the end
// of a capture without ua-a's BYE: the offer and the re-INVITE before the
// refusal, the restore's offer or the rollback within a second of it, and the
// restore's answer within a second of relay's reply to that. accepted are the
// re-INVITEs that ua-b accepted.
func (r Run) due(c call, reqs []ngstream.Message, cs, accepted []uint32, kam, b, relay netip.AddrPort, undone undo) []string {
	early := func(at time.Time) bool { return at.Before(r.Stop.Add(-time.Second)) }
	var due []string
	for _, cseq := range cs {
		got, ok := firstSIP(r.Bridge, b, kam, c.ID, func(m sipmsg.Message) bool {
			return m.Status >= 300 && m.CSeqMethod == "INVITE" && m.CSeqNum == cseq
		})
		if !ok {
			continue
		}
		var lacks []string
		if undone != nil {
			_, lacks, _ = undone(reqs, c.ID, []uint32{cseq}, accepted)
		}
		if c.Lacks == "" {
			_, more := relayed(r.Bridge, kam, b, c.ID, []uint32{cseq}, c.Legs.RelayForCallee.RTP)
			lacks = append(lacks, more...)
		}
		undoes := early(got.At) && got.Status != 408 && got.Status != 481 // RFC 3261 14.1
		replied := slices.ContainsFunc(reqs, func(q ngstream.Message) bool {
			id := ngString(q, "dra-request-id")
			return strings.HasPrefix(id, requestPrefix(c.ID, cseq)) && strings.HasSuffix(id, "-xo") &&
				slices.ContainsFunc(r.Bridge, func(u capture.UDP) bool {
					return u.Src == relay && early(u.At) && bytes.HasPrefix(u.Payload, []byte(q.Cookie+" "))
				})
		})
		for _, why := range lacks {
			if (undoes || !strings.HasSuffix(why, "-xo") && !strings.HasSuffix(why, "-rb")) && (replied || !strings.HasSuffix(why, "-xa")) {
				due = append(due, why)
			}
		}
	}
	return due
}

// refusalsKept returns which refusals of re-INVITEs cs by ua-b Kamailio did
// not send on to ua-a, if a whole bridge capture goes on for a second after
// the relay's last reply to the restore or the rollback.
func (r Run) refusalsKept(c call, reqs []ngstream.Message, cs []uint32) (kept []string) {
	kam, a := r.kamailio(r.A.Name)
	_, b := r.kamailio(r.B.Name)
	relay := netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	for _, cseq := range cs {
		is := func(m sipmsg.Message) bool { return m.Status >= 200 && m.CSeqMethod == "INVITE" && m.CSeqNum == cseq }
		refusal, ok := firstSIP(r.Bridge, b, kam, c.ID, is)
		_, sent := firstSIP(r.Bridge, kam, a, c.ID, is)
		_, asked := firstSIP(r.Bridge, a, kam, c.ID, func(m sipmsg.Message) bool { return requestOf("INVITE")(m) && m.CSeqNum == cseq })
		if !asked || !ok || refusal.Status < 300 || sent || c.Lost != "" {
			continue
		}
		if slices.ContainsFunc(reqs, func(q ngstream.Message) bool {
			id := ngString(q, "dra-request-id")
			return strings.HasPrefix(id, requestPrefix(c.ID, cseq)) && (strings.HasSuffix(id, "-xa") || strings.HasSuffix(id, "-rb")) &&
				slices.ContainsFunc(r.Bridge, func(u capture.UDP) bool {
					return u.Src == relay && bytes.HasPrefix(u.Payload, []byte(q.Cookie+" ")) && r.wentOn(u.At)
				})
		}) {
			kept = append(kept, fmt.Sprintf("Kamailio got ua-b's %d to re-INVITE %d and sent ua-a none", refusal.Status, cseq))
		}
	}
	return kept
}

// M13 judges a run of M13's variant refuse: ua-b refuses ua-a's two
// re-INVITEs, with 488 and then 491, and the call and its media stay.
// queries are the driver's queries that a relay answered. notes are what
// the case records and does not judge.
func M13(r Run, queries []Query) (obs []g1.Observation, notes []string) {
	return r.reinvited("m13", m13Length, m13Codes, nil, queries, restored)
}

// undo is restored, or what a case checks in its place, or nil to check
// neither that nor the replies to restores.
type undo func(reqs []ngstream.Message, callID string, cs, accepted []uint32) (fails, missing, notes []string)

// reinvited judges case kase, a call like M13's but of length, whose
// re-INVITEs end with codes, and the refused ones are undone at the relay as
// undone checks. ua-a cancels each that ends with 487. codecs has the codec
// that both UAs send after each, or is nil if none changes it.
func (r Run) reinvited(kase string, length time.Duration, codes []int, codecs []string, queries []Query, undone undo) (obs []g1.Observation, notes []string) {
	recorded := r
	r, noCancelA, noCancelB := r.canceled(codes)
	r = r.untilStop(length)
	t0, cs, c := r.setUp(length)
	t := r.Topology
	a, _ := t.UA(r.A.Name)
	b, _ := t.UA(r.B.Name)
	kam, aSIP, bSIP := netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort), netip.AddrPortFrom(a.IP, t.SIPPort), netip.AddrPortFrom(b.IP, t.SIPPort)
	relay := netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	reqs, err := requests(r.Bridge, kam.Addr(), relay, c.ID)
	rollbacks, _ := requests(r.Bridge, kam.Addr(), relay, rollbackCall+c.ID)
	reqs = append(reqs, rollbacks...)
	slices.SortStableFunc(reqs, func(x, y ngstream.Message) int { return x.At.Compare(y.At) })
	accepted, refused := byCode(cs, codes)
	records, kept := r.Journals[c.Relay.Name]
	var ng, missing []string
	if undone != nil {
		ng, missing, notes = undone(reqs, c.ID, refused, accepted)
		denied, noReply := restoreReplies(reqs, records, r.Bridge, relay)
		ng = append(ng, denied...)
		if kept {
			missing = append(missing, noReply...)
		}
	}
	for _, a := range accepted {
		if offer, answer, what := lastExchange(reqs, c.ID, a+1, cs, accepted); offer < 0 || answer < offer {
			missing = append(missing, "no offer and then an answer of "+what)
		}
		if slices.ContainsFunc(reqs, func(q ngstream.Message) bool {
			id := ngString(q, "dra-request-id")
			return strings.HasPrefix(id, requestPrefix(c.ID, a)) && strings.HasSuffix(id, "-xo")
		}) {
			ng = append(ng, fmt.Sprintf("re-INVITE %d: a restore, but ua-b accepts it", a))
		}
	}
	var ngVoids, branches []string
	if err != nil {
		ngVoids = append(ngVoids, "the bridge capture: "+err.Error())
	}
	if why := r.unread(r.A.Name + "/out/sip.log"); len(cs) < len(codes) && why != nil {
		ngVoids = append(ngVoids, fmt.Sprintf("re-INVITEs %v known, want %d, and %s", cs, len(codes), why[0]))
	}
	bye, ok := firstSIP(r.Bridge, aSIP, kam, c.ID, func(m sipmsg.Message) bool { return m.IsRequest && m.Method == "BYE" })
	if !ok {
		ngVoids = append(ngVoids, "the bridge capture has no BYE from ua-a")
		if i := slices.IndexFunc(r.A.SIP, func(l SIPLine) bool { return l.Sent && l.Status == 0 && l.Method == "BYE" }); i >= 0 {
			bye.At = r.A.SIP[i].At.Add(-r.Clock)
		}
	}
	// If neither ua-a's sip.log nor a whole capture has its BYE, a delete
	// before ua-b's BYE, or any if ua-b sent none, came too early.
	if _, _, answered := established(r.onBridge(c.ID)); bye.At.IsZero() && answered && c.Lost == "" {
		bye.At = slices.MaxFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) }).At.Add(1)
		if m, ok := firstSIP(r.Bridge, bSIP, kam, c.ID, func(m sipmsg.Message) bool { return m.IsRequest && m.Method == "BYE" }); ok {
			bye = m
		}
	}
	if !bye.At.IsZero() {
		var del, lacks []string
		del, lacks, branches = deleted(reqs, records, kept, bye.At)
		if !kept {
			ngVoids = append(ngVoids, "no journal of "+cmp.Or(c.Relay.Name, "the call's relay"))
			ngVoids = append(ngVoids, r.unread("journals/"+c.Relay.Name+".journal")...)
		}
		ng = append(ng, del...)
		// The capture ends at the first stop of a UA.
		cut := func(u UA) bool { return !u.Stopped.IsZero() && u.Stopped.Before(bye.At.Add(time.Second)) }
		switch {
		case ok && (cut(r.A) || cut(r.B)):
			ngVoids = append(ngVoids, lacks...)
		case ok:
			missing = append(missing, lacks...)
		}
	}
	if c.Lacks == "" {
		fails, lacks := relayed(r.Bridge, kam, bSIP, c.ID, cs, c.Legs.RelayForCallee.RTP)
		ng = append(ng, fails...)
		missing = append(missing, lacks...)
	}
	if (r.Stopped != "" || !ok) && c.Lost == "" && err == nil {
		if r.Stopped == "" {
			r.Stop = slices.MaxFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) }).At
		}
		due := r.due(c, reqs, refused, accepted, kam, bSIP, relay, undone)
		ng = append(ng, due...)
		missing = slices.DeleteFunc(missing, func(why string) bool { return slices.Contains(due, why) })
	}
	// A lost datagram may be a delete before the BYE.
	switch {
	case c.Lost != "":
		ngVoids = slices.Concat(ngVoids, missing, []string{c.Lost})
	// Without the BYE, the capture may have ended before what else is missing.
	case err != nil || !ok:
		ngVoids = append(ngVoids, missing...)
	default:
		ng = append(ng, missing...)
	}

	answer, _ := firstSIP(r.Bridge, kam, aSIP, c.ID, func(m sipmsg.Message) bool { return m.Status == 200 && m.CSeqMethod == "INVITE" })
	var q judge.Query
	var queryFails, changeFails []string
	queryVoids := r.unread("queries/queries.jsonl")
	queries = slices.DeleteFunc(slices.Clone(queries), func(q Query) bool { return q.CallID != c.ID || q.Relay != relay.String() })
	codec := judge.PCMU
	if codecs != nil && len(cs) > 0 {
		codec = codecs[nth(cs[len(cs)-1], 2, len(codecs))]
		seen := r.onBridge(c.ID)
		legs := &c.Legs
		if c.Lacks != "" {
			legs = nil
		}
		fails, lacks := queriedCodecs(queries, seen, cs, codecs, answer.FromTag, answer.ToTag, legs)
		changeFails, queryVoids = fails, append(queryVoids, lacks...)
		last, err := queryAfter(queries, seen, cs, len(cs)-1)
		queries = nil
		if err == nil {
			queries = []Query{last}
		}
	}
	if codecs == nil && len(cs) > 0 && len(queries) > 0 {
		end := final(r.onBridge(c.ID), false, cs[len(cs)-1]).At
		if i := slices.IndexFunc(queries, func(q Query) bool { return !q.At.Before(end) }); i >= 0 {
			queries = queries[i:]
		} else {
			queryVoids = append(queryVoids, fmt.Sprintf("no query of the call after re-INVITE %d ended", cs[len(cs)-1]))
		}
	}
	switch {
	case c.Lacks != "":
		queryVoids = append(queryVoids, c.Lacks)
	case len(queries) == 0:
		queryVoids = append(queryVoids, "no reply to a query of the call at "+relay.String())
	default:
		q, queryFails = queried(queries[0].Reply, answer.FromTag, answer.ToTag, c.Legs)
	}
	if codecs != nil {
		queryFails = changeFails // of the last query too
	}
	if c.Lacks == "" {
		groups, _ := rtp.Group("bridge", r.Bridge)
		c.Captured = append(c.Captured,
			judge.Transcoding(judge.Direction{CallID: c.ID, From: r.A.Name, To: r.B.Name}, groups, "bridge", c.Legs.RelayForCaller.RTP, c.Legs.Callee.RTP, codec, q, "bridge", "query"),
			judge.Transcoding(judge.Direction{CallID: c.ID, From: r.B.Name, To: r.A.Name}, groups, "bridge", c.Legs.RelayForCallee.RTP, c.Legs.Caller.RTP, codec, q, "bridge", "query"))
	}
	media, mediaVoids, mediaNotes := r.callMedia(c, t0, length)
	if codecs != nil {
		failsA, lacksA := sentCodecs(r.A, false, cs, codecs)
		failsB, lacksB := sentCodecs(r.B, true, cs, codecs)
		media, mediaVoids = slices.Concat(media, failsA, failsB), slices.Concat(mediaVoids, lacksA, lacksB)
	}
	sip, lacksA, lacksB := m13SIP(r.answers(c.ID, cs), r.B.SIP, t0, length, cs, codes, r.Clock)
	sip, sipVoids := r.logged(sip, append(lacksA, noCancelA...), append(lacksB, noCancelB...))
	if codecs != nil {
		sipVoids = append(sipVoids, notOffered(r.Bridge, aSIP, kam, c.ID, cs, len(codecs))...)
	}
	early, unclocked := r.ownBYE(length)
	sip, sipVoids = append(sip, early...), append(sipVoids, unclocked...)
	for _, why := range []string{c.Refused, c.Early} {
		if why != "" {
			sip = append(sip, why)
		}
	}
	sip = slices.Concat(sip, recorded.byeKept(c), recorded.cancelsKept(c, cs), recorded.refusalsKept(c, reqs, cs))
	block, blockVoids := r.kept(c)
	return []g1.Observation{
		g1.NewObservation(kase+"-sip", sip, sipVoids),
		g1.NewObservation(kase+"-ng", ng, ngVoids),
		g1.NewObservation(kase+"-media", media, mediaVoids),
		g1.NewObservation(kase+"-query", queryFails, queryVoids),
		g1.NewObservation(kase+"-block", block, blockVoids),
	}, slices.Concat(notes, branches, mediaNotes)
}

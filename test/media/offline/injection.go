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

package offline

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/evidence"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/pjlog"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// events judges the preconditions of the injections that cut call c,
// with legs l through relay, as the relay's capture point in s saw
// them, upstream of any netem; see cut. Other injections, such as T5's
// pre-block, are judged by what they do to the recording. call is c's
// connect to its BYE. r gives the width limit and whether a stop needs
// FinishedAt; b, the pre-cut tolerance.
func events(ins []runjson.Injection, c judge.Direction, l judge.Legs, relay string, s sights, b oracle.Batch, r judge.InjectionRules, call judge.Interval) []judge.Judgment {
	var out []judge.Judgment
	for _, in := range ins {
		r.PreCutTol = ms(b.PreCutTolMs.PortBlock)
		if in.Kind == "stop-relay" {
			r.PreCutTol = ms(b.PreCutTolMs.StopRelay)
		}
		f := judge.InjectionFacts{ID: string(in.ID), Stop: in.Kind == "stop-relay", Observed: in.Observed}
		f.At, _ = at(in)
		if n := in.NFTCounter; n != nil {
			f.Counter = &judge.Counter{Before: n.Before, After: n.After}
		}
		if fa := in.FinishedAt; fa != nil {
			f.Finished = &judge.Finished{At: fa.Value, StartedAt: fa.StartedAt, ExitCode: fa.ExitCode, Error: fa.Error}
		}
		f.DiedEvent = in.DiedEvent != nil && *in.DiedEvent
		// A stop not observed is read until the BYE.
		end := f.At.To
		if !in.Observed {
			end = call.To
		}
		ds := Cut(in, c)
		if len(ds) == 0 && !in.Observed {
			// One that cuts no call did not take effect either: judge it on
			// the direction it sends into, toward the caller for foreign RTP.
			d := c
			if in.Kind == "foreign-rtp" {
				d = judge.Direction{CallID: c.CallID, From: c.To, To: c.From}
			}
			ds = []judge.Direction{d}
		}
		for _, d := range ds {
			src, ua := legTo(l, c, d.To)
			f.LastBefore = lastBefore(s.of(relay), src, ua, end)
			out = append(out, judge.InjectionEvent(d, f, r, call))
		}
	}
	return out
}

// negative judges the network side of each observed injection that cuts
// call c, with legs l through relay: the arrival column at the
// receiver's capture point in s, the delivery column of a block there and
// at the sender's, upstream of the block, with the sender's packet seen
// past the block at the relay's in G0b, and whether the sender kept
// sending to the relay from E_max to half a second before bye, c's BYE,
// at the sender's. Without a bye the columns need the captures up to the
// run's end, at end. Only the arrival column needs the relay's d_dir, and
// is void without it. hs is the run's capture health. The delivery column
// lacks a third end, the receiving VM's capture on any interface,
// which G0b runs do not take.
func negative(ins []runjson.Injection, hs []runjson.CaptureHealth, c judge.Direction, l judge.Legs, relay string, s sights, b oracle.Batch, bye, end time.Time) []judge.Judgment {
	var out []judge.Judgment
	last := cmp.Or(bye, end)
	for _, in := range ins {
		inj, ok := at(in)
		if !ok || !in.Observed {
			continue
		}
		for _, d := range Cut(in, c) {
			_, ua := legTo(l, c, d.To)
			up, src := legTo(l, c, d.From)
			at, from := s.point(d.To), s.point(d.From)
			recv := judge.Sight{Point: at, Dst: ua}
			dDir, err := dDirOf(b, d, relay)
			arrival := judge.Column{Verdicts: judge.Arrival(s.legs[at], recv, inj, dDir),
				Points: []judge.Point{{ID: at, Health: pointHealth(hs, at), Need: judge.ArrivalInterval(inj.From, dDir, last)}}}
			if err != nil {
				arrival = judge.Column{Void: judge.ObservationInput.Reason(err.Error())}
			}
			var delivery *judge.Column
			if in.Kind != "stop-relay" {
				need := judge.DeliveryInterval(inj.From, last)
				legs, points := s.legs[at], []judge.Point{{ID: at, Health: pointHealth(hs, at), Need: need}}
				if from != at {
					legs = slices.Concat(s.legs[from], legs)
					points = append(points, judge.Point{ID: from, Health: pointHealth(hs, from), Need: need})
				}
				// G0a sees past its block only at the receiver's point.
				past := judge.Sight{Point: s.hosts[relay], Dst: up}
				delivery = &judge.Column{Verdicts: judge.Delivery(slices.Concat(legs, s.legs[past.Point]), judge.Sight{Point: from, Dst: up}, past, recv, inj), Points: points}
			}
			out = append(out, judge.NegativeNetwork(d, arrival, delivery, inj, 0)...)
			if bye.IsZero() {
				out = append(out, judge.Judgment{Direction: d, Kind: judge.SenderEvidence, Result: judge.Void,
					Reasons: []string{judge.ObservationInput.Reason("no BYE to end the negative window")}})
				continue
			}
			sent := packets(s.legs[from], src, up)
			span := judge.Upto(inj.To, bye.Add(-500*time.Millisecond))
			w := judge.NegativeWindow{From: span.From, To: span.To}
			out = append(out, judge.SenderCells(d, w, sent, from))
		}
	}
	return out
}

// neverCarried returns the directions of call c that a run of in is to
// carry no RTP in: both when the relay put an address in the SDP that
// neither UA can reach, the one to a caller whose NAT drops what returns.
func neverCarried(in Input, c judge.Direction) []judge.Direction {
	back := judge.Direction{CallID: c.CallID, From: c.To, To: c.From}
	switch {
	case in.Item.Variant == "wrong-advertised-ip" || in.Item.Variant == "wrong-ip-no-auto-rec":
		return []judge.Direction{c, back}
	case in.NAT != nil && in.NAT.DropReturn.IsValid():
		return []judge.Direction{back}
	}
	return nil
}

// wholeNegative judges directions ds of call c, with legs l, as negative
// over the whole call, from the connect to the BYE: no RTP reaches the
// receiver at its capture point in s, and the sender's evidence, its
// packets or the Error sending RTP lines in its out directory under dir,
// covers the call. hs is the run's capture health. If open says an end of
// the call is not known, only RTP seen at a UA is judged.
func wholeNegative(dir string, c judge.Direction, ds []judge.Direction, l judge.Legs, hs []runjson.CaptureHealth, s sights, b oracle.Batch, call judge.Interval, open []string) []judge.Judgment {
	var out []judge.Judgment
	for _, d := range ds {
		_, ua := legTo(l, c, d.To)
		up, src := legTo(l, c, d.From)
		at, from := s.point(d.To), s.point(d.From)
		arrival := judge.Column{Verdicts: judge.Arrival(s.legs[at], judge.Sight{Point: at, Dst: ua}, judge.Interval{From: call.From, To: call.From}, 0),
			Points: []judge.Point{{ID: at, Health: pointHealth(hs, at), Need: call}}}
		out = append(out, judge.NegativeNetwork(d, arrival, nil, call, 0)...)
		if open != nil {
			out = append(out, judge.Judgment{Direction: d, Kind: judge.SenderEvidence, Result: judge.Void, Reasons: slices.Clone(open)})
			continue
		}
		sent := packets(s.legs[from], src, up)
		lines, err := readLog(filepath.Join(dir, d.From, "out"), "stdout.log", call.To)
		var errs []time.Time
		if err == nil {
			errs, err = pjlog.SendErrors(lines)
		}
		if err != nil && len(sent) == 0 {
			out = append(out, judge.Judgment{Direction: d, Kind: judge.SenderEvidence, Result: judge.Void,
				Reasons: []string{judge.ObservationInput.Reason(d.From + "/out/" + err.Error())}})
			continue
		}
		out = append(out, judge.NoRTPSender(d, call, sent, from, errs, d.From+"-stdout", ms(b.SendErrorTolMs)))
	}
	return out
}

// forwardGap is how long the relay may take to send on what it got, without
// the netem on the way.
const forwardGap = 100 * time.Millisecond

// forwarded judges that the relay of call c, with legs l, sent RTP on to
// the NAT of direction d's receiver as long as d's sender sent: each of the
// sender's packets, from the receiver's first one at the NAT, which tells
// the relay where to send, to gap before the end of call, has one of them
// after it within gap. The relay sends a packet on within gap too, with its
// sequence number, timestamp and payload. hs is the run's capture health.
func forwarded(d, c judge.Direction, l judge.Legs, hs []runjson.CaptureHealth, s sights, call judge.Interval, gap time.Duration) judge.Judgment {
	relay, ua := legTo(l, c, d.To)
	up, src := legTo(l, c, d.From)
	at, from := s.point(NATHost), s.point(d.From)
	j := judge.Judgment{Direction: d, Kind: judge.Path, Result: judge.Void, Evidence: slices.Compact([]string{at, from}), EvidenceFrom: call.From, EvidenceTo: call.To}
	if j.Reasons = lost(hs, at, call, false); j.Reasons != nil {
		return j
	}
	known := packets(s.legs[at], ua, relay)
	if len(known) == 0 {
		j.Reasons = []string{judge.ObservationInput.Reason(at + " has no RTP from " + d.To)}
		return j
	}
	learnt := slices.MinFunc(known, func(a, b rtp.Packet) int { return a.At.Compare(b.At) }).At
	sent, cut := packets(s.legs[from], src, up), lost(hs, from, call, false)
	// A cut capture may lack the packet that one of the relay's is.
	on := slices.DeleteFunc(packets(s.legs[at], relay, ua), func(q rtp.Packet) bool {
		return cut == nil && !slices.ContainsFunc(sent, func(p rtp.Packet) bool {
			d := q.At.Sub(p.At)
			return d >= 0 && d <= gap && p.Seq == q.Seq && p.Timestamp == q.Timestamp && bytes.Equal(p.Payload, q.Payload)
		})
	})
	j.Reasons = []string{judge.ObservationInput.Reason(from + " has no RTP from " + d.From + " to send on")}
	for _, p := range sent {
		end := p.At.Add(gap)
		if p.At.Before(call.From) || p.At.Before(learnt) || end.After(call.To) {
			continue
		}
		if !slices.ContainsFunc(on, func(q rtp.Packet) bool { return !q.At.Before(p.At) && !q.At.After(end) }) {
			j.Result, j.Reasons = judge.Fail, []string{judge.Content(judge.Path).Reason(fmt.Sprintf("the relay sent %s no RTP of %s in the %v from %s", d.To, d.From, gap, p.At.Format("15:04:05.000")))}
			return j
		}
		j.Result, j.Reasons = judge.Holds, nil
	}
	if cut != nil {
		j.Result, j.Reasons = judge.Void, cut
	}
	return j
}

// packets returns the packets of legs from src to dst.
func packets(legs []rtp.Leg, src, dst netip.AddrPort) []rtp.Packet {
	var out []rtp.Packet
	for _, g := range legs {
		if g.Key.Src == src && g.Key.Dst == dst {
			out = append(out, g.Packets...)
		}
	}
	return out
}

// lastBefore returns when the last packet of legs from relay to ua came
// at or before t, zero if none did.
func lastBefore(legs []rtp.Leg, relay, ua netip.AddrPort, t time.Time) time.Time {
	var last time.Time
	for _, g := range legs {
		for _, p := range g.Packets {
			if g.Key.Src == relay && g.Key.Dst == ua && !p.At.After(t) && p.At.After(last) {
				last = p.At
			}
		}
	}
	return last
}

// dDirOf returns the batch's transit bound of d through relay.
func dDirOf(b oracle.Batch, d judge.Direction, relay string) (time.Duration, error) {
	key := judge.DirKey(d.From, relay, d.To)
	v, ok := b.DDirMs[key]
	if !ok {
		return 0, errors.New("the oracle has no d_dir for " + key)
	}
	return ms(v), nil
}

// Cut returns the directions of call c, caller to callee, that injection
// in cuts: the caller to callee one for a port or half block, both for
// a relay stop, none for another injection.
func Cut(in runjson.Injection, c judge.Direction) []judge.Direction {
	switch in.Kind {
	case "port-block", "half-block":
		return []judge.Direction{c}
	case "stop-relay":
		return []judge.Direction{c, {CallID: c.CallID, From: c.To, To: c.From}}
	}
	return nil
}

// spared returns the directions that injection in leaves alone while it
// cuts the first of calls cs: the way back for a port or half block,
// both ways of every other call for a relay stop.
func spared(in runjson.Injection, cs []judge.Direction) []judge.Direction {
	switch in.Kind {
	case "port-block", "half-block":
		c := cs[0]
		return []judge.Direction{{CallID: c.CallID, From: c.To, To: c.From}}
	case "stop-relay":
		var out []judge.Direction
		for _, c := range cs[1:] {
			out = append(out, c, judge.Direction{CallID: c.CallID, From: c.To, To: c.From})
		}
		return out
	}
	return nil
}

// at returns [E_min, E_max] of in on the main time line, if known.
func at(in runjson.Injection) (judge.Interval, bool) {
	if in.EMinMain == nil || in.EMaxMain == nil {
		return judge.Interval{}, false
	}
	return judge.Interval{From: *in.EMinMain, To: *in.EMaxMain}, true
}

// legTo returns the relay's address for UA name of call c and the UA's.
func legTo(l judge.Legs, c judge.Direction, name string) (relay, ua netip.AddrPort) {
	if name == c.From {
		return l.RelayForCaller.RTP, l.Caller.RTP
	}
	return l.RelayForCallee.RTP, l.Callee.RTP
}

// gapsUnknown reports whether h cannot say if its control traffic has a
// gap: gaps count from the connect, and h has none.
func gapsUnknown(h runjson.CaptureHealth) bool {
	return h.Continuity.Control != "" && h.Ready.ConnectAt == nil
}

// pointHealth is what hs say of capture point id, as the judge checks it.
func pointHealth(hs []runjson.CaptureHealth, id string) evidence.Health {
	i := slices.IndexFunc(hs, func(h runjson.CaptureHealth) bool { return string(h.Capture) == id })
	if i < 0 {
		return evidence.Health{Reasons: []string{judge.ObservationCaptureReady.Reason("run.json has no health of " + id)}}
	}
	h := hs[i]
	e := evidence.Health{ReadyOK: h.Ready.OK, StopOK: h.Stop.OK, DropsOK: h.Drops.OK}
	for _, c := range []struct {
		ok  bool
		key judge.Key
	}{{h.Ready.OK, judge.ObservationCaptureReady}, {h.Stop.OK, judge.ObservationCaptureStop}, {h.Drops.OK, judge.ObservationCaptureDrops}} {
		if !c.ok {
			e.Reasons = append(e.Reasons, c.key.Reason("not ok in run.json"))
		}
	}
	if gapsUnknown(h) {
		e.ReadyOK = false
		e.Reasons = append(e.Reasons, judge.ObservationCaptureContinuity.Reason("the start of the call is not known, so gaps were not looked for"))
	}
	for _, g := range h.Continuity.Gaps {
		e.Gaps = append(e.Gaps, evidence.Gap{From: g.From, To: g.To})
	}
	return e
}

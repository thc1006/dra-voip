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
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/srtp"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Analyze judges the run in in.Dir, writes its analysis.File there and
// returns the outcome of in.Item. It fails if run.json or call.json cannot
// be read, or the oracle has no batch for the run. A capture that cannot be
// read is void, and so is what would hold by it, and the run does not count
// unless a failure overturns its item.
func Analyze(in Input) (Result, error) {
	in.Topology = in.Topology.WithAnyRelay(in.NoPick)
	r, call, pts, sight, err := load(in)
	if err != nil {
		return Result{}, err
	}
	b, err := in.Oracle.Batch(string(r.Environment))
	if err != nil {
		return Result{}, err
	}
	widthMax, err := in.Oracle.InjectionWidthLimit(string(r.Environment))
	if err != nil {
		return Result{}, err
	}
	cs := calls(r.Directions)
	a, legs := network(in, cs, call.Duration, pts)
	a.RunID = string(r.RunID)
	if len(sight.lost) > 0 {
		a.Judgments = append(a.Judgments, judge.Judgment{Kind: judge.CaptureCompleteness, Result: judge.Void, Reasons: sight.lost,
			Evidence: []string{NATPoints[1].ID}, EvidenceFrom: r.Start, EvidenceTo: r.End})
	}
	for _, p := range pts {
		if p.unread != nil {
			a.Judgments = append(a.Judgments, judge.Judgment{Kind: judge.CaptureCompleteness, Result: judge.Void, Reasons: []string{judge.ObservationInput.Reason(p.unread.Error())},
				Evidence: []string{p.ID}, EvidenceFrom: r.Start, EvidenceTo: r.End})
		}
	}
	if in.Fork != "" && len(cs) > 0 && len(pts) > 0 {
		c := g0a.Call{Caller: cs[0].From, Callee: cs[0].To, Duration: call.Duration}
		a.Judgments = append(a.Judgments, forked(r, in, c, pts, sight)...)
	}
	connects, byes := map[string]time.Time{}, map[string]time.Time{}
	spans, open := map[string]judge.Interval{}, map[string][]string{}
	for _, c := range cs {
		if len(pts) > 0 {
			var start time.Time
			start, connects[c.CallID], byes[c.CallID], _ = g0a.CallTimes(pts[0].udps, in.Topology, g0a.Call{Caller: c.From, Callee: c.To, Duration: call.Duration})
			spans[c.CallID], open[c.CallID] = callSpan(start, connects[c.CallID], byes[c.CallID], r.End)
			relay, _ := in.Topology.Relay(in.Topology.Sets[c.From])
			byPick := func(js []judge.Judgment) []judge.Judgment { return in.byPick(c.From, js) }
			p := sight.point(relay.Name)
			if name := in.named(legs[c.CallID].Legs); name != "" && slices.Contains(in.NoPick, c.From) {
				p, byPick = sight.point(name), func(js []judge.Judgment) []judge.Judgment { return js }
			}
			a.Judgments = append(a.Judgments, byPick(queried(in.Dir, []judge.Direction{c}, legs, sight.legs[p], p, in.Item.Query))...)
			if e, ok := relayErrors(in.Dir, c, relay.Name); ok && !slices.Contains(in.NoPick, c.From) {
				a.RelayErrors = append(a.RelayErrors, e)
			}
			if l, ok := legs[c.CallID]; ok && in.Item.CaseID == "M01" {
				a.Judgments = append(a.Judgments, byPick(everyLeg(c, l.Legs, pts, judge.Point{ID: p, Health: pointHealth(r.CaptureHealth, p), Need: spans[c.CallID]}))...)
			}
		}
	}
	// The run's first call is the one its injections cut, or that has a
	// direction without RTP all through.
	var never []judge.Direction
	var evs []judge.Judgment
	if len(cs) > 0 {
		c := cs[0]
		never = neverCarried(in, c)
		ran := func(id string) bool { return ranThrough(r, pts, id, byes) }
		voidUnseen(r.CaptureHealth, a.Judgments, in.Topology, sight, ran, c.CallID, spans, legs)
		if l, ok := legs[c.CallID]; ok {
			call := judge.Interval{From: connects[c.CallID], To: byes[c.CallID]}
			rules := injectionRules(r, ms(widthMax))
			bc := netemBatch(b, in, cs, c, judge.Direction{CallID: c.CallID, From: c.To, To: c.From})
			relay, _ := in.Topology.Relay(in.Topology.Sets[c.From])
			evs = in.eventsByPick(r.Injections, c.From, events(r.Injections, c, l.Legs, relay.Name, sight, bc, rules, call))
			evs = append(evs, in.byPick(c.From, negative(r.Injections, r.CaptureHealth, c, l.Legs, relay.Name, sight, bc, call.To, r.End))...)
			evs = append(evs, wholeNegative(in.Dir, c, never, l.Legs, r.CaptureHealth, sight, bc, spans[c.CallID], open[c.CallID])...)
			// What only the NAT is to stop must have reached it.
			if len(never) == 1 {
				evs = append(evs, forwarded(never[0], c, l.Legs, r.CaptureHealth, sight, spans[c.CallID], forwardGap+in.Netem[never[0].To]))
			}
		}
	}
	var mix *judge.Mix
	// The span each recording's anchors check around the injection that
	// cuts its direction.
	checked := map[string]anchors.Span{}
	// T2's jitter buffer delay is that of its callee's last packet.
	var t2 *runjson.JBDelay
	if in.Item.CaseID == "T2" && len(cs) > 0 && r.Seed != nil {
		jb := g0a.MeasureJBDelay(in.Dir, g0a.Call{Caller: cs[0].From, Callee: cs[0].To, Duration: call.Duration}, r.Injections, r.Seed.Value, g0a.OracleTone(in.Oracle))
		t2 = &jb
	}
	for _, rd := range r.Directions {
		d := judge.Direction{CallID: rd.CallID, From: string(rd.From), To: string(rd.To)}
		bd := netemBatch(b, in, cs, d)
		m, js, h := recording(in.Dir, d, bd, byes[d.CallID])
		for _, e := range evs {
			if e.Direction == d {
				js = append(js, e)
			}
		}
		l, ok := legs[d.CallID]
		if ok && r.Seed != nil {
			c := g0a.Call{Caller: l.caller, Callee: l.callee, Duration: call.Duration}
			src, dst := l.RelayForCallee.RTP, l.Callee.RTP
			if d.To == c.Caller {
				src, dst = l.RelayForCaller.RTP, l.Caller.RTP
			}
			h.recv, _ = align.PeerStream(sight.of(d.To), src, dst)
			h.clk, h.probes, h.clockVoid = recordingClock(r, d.To)
			from, _ := in.Topology.UA(d.From)
			to, _ := in.Topology.UA(d.To)
			var err error
			h.play, h.own, err = playFiles(in.Topology, in.Item, d.From, d.To, c, r.Seed.Value, g0a.OracleTone(in.Oracle))
			// A run with an injection has no PASS over the whole call,
			// unless a UA or the relay is to refuse what it sends, and a
			// negative one only in a direction beside one without RTP.
			beside := len(never) > 0 && !slices.Contains(never, d)
			whole := !slices.ContainsFunc(r.Injections, func(i runjson.Injection) bool { return i.Kind != "replayed-srtp" && i.Kind != "wrong-key-srtp" })
			if err == nil && whole && (in.Item.Declared == "pass" || in.Item.Declared == "fail" || beside) {
				am, ajs, x := audio(d, h, in.Oracle, bd, spans[d.CallID], open[d.CallID], to.Tone, from.Tone, in.Item.Declared != "fail")
				m.Frames, m.Coverage, m.Mix, m.EndMarker = am.Frames, am.Coverage, am.Mix, am.EndMarker
				mix = cmp.Or(mix, x)
				js = append(js, ajs...)
			}
			for _, inj := range r.Injections {
				span, known := at(inj)
				if !known || !inj.Observed {
					continue
				}
				// The cells before an injection must pass both ways.
				if d.CallID == cs[0].CallID && Cut(inj, cs[0]) != nil {
					js = append(js, preCells(d, h, in, bd, span, connects[d.CallID], from.Tone))
				}
				if slices.Contains(spared(inj, cs), d) {
					js = append(js, unaffected(d, h, in.Oracle, bd, span, byes[cs[0].CallID], from.Tone))
					continue
				}
				if !slices.Contains(Cut(inj, cs[0]), d) {
					continue
				}
				if s, ok := anchors.Checked(h.r, span.From.UnixNano(), span.To.Add(ms(tailMs(bd))).UnixNano(), h.clk.EpsilonRel); ok {
					checked[d.To] = s
				}
				relay, _ := in.Topology.Relay(in.Topology.Sets[c.Caller])
				js = append(js, in.byPick(c.Caller, negativeAudio(d, h, in.Oracle, bd, span, inj.Kind, relay.Name, byes[d.CallID], from.Tone))...)
			}
			if slices.Contains(never, d) {
				js = append(js, negativeWhole(d, h, in.Oracle, bd, spans[d.CallID], from.Tone)...)
			}
			if in.Item.Declared == "condition" {
				var jb *runjson.JBDelay
				if d == cs[0] {
					jb = t2
				}
				js = append(js, timing(d, h, in.Oracle, bd, &m, jb))
			}
		}
		a.Directions = append(a.Directions, m)
		a.Judgments = append(a.Judgments, judge.Combine(js, false)...)
	}
	// Nothing holds by a capture that cannot be read.
	for i, j := range a.Judgments {
		if k := slices.IndexFunc(pts, func(p seen) bool { return p.unread != nil && slices.Contains(j.Evidence, p.ID) }); k >= 0 && j.Result == judge.Holds {
			a.Judgments[i].Result, a.Judgments[i].Reasons = judge.Void, []string{judge.ObservationInput.Reason(pts[k].unread.Error())}
		}
	}
	number(a.Judgments)
	if err := analysis.Write(in.Dir, a); err != nil {
		return Result{}, err
	}
	var end time.Time
	for _, c := range cs {
		b := byes[c.CallID]
		if b.IsZero() {
			end = time.Time{}
			break
		}
		if b.After(end) {
			end = b
		}
	}
	var bye time.Time
	if len(cs) > 0 {
		bye = byes[cs[0].CallID]
	}
	ps, missed := premises(in.Dir, r, uaHealth(r, sight), end, bye, checked)
	s := baseline.Seen{Judgments: a.Judgments, Premises: ps, Missed: missed, Mix: mix}
	o, why := baseline.Outcome(in.Item, s)
	if !baseline.Overturned(in.Item, a.Judgments) {
		for _, p := range pts {
			if p.unread != nil {
				o.NotCounted, o.Holds = append(o.NotCounted, runjson.Reason(judge.ObservationInput.Reason(p.unread.Error()))), false
			}
		}
	}
	return Result{a, s, o, why}, nil
}

// noACK and noBYE say which end of a call a capture does not show.
var (
	noACK = judge.ObservationInput.Reason("the capture has no ACK, so the start of the call is not known")
	noBYE = judge.ObservationInput.Reason("the capture has no BYE, so the end of the call is not known")
)

// callSpan returns a call's span, from connect to bye. Without a connect
// it starts at the call's INVITE, at start, and without a bye it ends
// with the run, at end; open says why.
func callSpan(start, connect, bye, end time.Time) (span judge.Interval, open []string) {
	if connect.IsZero() {
		open = append(open, noACK)
	}
	if bye.IsZero() {
		open = append(open, noBYE)
	}
	return judge.CallInterval(cmp.Or(connect, start), cmp.Or(bye, end)), open
}

// netemBatch returns b with the delay in.Netem gives the receiver of each
// direction of ds, of calls cs, added to that direction's network delay
// bound, and the largest such delay to the network delay prior of the
// derived tail bound.
func netemBatch(b oracle.Batch, in Input, cs []judge.Direction, ds ...judge.Direction) oracle.Batch {
	var most float64
	b.DDirMs = maps.Clone(b.DDirMs)
	for _, d := range ds {
		dt, ok := in.Netem[d.To]
		i := slices.IndexFunc(cs, func(c judge.Direction) bool { return c.CallID == d.CallID })
		if !ok || i < 0 {
			continue
		}
		relay, _ := in.Topology.Relay(in.Topology.Sets[cs[i].From])
		add := float64(dt) / float64(time.Millisecond)
		if key := judge.DirKey(d.From, relay.Name, d.To); b.DDirMs[key] > 0 {
			b.DDirMs[key] += add
		}
		most = max(most, add)
	}
	b.Derivation.DDirPriorMs += most
	if b.Derivation.TotalMs > 0 {
		b.Derivation.TotalMs += most
	}
	return b
}

// load reads the run.json, call and captures of the run in in.Dir.
func load(in Input) (runjson.Run, g0a.Call, []seen, sights, error) {
	var sight sights
	f, err := os.Open(filepath.Join(in.Dir, "run.json"))
	if err != nil {
		return runjson.Run{}, g0a.Call{}, nil, sight, err
	}
	r, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close()); err != nil {
		return runjson.Run{}, g0a.Call{}, nil, sight, err
	}
	// CheckSIP takes only a call that g0run could run.
	call, err := g0a.ReadCall(in.Dir)
	if err != nil {
		return runjson.Run{}, g0a.Call{}, nil, sight, err
	}
	pts, sight, err := points(in)
	if err != nil {
		return runjson.Run{}, g0a.Call{}, nil, sight, err
	}
	for _, p := range pts {
		for i := range r.CaptureHealth {
			if h := &r.CaptureHealth[i]; p.unread != nil && string(h.Capture) == p.ID {
				h.Ready.OK, h.Stop.OK, h.Drops.OK = false, false, false
			}
		}
	}
	return r, call, pts, sight, nil
}

// Unobserved judges, as Analyze does, the preconditions of each injection
// of run r, in in.Dir, that its observer did not see take effect: g0run
// cannot write run.json without them. It returns none when the capture
// lacks the SDPs of r's first call, which such an injection cuts.
func Unobserved(in Input, r runjson.Run) ([]judge.Judgment, error) {
	in.Topology = in.Topology.WithAnyRelay(in.NoPick)
	ins := slices.DeleteFunc(slices.Clone(r.Injections), func(i runjson.Injection) bool { return i.Observed })
	cs := calls(r.Directions)
	if len(ins) == 0 || len(cs) == 0 {
		return nil, nil
	}
	call, err := g0a.ReadCall(in.Dir)
	if err != nil {
		return nil, err
	}
	pts, sight, err := points(in)
	if err = cmp.Or(err, noCapture(pts)); err != nil {
		return nil, err
	}
	b, err := in.Oracle.Batch(string(r.Environment))
	if err != nil {
		return nil, err
	}
	c := cs[0]
	_, legs := network(in, cs[:1], call.Duration, pts)
	l, ok := legs[c.CallID]
	if !ok {
		return nil, nil
	}
	_, connect, bye, _ := g0a.CallTimes(pts[0].udps, in.Topology, g0a.Call{Caller: c.From, Callee: c.To, Duration: call.Duration})
	b = netemBatch(b, in, cs, c, judge.Direction{CallID: c.CallID, From: c.To, To: c.From})
	relay, _ := in.Topology.Relay(in.Topology.Sets[c.From])
	js := in.eventsByPick(ins, c.From, events(ins, c, l.Legs, relay.Name, sight, b, injectionRules(r, 0), judge.Interval{From: connect, To: bye}))
	number(js)
	return js, nil
}

// noCapture returns why captures of pts cannot be read, or nil.
func noCapture(pts []seen) error {
	var errs []error
	for _, p := range pts {
		errs = append(errs, p.unread)
	}
	return errors.Join(errs...)
}

// points reads the captures of in's points, and which point sees each
// host. A capture that cannot be read has no datagrams.
func points(in Input) ([]seen, sights, error) {
	var pts []seen
	sight := sights{legs: map[string][]rtp.Leg{}, hosts: in.HostPoints, noHost: in.NoHost}
	for _, p := range in.Points {
		udps, st, err := capture.ReadUDP(filepath.Join(in.Dir, p.Path))
		if err != nil {
			udps, err = nil, fmt.Errorf("capture %s: %s", p.ID, g0a.MaskText(in.Dir, err.Error()))
		}
		pts = append(pts, seen{Point: p, udps: udps, st: st, unread: err})
	}
	if in.Keys != nil && len(pts) > 0 && pts[0].unread == nil {
		keys, err := in.Keys(pts[0].udps)
		for i := range pts {
			if err == nil {
				pts[i].sealed = pts[i].udps
				pts[i].udps, _, err = srtp.Open(pts[i].sealed, keys)
			}
		}
		if err != nil {
			return nil, sights{}, err
		}
	}
	if in.NAT != nil {
		i := slices.IndexFunc(pts, func(p seen) bool { return p.ID == NATPoints[1].ID })
		if i < 0 {
			return nil, sights{}, errors.New("a run behind a NAT needs the capture point " + NATPoints[1].ID)
		}
		u := slices.IndexFunc(in.Topology.UAs, func(u topology.UA) bool { return in.NAT.Inside.Contains(u.IP) })
		if u < 0 {
			return nil, sights{}, fmt.Errorf("no UA of the topology is in %v, behind the NAT", in.NAT.Inside)
		}
		for j := range pts {
			if j == i {
				continue
			}
			flows := in.NAT.Align(pts[i].udps, pts[j].udps)
			lost := in.NAT.Unpaired(in.Topology.UAs[u].IP, pts[j].udps, flows)
			for _, f := range lost {
				why := judge.ObservationInput.Reason(fmt.Sprintf("the capture %s has no datagram of the flow %v to %v", pts[i].ID, f.Outer, f.Remote))
				if !slices.Contains(sight.lost, why) {
					sight.lost = append(sight.lost, why)
				}
			}
			// Only a NAT that keeps the ports tells where a lost flow is inside.
			if in.NAT.Mode == nat.Preserve {
				flows = append(flows, lost...)
			}
			pts[j].udps = nat.Unmap(pts[j].udps, flows)
		}
	}
	for _, p := range pts {
		sight.legs[p.ID], _ = rtp.Group(p.ID, p.udps)
		sight.first = cmp.Or(sight.first, p.ID)
		if slices.ContainsFunc(p.sealed, func(u capture.UDP) bool { return srtp.IsSRTP(u.Payload) }) {
			sight.srtp = append(sight.srtp, p.ID)
		}
	}
	for host, id := range in.HostPoints {
		if _, ok := sight.legs[id]; !ok {
			return nil, sights{}, fmt.Errorf("host %s: no capture point %s", host, id)
		}
	}
	return pts, sight, nil
}

// injectionRules are the rules for the injections of run r, whose width
// may be at most widthMax. Only G0a's container runtime gives a stopped
// relay a FinishedAt.
func injectionRules(r runjson.Run, widthMax time.Duration) judge.InjectionRules {
	return judge.InjectionRules{WidthMax: widthMax, FinishedAt: !r.Libvirt()}
}

// recordingClock says how the recording of UA ua in run r relates to the
// main time line: on the lab it runs on its VM's clock, whose offset theta
// from the host's is within the largest epsilon_rel the probes of that
// VM, in file probes, measured. why are the reasons that void that bound,
// as run.json's rule gives them.
func recordingClock(r runjson.Run, ua string) (c judge.Clocks, probes string, why []string) {
	if !r.Libvirt() {
		return judge.Clocks{}, "", nil
	}
	i := slices.IndexFunc(r.UAs, func(u runjson.UA) bool { return string(u.Name) == ua })
	if i < 0 || r.Clocks == nil {
		return judge.Clocks{}, "", []string{judge.ObservationInput.Reason("run.json has no VM or no clocks of " + ua)}
	}
	vm := r.UAs[i].Host
	k := slices.IndexFunc(r.Clocks.Probes, func(p runjson.Probes) bool { return p.VM == vm && p.MaxEpsilonMs != nil })
	if k < 0 {
		return judge.Clocks{}, "", []string{judge.ObservationInput.Reason("run.json has no epsilon_rel of " + string(vm))}
	}
	p := r.Clocks.Probes[k]
	for _, key := range r.Clocks.Void()[p.File] {
		why = append(why, judge.Key(key).Reason("the clock of "+string(vm)))
	}
	return judge.Clocks{VM: true, EpsilonRel: int64(*p.MaxEpsilonMs * float64(time.Millisecond))}, string(p.File), why
}

// uaHealth is the health of the capture points of r where s sees the UAs
// of its directions, which the negative columns read: the bridge in G0a,
// the UAs' taps in G0b.
func uaHealth(r runjson.Run, s sights) []runjson.CaptureHealth {
	var out []runjson.CaptureHealth
	for _, h := range r.CaptureHealth {
		if slices.ContainsFunc(r.Directions, func(d runjson.Direction) bool {
			return string(h.Capture) == s.point(string(d.From)) || string(h.Capture) == s.point(string(d.To))
		}) {
			out = append(out, h)
		}
	}
	return out
}

// sights are the RTP legs each capture point saw, by its ID, and the
// point that sees each host's own traffic; first for a host not in hosts.
// srtp are the points that saw SRTP, opened or not.
// noHost are the points of VMs without a host of the topology.
// lost has a reason for each flow through in.NAT that its inside lacks.
type sights struct {
	legs   map[string][]rtp.Leg
	srtp   []string
	hosts  map[string]string
	noHost []string
	first  string
	lost   []string
}

// point returns the ID of the capture point that sees host.
func (s sights) point(host string) string { return cmp.Or(s.hosts[host], s.first) }

// of returns the legs the point of host saw.
func (s sights) of(host string) []rtp.Leg { return s.legs[s.point(host)] }

// seen is what a capture point saw.
type seen struct {
	Point
	udps   []capture.UDP
	st     capture.Stats
	sealed []capture.UDP // udps as captured, where in.Keys opened them
	unread error         // why the capture cannot be read
}

// calls returns each call of ds, caller to callee: the first direction
// run.json records of it.
func calls(ds []runjson.Direction) []judge.Direction {
	var out []judge.Direction
	have := map[string]bool{}
	for _, d := range ds {
		if !have[d.CallID] {
			have[d.CallID] = true
			out = append(out, judge.Direction{CallID: d.CallID, From: string(d.From), To: string(d.To)})
		}
	}
	return out
}

// network judges what the capture points saw of each call on in's topology,
// of duration dur: its SDPs, as the first point saw them, and the datagrams
// and RTCP at each point. A call whose SDPs are not all seen is not
// measured, and those checks are void.
func network(in Input, cs []judge.Direction, dur time.Duration, pts []seen) (analysis.Analysis, map[string]callLegs) {
	t := in.Topology
	var a analysis.Analysis
	legs := map[string]callLegs{}
	for _, p := range pts {
		a.Parse = append(a.Parse, judge.Parse{Path: p.Path, UnparsedSIP: unparsedSIP(t, p.udps),
			Unreassembled: p.st.FragmentsDropped})
	}
	for _, d := range cs {
		c := g0a.Call{Caller: d.From, Callee: d.To, Duration: dur}
		var sdps judge.CallSDPs
		if len(pts) > 0 {
			l, _ := g0a.CheckSIP(pts[0].udps, t, c)
			sdps = l.SDPs
			sdps.Evidence = pts[0].ID
		}
		relay, err := t.Relay(t.Sets[c.Caller])
		if why := unseen(sdps, err); why != "" {
			a.Judgments = append(a.Judgments, unmeasured(d, why)...)
			continue
		}
		l, js := judge.JudgeSDP(d, sdps, relay)
		if slices.Contains(in.NoPick, c.Caller) {
			voidPick(js, d, sdps, t.Relays)
		}
		legs[d.CallID] = callLegs{l, d.From, d.To}
		a.SDPs = append(a.SDPs, analysis.SDPs(sdps)...)
		for _, p := range pts {
			rtcp := judge.RTCPDatagrams(l, p.udps)
			groups, _ := rtp.Group(p.ID, p.udps)
			// The way of a packet counts also when no key opens it.
			sent := p.udps
			if p.sealed != nil {
				sent = p.sealed
			}
			js = append(js, judge.JudgePackets(d, l, sent, p.ID, false), judge.RTCPSeen(d, l, rtcp, groups, p.ID))
			a.RTCP = append(a.RTCP, analysis.RTCPLegs(p.ID, judge.RTCPRecord(rtcp))...)
		}
		a.Judgments = append(a.Judgments, js...)
	}
	return a, legs
}

// everyLeg judges at capture point p of pts, the relay's, which every leg
// of call c with legs l passes, that each leg carried RTCP during the call.
// Only M01, whose run stands for M02 too, needs that.
func everyLeg(c judge.Direction, l judge.Legs, pts []seen, p judge.Point) []judge.Judgment {
	i := slices.IndexFunc(pts, func(s seen) bool { return s.ID == p.ID })
	rtcp := slices.DeleteFunc(judge.RTCPDatagrams(l, pts[i].udps), func(u capture.UDP) bool {
		return u.At.Before(p.Need.From) || u.At.After(p.Need.To)
	})
	return judge.RTCPLegs(c, l, []judge.RTCPPoint{{Point: p, RTCP: rtcp}})
}

// named returns the relay that both SDPs of the call with legs l name, or
// "". Every leg of the call passes its tap, whichever relay Kamailio chose.
func (in Input) named(l judge.Legs) string {
	for _, r := range in.Topology.Relays {
		if r.InMedia(l.RelayForCaller.RTP) && r.InMedia(l.RelayForCallee.RTP) {
			return r.Name
		}
	}
	return ""
}

// noPick is why a judgment that needs the relay Kamailio chose is void.
var noPick = judge.ObservationInput.Reason("the relay that Kamailio chose is not known")

// notObserved is why an injection that its observer did not see is invalid,
// whatever the relay.
var notObserved = judge.ObservationInput.Reason("the injection was not observed")

// byPick returns js of caller's call, which read the tap or the bounds of
// the relay of its set: void when Kamailio may have chosen another. The
// sender's evidence and the capture completeness do not depend on the relay.
func (in Input) byPick(caller string, js []judge.Judgment) []judge.Judgment {
	if !slices.Contains(in.NoPick, caller) {
		return js
	}
	for i, j := range js {
		if j.Kind == judge.SenderEvidence || j.Kind == judge.CaptureCompleteness {
			continue
		}
		if j.Result != judge.Void {
			js[i].Result, js[i].Reasons = judge.Void, nil
		}
		js[i].Reasons = append(js[i].Reasons, noPick)
	}
	return js
}

// eventsByPick is byPick of js, what events returned for ins on caller's
// call. An injection that was not observed is invalid on any relay.
func (in Input) eventsByPick(ins []runjson.Injection, caller string, js []judge.Judgment) []judge.Judgment {
	if !slices.Contains(in.NoPick, caller) {
		return js
	}
	js = in.byPick(caller, js)
	for i, j := range js {
		if slices.ContainsFunc(ins, func(x runjson.Injection) bool { return !x.Observed && slices.Contains(j.Evidence, string(x.ID)) }) {
			js[i].Result, js[i].Reasons = judge.InjectionInvalid, []string{notObserved, noPick}
		}
	}
	return js
}

// voidPick voids the SDP judgments of js, JudgeSDP's of call d, when all of
// them hold on one of relays: whether Kamailio chose that one is not known.
// SDPs that no single relay explains stay judged.
func voidPick(js []judge.Judgment, d judge.Direction, s judge.CallSDPs, relays []topology.Relay) {
	if !slices.ContainsFunc(relays, func(r topology.Relay) bool {
		_, on := judge.JudgeSDP(d, s, r)
		return !slices.ContainsFunc(on, func(j judge.Judgment) bool { return j.Kind == judge.SDP && j.Result != judge.Holds })
	}) {
		return
	}
	for i := range js {
		if js[i].Kind == judge.SDP {
			js[i].Result, js[i].Reasons = judge.Void, []string{noPick}
		}
	}
}

// callLegs are a call's legs, with its caller and callee.
type callLegs struct {
	judge.Legs
	caller, callee string
}

// number gives each of js an ID: its kind and its place among those of
// that kind.
func number(js []judge.Judgment) {
	n := map[judge.Kind]int{}
	for i, j := range js {
		n[j.Kind]++
		js[i].ID = fmt.Sprintf("%s-%d", j.Kind, n[j.Kind])
	}
}

// unseen says why the SDPs of a call cannot be judged: the capture lacks
// one of its messages, or relayErr says its relay is not known.
func unseen(s judge.CallSDPs, relayErr error) string {
	for _, m := range []struct {
		role string
		msg  judge.SDPMsg
	}{{"offer", s.Offer}, {"relay's offer", s.RelayOffer}, {"relay's answer", s.RelayAnswer}, {"answer", s.Answer}} {
		if m.msg.At.IsZero() {
			return "the capture has no message with the " + m.role
		}
	}
	if relayErr != nil {
		return relayErr.Error()
	}
	return ""
}

// unmeasured returns the void sdp, packets and rtcp judgments of call d,
// which rest on its SDPs, for why.
func unmeasured(d judge.Direction, why string) []judge.Judgment {
	back := judge.Direction{CallID: d.CallID, From: d.To, To: d.From}
	var out []judge.Judgment
	for _, j := range []judge.Judgment{{Direction: d, Kind: judge.SDP}, {Direction: back, Kind: judge.SDP},
		{Direction: d, Kind: judge.Packets}, {Direction: d, Kind: judge.RTCP}} {
		j.Result, j.Reasons = judge.Void, []string{judge.ObservationInput.Reason(why)}
		out = append(out, j)
	}
	return out
}

// unparsedSIP counts the datagrams to or from t's SIP port that are
// neither SIP nor a keep-alive.
func unparsedSIP(t topology.Topology, udps []capture.UDP) int {
	n := 0
	for _, u := range udps {
		if u.Src.Port() != t.SIPPort && u.Dst.Port() != t.SIPPort {
			continue
		}
		if _, err := sipmsg.Parse(u.Payload); err != nil && !errors.Is(err, sipmsg.ErrKeepAlive) {
			n++
		}
	}
	return n
}

// playFiles returns the play files of from and to in call c of a run of
// it, as the run wrote them with tone tn at the phase seed picks.
func playFiles(t topology.Topology, it baseline.Item, from, to string, c g0a.Call, seed uint64, tn g0a.Tone) (play, own playfile.Spec, err error) {
	play, err = g0a.PlaySpec(t, from, c, seed, tn)
	if it.CaseID == "selftest" && it.Variant == "4a" && from == c.Callee {
		play, err = g0a.MixedSpec(t, c, g0a.SelfTest4aMix(t), seed, tn)
	}
	own, oerr := g0a.PlaySpec(t, to, c, seed, tn)
	return play, own, errors.Join(err, oerr)
}

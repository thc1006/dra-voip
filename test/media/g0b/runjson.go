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

package g0b

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/evidence"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Evidence returns the run.json record of G0b run s of call c, on the lab
// of d with the machine sets of rc.
func Evidence(s Session, d Deps, rc RunContext, c g0a.Call) (runjson.Run, error) {
	r := runjson.Run{SchemaVersion: runjson.SchemaVersion, CaseID: "M01", RunID: runjson.RunID(s.RunID), Attempt: 1,
		Purpose: "smoke", Environment: "g0b", Start: s.Start.UTC(), End: s.End.UTC(), Commits: d.Commits}
	r.Commits.Lab = runjson.Commit(d.Build.Commit)
	for _, why := range notStarted(s) {
		r.NotStarted = append(r.NotStarted, runjson.Reason(printable(why)))
	}
	var err error
	if r.Files, err = listFiles(rc.Dir, evidenceFiles(rc, c, d.G2)); err != nil {
		return r, err
	}
	ref := refs(r.Files)
	if s.Item == nil {
		r.Smoke, r.Seed = smokeChecks(s), &runjson.Seed{Value: 0}
	} else {
		r.CaseID, r.Variant, r.Purpose = s.Item.CaseID, runjson.Variant(s.Item.Variant), cmp.Or(s.Item.Purpose, "baseline")
		r.Seed = &runjson.Seed{Value: s.Item.Seed}
		switch r.Purpose {
		case "calibration":
			why := runjson.Reason(judge.ExecutionNotJudged.Reason("g0run suite analyze measures the run"))
			r.Calibration = &runjson.Calibration{ExcludedReason: why}
		case "formal":
			// An attempt of a case in the lab, which its verdict judges.
			r.Environment, r.Role, r.OracleSHA256 = "lab", "formal", runjson.SHA256(s.Item.OracleSHA256)
			r.Series, r.Attempt, r.PlanSHA256 = s.Item.Series, s.Item.Attempt, runjson.SHA256(s.Item.PlanSHA256)
			r.Verdict = unjudged(r.NotStarted)
			// Its call left no UAs, and run.json takes no oracle without.
			if v := Unprepared(rc.Dir, r); v != nil {
				r.Verdict, r.OracleSHA256 = v, ""
			}
		default:
			r.Outcome, r.OracleSHA256 = notJudged(s.Item, rc.Dir, c, r.NotStarted), runjson.SHA256(s.Item.OracleSHA256)
		}
	}
	r.Build = build(s, d)
	images, err := buildImages(d, rc.Dir)
	if err != nil {
		return r, err
	}
	// Held back before preRun read the lab: only what the runner had, the
	// images as the lab build records them.
	if len(s.Gates.Ran) == 0 && len(r.NotStarted) > 0 {
		r.Start, r.Build = r.End, runjson.Build{}
		for _, im := range images {
			r.Build.Images = append(r.Build.Images, runjson.Image{Name: im.Name, Ref: im.Ref, ID: runjson.ImageID(im.ID)})
		}
		return r, nil
	}
	r.Build.Images = g0a.BuildImages(rc.Dir, images, ref)
	pjsua, _ := rc.Item.pjsua()
	if r.Build.Pjsua, err = g0a.PjsuaBuild(filepath.Join(rc.Dir, "images", pjsua)); err != nil {
		return r, err
	}
	if err := tools(&r.Build.Tools, images, rc.Dir); err != nil {
		return r, err
	}
	if err := recordInjections(&r, rc); err != nil {
		return r, err
	}
	if err := kubeConfigSums(r.Build.Kubernetes, d.Lab, rc.Dir); err != nil {
		return r, err
	}
	if r.Kamailio, err = kamailioRecord(d, rc, r.Files); err != nil {
		return r, err
	}
	// The call starts only once the relays and both UAs run their images.
	if len(r.NotStarted) == 0 && !s.CallEnd.IsZero() {
		if r.UAs, r.Relays, err = processes(d, c, s.Item, ref); err != nil {
			return r, err
		}
	}
	if r.Purpose == "formal" && len(r.NotStarted) == 0 && len(r.UAs) == 0 && r.OracleSHA256 != "" {
		r.Verdict, r.OracleSHA256 = uncalled(s.Execution), ""
	}
	// A UA that left no record measured nothing: its VM's clock is not
	// read, and its legs are not measured.
	krc := rc
	if r.UAs != nil {
		krc.Sets.Clock = slices.DeleteFunc(slices.Clone(rc.Sets.Clock), func(vm string) bool {
			v, _ := d.Lab.VM(vm)
			return v.Role == lab.RoleUA && !slices.ContainsFunc(r.UAs, func(u runjson.UA) bool { return u.Host == runjson.Name(vm) })
		})
	}
	r.Clocks = clocks(s, krc, ref)
	chrony(r.Clocks, s, krc, ref)
	if r.Lab, err = labRecord(s, d, rc, ref); err != nil {
		return r, err
	}
	// The monitors must cover the probes, from the first to the last.
	for _, p := range r.Clocks.Probes {
		m := r.Lab.Measure
		if m == nil {
			m = &runjson.Interval{From: p.FirstAt, To: p.LastAt}
			r.Lab.Measure = m
		}
		if p.FirstAt.Before(m.From) {
			m.From = p.FirstAt
		}
		if p.LastAt.After(m.To) {
			m.To = p.LastAt
		}
	}
	if len(r.NotStarted) == 0 {
		if r.Captures, err = bridgeCapture(rc.Dir, r.Build.Tools); err != nil {
			return r, err
		}
		markers, err := readMarkers(rc.Dir)
		if err != nil {
			return r, err
		}
		jc, _ := s.Item.judged(c)
		calls := s.Item.calls(jc)
		t, err := callTopology(d, rc.Dir, calls)
		if err != nil {
			return r, err
		}
		// A run without the capture has none of its calls.
		var n *nat.NAT
		if s.Item.behindNAT() {
			if t, n, err = natCapture(&r, rc.Dir, d.Lab, s.Item, t, jc); err != nil {
				return r, err
			}
		}
		_ = recordBridgeCalls(&r, rc.Dir, t, calls, markers, n)
		if err := tapCaptures(&r, rc.Dir, d.Lab, t, jc, markers, n); err != nil {
			return r, err
		}
		if err := relayCaptures(&r, rc.Dir, d.Lab, t, jc, n); err != nil {
			return r, err
		}
		if s.Item.overDTLS() && s.Item.Netem != nil {
			excuseHandshakes(&r, rc.Dir, d.Lab, t, jc, s.Item.Netem.Hold()+handshakeSlack)
		}
	}
	if r.UAs != nil {
		recorded := func(ua string) bool {
			return slices.ContainsFunc(r.UAs, func(u runjson.UA) bool { return string(u.Name) == ua })
		}
		r.Resolved.RelayPorts = slices.DeleteFunc(r.Resolved.RelayPorts, func(p runjson.RelayPort) bool { return !recorded(p.UA) })
		r.Directions = slices.DeleteFunc(r.Directions, func(d runjson.Direction) bool { return !recorded(string(d.From)) || !recorded(string(d.To)) })
	}
	return r, nil
}

// callTopology is the topology of calls, those of the run in dir: on the G2
// path the one with the relays Kamailio chose, and while those are not
// known, one without a set for the callers.
func callTopology(d Deps, dir string, calls []g0a.Call) (topology.Topology, error) {
	if !d.G2 {
		return d.Topology, nil
	}
	t, ok, err := runTopology(dir)
	if ok {
		return t, err
	}
	t = d.Topology
	t.Sets = maps.Clone(t.Sets)
	for _, c := range calls {
		delete(t.Sets, c.Caller)
	}
	return t, nil
}

// unjudged is the verdict of a formal run before path judge judges it:
// BLOCKED by why it did not start, or else INVALID, not judged.
func unjudged(notStarted []runjson.Reason) *runjson.Verdict {
	if len(notStarted) > 0 {
		return &runjson.Verdict{Value: "BLOCKED", Cause: "environment", Reasons: notStarted}
	}
	why := runjson.Reason(judge.ExecutionNotJudged.Reason("path judge has not judged the run"))
	return &runjson.Verdict{Value: "INVALID", Cause: "unknown", Reasons: []runjson.Reason{why}}
}

// uncalled is the verdict of a formal run without the record of a UA: there
// is no call to judge. It names the first of the run's steps that failed.
func uncalled(execution []string) *runjson.Verdict {
	why := "the call left no record of its UAs"
	if len(execution) > 0 {
		why += ": " + strings.TrimPrefix(execution[0], "execution/")
	}
	return &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: []runjson.Reason{runjson.Reason(printable(judge.ExecutionPremise.Reason(why)))}}
}

// recordBridgeCalls is g0a.RecordBridgeCalls; tests replace it.
var recordBridgeCalls = g0a.RecordBridgeCalls

// wrapperPremises are the premises the callee's wrapper.log shows, by the
// signals the wrapper must have sent.
var wrapperPremises = map[baseline.Premise][]string{
	baseline.PremiseWrapperKill: {"KILL"},
	baseline.PremiseStopAndCont: {"STOP", "CONT"},
}

// notJudged is the outcome of a run of it, call c in dir, that nothing
// judged: what it declares, and that the run does not count when it did
// not start, when the callee's wrapper.log lacks a signal a premise of it
// needs, or when it is a check.
func notJudged(it *Item, dir string, c g0a.Call, notStarted []runjson.Reason) *runjson.Outcome {
	o, _ := baseline.Outcome(it.Item, baseline.Seen{})
	notJudged := runjson.Reason(judge.ExecutionNotJudged.Reason("g0run does not judge runs"))
	o.Reasons, o.NotCounted = []runjson.Reason{notJudged}, nil
	if len(notStarted) > 0 {
		o.Reasons, o.NotCounted = notStarted, notStarted
		return &o
	}
	sent := wrapperLog(filepath.Join(dir, c.Callee, "out", "wrapper.log"))
	// The other premises are the analyzer's to check.
	reached := slices.DeleteFunc(slices.Clone(it.Premises), func(p baseline.Premise) bool {
		need, ok := wrapperPremises[p]
		return ok && slices.ContainsFunc(need, func(s string) bool { return sent[s] == nil })
	})
	if p, _ := baseline.Outcome(it.Item, baseline.Seen{Premises: reached}); len(p.NotCounted) > 0 {
		o.Reasons, o.NotCounted = append(p.NotCounted, notJudged), p.NotCounted
	}
	// A check also says why it counts toward nothing.
	if it.Purpose == "check" {
		o.Reasons, o.NotCounted = slices.Concat(o.Reasons, []runjson.Reason{checkRun}), slices.Concat(o.NotCounted, []runjson.Reason{checkRun})
	}
	return &o
}

// unobserved is offline.Unobserved; tests replace it.
var unobserved = offline.Unobserved

// judgeUnobserved adds to r, the run of rc, the judgments of the
// injections its observers did not see take effect, which run.json
// needs: it writes them to the analysis file, lists that file and adds
// their reasons to r's outcome, if r has one.
func judgeUnobserved(r *runjson.Run, rc RunContext) error {
	if rc.Item == nil {
		return nil
	}
	in, err := AnalysisInput(rc.Dir, rc.Item.Item, rc.Item.Oracle)
	if err != nil {
		return err
	}
	js, err := unobserved(in, *r)
	if err != nil || len(js) == 0 {
		return err
	}
	if err := analysis.Write(rc.Dir, analysis.Analysis{RunID: string(r.RunID), Judgments: js}); err != nil {
		return err
	}
	sum, n, err := g0a.HashFile(filepath.Join(rc.Dir, analysis.File))
	if err != nil {
		return err
	}
	r.Files = append(r.Files, runjson.File{ID: "analysis", Kind: "analysis", Path: analysis.File, SHA256: runjson.SHA256(sum), Bytes: n})
	for _, j := range js {
		r.Judgments = append(r.Judgments, g0a.Judgment(j))
		for _, why := range j.Reasons {
			if o := r.Outcome; o != nil && !slices.Contains(o.Reasons, runjson.Reason(why)) {
				o.Reasons = append(o.Reasons, runjson.Reason(why))
			}
		}
	}
	return nil
}

// checkRun is why a check run counts toward no baseline.
const checkRun runjson.Reason = "execution/check-run: g0run lab variant -purpose check counts toward no baseline"

// wrapperLog returns the lines pjsua's wrapper logged in name, split into
// words, by the signal each names in its third word; none without a log.
func wrapperLog(name string) map[string][]string {
	b, _ := os.ReadFile(name)
	sent := map[string][]string{}
	for l := range strings.Lines(string(b)) {
		if f := strings.Fields(l); len(f) == 4 {
			sent[f[2]] = f
		}
	}
	return sent
}

// pauseSlack is how far a gap may reach past each end of a logged pause.
const pauseSlack = 100 * time.Millisecond

// wrapperPause returns the pause in sent, a wrapperLog, from the end of its
// STOP to the start of its CONT; nil when it has none.
func wrapperPause(sent map[string][]string) *runjson.Interval {
	stop, cont := sent["STOP"], sent["CONT"]
	if stop == nil || cont == nil {
		return nil
	}
	from, err := offline.WrapperTime(stop[1])
	to, cerr := offline.WrapperTime(cont[0])
	if errors.Join(err, cerr) != nil {
		return nil
	}
	return &runjson.Interval{From: from, To: to}
}

// bridgeCapture is the capture of the lab's media bridge by the lab host's
// tcpdump, whose versions are in t, from the files of the run in dir. A
// run stopped before its captures has none.
func bridgeCapture(dir string, t runjson.Tools) ([]runjson.Capture, error) {
	cp, err := hostCapture(dir, lab.MediaBridge, t)
	if cp == nil || err != nil {
		return nil, err
	}
	return []runjson.Capture{*cp}, nil
}

// hostCapture is the capture on iface of the run in dir by the lab host's
// tcpdump, whose versions are in t; nil if the run left none.
func hostCapture(dir, iface string, t runjson.Tools) (*runjson.Capture, error) {
	pcap, stderr, exit, record := captureFiles(dir, iface)
	cr, ok, err := captureRecord(record)
	if !ok || err != nil {
		return nil, err
	}
	cr.Tcpdump, cr.Libpcap = t.Tcpdump, t.Libpcap
	id := runjson.ID("bridge")
	if iface != lab.MediaBridge {
		id = runjson.ID("tap-" + iface)
	}
	cp := g0a.CaptureOf(cr, g0a.CaptureFiles{ID: id, PCAPID: id + "-pcap", StderrID: id + "-stderr", PCAP: pcap, Stderr: stderr, Exit: exit})
	if cp != nil {
		cp.Host, cp.Netns, cp.Interface = lab.HostRole, "host", iface
	}
	return cp, nil
}

// captureRecord reads a capture's record file; ok is false if the run
// left none.
func captureRecord(file string) (cr g0a.CaptureRecord, ok bool, err error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return cr, false, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &cr)
	}
	return cr, err == nil, err
}

// natCapture adds to r the capture inside the NAT of it, if the run in dir
// has one, and returns t with c's caller at its address inside, and the NAT.
func natCapture(r *runjson.Run, dir string, l lab.Lab, it *Item, t topology.Topology, c g0a.Call) (topology.Topology, *nat.NAT, error) {
	vm, err := l.HostOf(c.Caller)
	if err != nil {
		return t, nil, err
	}
	n, inner, err := it.behind(t, c.Caller)
	if err != nil {
		return t, nil, err
	}
	pcap, stderr, exit, record := natFiles(dir)
	cr, ok, err := captureRecord(record)
	if ok {
		if cp := vmCapture(cr, vm.Name, g0a.CaptureFiles{ID: g0a.NATInsideID, PCAPID: "nat-inside-pcap", StderrID: "nat-inside-stderr", PCAP: pcap, Stderr: stderr, Exit: exit}); cp != nil {
			r.Captures = append(r.Captures, *cp)
		}
	}
	return g0a.WithUA(t, inner), &n, err
}

// vmCapture is the capture cr with files f on lab VM vm, nil if it left
// none.
func vmCapture(cr g0a.CaptureRecord, vm string, f g0a.CaptureFiles) *runjson.Capture {
	cp := g0a.CaptureOf(cr, f)
	if cp == nil {
		return nil
	}
	cp.Host, cp.Netns, cp.Interface = runjson.Name(vm), "host", cr.Interface
	// The pcap's times are the VM's; the last packet is dated by when
	// it reached the lab host, which is on the run's clock and before
	// the capture's end.
	if cp.LastPacketAt != nil {
		cp.LastPacketAt = &cr.LastWriteAt
	}
	return cp
}

// readTap returns the datagrams of pcap, a capture of the run in dir
// outside n, as c's caller sent and got them inside, if n is not nil.
func readTap(dir, pcap string, n *nat.NAT) []capture.UDP {
	udps, _, _ := capture.ReadUDP(pcap)
	if n == nil {
		return udps
	}
	in, _, _, _ := natFiles(dir)
	inside, _, _ := capture.ReadUDP(in)
	return nat.Unmap(udps, n.Align(inside, udps))
}

// relayCaptures adds to r the capture on lo of each relay VM that the run
// in dir captured, by the VM's tcpdump, and its health by call c on t,
// with its caller behind n if not nil, timed as cp's tap saw it; not ready
// when the tap shows no call.
func relayCaptures(r *runjson.Run, dir string, l lab.Lab, t topology.Topology, c g0a.Call, n *nat.NAT) error {
	kam, err := l.HostOf("kamailio")
	if err != nil {
		return err
	}
	pcap, _, _, _ := captureFiles(dir, lab.MediaTap(kam.Name))
	udps := readTap(dir, pcap, n)
	var p g0a.Point
	p.Start, p.Connect, p.End, _ = g0a.CallTimes(udps, t, c)
	// Without a call at the tap the call is taken to start with the run,
	// before any capture listened, so no relay capture is ready.
	if p.Start.IsZero() {
		p.Start = r.Start
	}
	for _, vm := range l.Names() {
		pcap, stderr, exit, record := relayFiles(dir, vm)
		cr, ok, err := captureRecord(record)
		if !ok {
			if err != nil {
				return err
			}
			continue
		}
		id := runjson.ID(relayID(vm))
		cp := vmCapture(cr, vm, g0a.CaptureFiles{ID: id, PCAPID: id + "-pcap", StderrID: id + "-stderr", PCAP: pcap, Stderr: stderr, Exit: exit})
		if cp == nil {
			continue
		}
		cp.Filter, cp.FilterSHA256, cp.FilterValidation = cr.Filter, runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256([]byte(cr.Filter)))), id+"-filter-validation"
		r.Captures = append(r.Captures, *cp)
		h := relayHealth(*cp, p)
		r.CaptureHealth = append(r.CaptureHealth, h)
		if !h.Whole() {
			g0a.AddIncomplete(r, h.Capture)
		}
	}
	return nil
}

// relayHealth is the health of cp, a relay VM's capture of lo, the gate's
// NG connection, or of any, by the call p: listening before the call
// makes it ready.
func relayHealth(cp runjson.Capture, p g0a.Point) runjson.CaptureHealth {
	h, _ := g0a.PointHealth(cp, p)
	h.Ready.OK, h.Expect = cp.Start.Before(p.Start), "ng-backend"
	if cp.Interface == "any" {
		h.Expect = "relay-vm"
	}
	return h
}

// tapCaptures adds to r each VM tap's capture of the run in dir and its
// health by call c on t, with its caller behind n if not nil, as tapHealth
// gives it. Each loss count lists the taps not whole.
func tapCaptures(r *runjson.Run, dir string, l lab.Lab, t topology.Topology, c g0a.Call, markers []runjson.Marker, n *nat.NAT) error {
	var taps []runjson.Capture
	udps := map[string][]capture.UDP{}
	for _, vm := range l.Names() {
		cp, err := hostCapture(dir, lab.MediaTap(vm), r.Build.Tools)
		if cp == nil || err != nil {
			return err
		}
		taps = append(taps, *cp)
		pcap, _, _, _ := captureFiles(dir, lab.MediaTap(vm))
		udps[vm] = readTap(dir, pcap, n)
	}
	r.Captures = append(r.Captures, taps...)
	pause := wrapperPause(wrapperLog(filepath.Join(dir, c.Callee, "out", "wrapper.log")))
	for _, h := range tapHealth(taps, udps, l, t, c, r.Start, markers, pause) {
		r.CaptureHealth = append(r.CaptureHealth, h)
		if !h.Whole() {
			g0a.AddIncomplete(r, h.Capture)
		}
	}
	return nil
}

// tapHealth returns the health of taps, the tap captures of l's VMs in
// order, whose datagrams are udps by VM, by call c on t, timed as cp's tap
// saw it; without an INVITE there the call is taken to start at start,
// the run's, so no tap is ready. The taps of cp and of c's UAs carry
// SIP: they hold c's INVITE and its 200 OK to or from Kamailio or the UA.
// The tap of c's relay holds RTP both ways or not. Control traffic is the
// RTP of a tap's UA, at the relay's tap each UA's RTP to it, and none
// elsewhere; markers stand in for it. When the callee's wrapper
// stopped it in pause, the relay's RTP to the callee counts too, as G0a's
// T8 takes the caller's, and a tap silent in pause has no gap there. On
// the G2 path the relays' taps say which carries the call and which stays
// idle. While c's caller has no set, as its relay is not known, no tap says
// so, and each relay's tap is read as that of c's relay.
func tapHealth(taps []runjson.Capture, udps map[string][]capture.UDP, l lab.Lab, t topology.Topology, c g0a.Call, start time.Time, markers []runjson.Marker, pause *runjson.Interval) []runjson.CaptureHealth {
	kam, _ := l.HostOf("kamailio")
	callID, legs, _ := g0a.SIPCall(udps[kam.Name], t, c)
	var p g0a.Point
	p.Start, p.Connect, p.End, _ = g0a.CallTimes(udps[kam.Name], t, c)
	if p.Start.IsZero() {
		p.Start = start
	}
	relays, relayName := t.Relays, "the relay"
	relay, err := t.Relay(t.Sets[c.Caller])
	known := err == nil
	if known {
		relays, relayName = []topology.Relay{relay}, relay.Name
	}
	callerLeg, calleeLeg := [2]netip.AddrPort{legs.Caller, legs.RelayForCaller}, [2]netip.AddrPort{legs.Callee, legs.RelayForCallee}
	toUA := [][2]netip.AddrPort{{legs.RelayForCaller, legs.Caller}, {legs.RelayForCallee, legs.Callee}}
	sip := map[string]netip.AddrPort{kam.Name: netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort)}
	toCallee := [2]netip.AddrPort{legs.RelayForCallee, legs.Callee}
	relayLegs, relayControl := [][2]netip.AddrPort{callerLeg, calleeLeg}, c.Caller+" and "+c.Callee+" rtp to "+relayName
	if pause != nil {
		relayLegs = append(relayLegs, toCallee)
		relayControl += " and its rtp to " + c.Callee
	}
	control, name := map[string][][2]netip.AddrPort{}, map[string]string{}
	carries := map[string]bool{}
	for _, r := range relays {
		vm, _ := l.HostOf(r.Name)
		control[vm.Name], name[vm.Name], carries[vm.Name] = relayLegs, relayControl, true
	}
	for ua, leg := range map[string][2]netip.AddrPort{c.Caller: callerLeg, c.Callee: calleeLeg} {
		u, _ := t.UA(ua)
		vm, _ := l.HostOf(ua)
		sip[vm.Name], control[vm.Name], name[vm.Name] = netip.AddrPortFrom(u.IP, t.SIPPort), [][2]netip.AddrPort{leg}, ua+" rtp"
	}
	if pause != nil {
		calleeVM, _ := l.HostOf(c.Callee)
		control[calleeVM.Name] = append(control[calleeVM.Name], toCallee)
		name[calleeVM.Name] += " and " + relayName + " rtp to " + c.Callee
	}
	var out []runjson.CaptureHealth
	for i, vm := range l.Names() {
		q := p
		q.Control = name[vm]
		if at, ok := sip[vm]; ok {
			q.CarriesSIP, q.InviteAndOK = true, inviteAndOK(udps[vm], callID, at)
		}
		var back bool
		for _, u := range udps[vm] {
			leg := [2]netip.AddrPort{u.Src, u.Dst}
			if slices.Contains(control[vm], leg) {
				q.ControlAt = append(q.ControlAt, u.At.UTC())
			}
			back = back || slices.Contains(toUA, leg)
		}
		q.RTPBothWays = carries[vm] && len(q.ControlAt) > 0 && back
		if len(markers) > 0 {
			q.Markers = g0a.SeenMarkers(markers, udps[vm], t)
		}
		h, _ := g0a.PointHealth(taps[i], q)
		// Only the taps that carry the callee's leg go silent in a pause.
		if pause != nil && slices.Contains(control[vm], toCallee) {
			h.Continuity.Gaps = outsidePause(h.Continuity.Gaps, udps[vm], *pause)
		}
		// On the G2 path Kamailio's pick decides which worker's relay
		// carries the call.
		if t.G2 && known && slices.ContainsFunc(t.Relays, func(r topology.Relay) bool { v, _ := l.HostOf(r.Name); return v.Name == vm }) {
			h.Expect = "idle"
			if carries[vm] {
				h.Expect = "carrier"
			}
		}
		out = append(out, h)
	}
	return out
}

// outsidePause returns gaps without their part in pause, widened by
// pauseSlack, if the tap, whose datagrams are udps, saw nothing at all in
// pause but within pauseSlack of its ends, where the callee VM's clock and
// packets sent before the STOP still reach. Only what is left counts.
func outsidePause(gaps []runjson.Gap, udps []capture.UDP, pause runjson.Interval) []runjson.Gap {
	if slices.ContainsFunc(udps, func(u capture.UDP) bool {
		return u.At.After(pause.From.Add(pauseSlack)) && u.At.Before(pause.To.Add(-pauseSlack))
	}) {
		return gaps
	}
	from, to := pause.From.Add(-pauseSlack), pause.To.Add(pauseSlack)
	var out []runjson.Gap
	for _, g := range gaps {
		if !g.From.Before(to) || !g.To.After(from) {
			out = append(out, g)
			continue
		}
		for _, e := range slices.Concat(evidence.ControlGaps(nil, g.From, from), evidence.ControlGaps(nil, to, g.To)) {
			out = append(out, runjson.Gap{From: e.From, To: e.To})
		}
	}
	return out
}

// inviteAndOK reports whether udps hold an INVITE of call callID to or
// from at and a 200 OK for one.
func inviteAndOK(udps []capture.UDP, callID string, at netip.AddrPort) bool {
	var invite, ok bool
	for _, u := range udps {
		m, err := sipmsg.Parse(u.Payload)
		if err != nil || m.CallID != callID || u.Src != at && u.Dst != at {
			continue
		}
		invite = invite || m.IsRequest && m.Method == "INVITE"
		ok = ok || !m.IsRequest && m.CSeqMethod == "INVITE" && m.Status == 200
	}
	return invite && ok
}

// refs returns a function that gives id back if files has it, or "".
func refs(files []runjson.File) func(string) runjson.ID {
	have := map[runjson.ID]bool{}
	for _, f := range files {
		have[f.ID] = true
	}
	return func(id string) runjson.ID {
		if have[runjson.ID(id)] {
			return runjson.ID(id)
		}
		return ""
	}
}

// labRecord is the lab around run s in rc: each VM's boot baseline from
// build.json, or worker-c's from worker-c.json, the steal samples of every
// machine and the windows the lab host's open in the run, each machine's
// kernel and the bridge netfilter before and after, the lab's nft table and
// the host's state.
func labRecord(s Session, d Deps, rc RunContext, ref func(string) runjson.ID) (*runjson.Lab, error) {
	sum, err := lab.FileSHA256(filepath.Join(d.StateDir, "builds", d.Build.BuildID, "build.json"))
	if err != nil {
		return nil, err
	}
	l := &runjson.Lab{StealThreshold: StealThreshold, NFTRuleset: ref("nft-ruleset"), BridgeNetfilter: bridgeNetfilter(s, ref)}
	// A run whose netem failed before its calibration names neither.
	if ref("netem-calibration") != "" {
		l.NetemCalibration, l.TCQdisc = ref("netem-calibration"), ref("tc-qdisc")
	}
	if l.HostStateSHA256, err = hostState(filepath.Join(hostRunDir(d, rc), "before")); err != nil {
		return nil, err
	}
	l.Monitors = monitors(s, rc.Dir, ref)
	k := &l.KernelState
	if h, ok := d.buildHost(); ok {
		k.Declared.Releases = append(k.Declared.Releases, runjson.HostRelease{Host: lab.HostRole, Release: h.Kernel.Release})
	}
	for _, vm := range d.Build.VMs {
		b, from := vm.Boot, sum
		if vm.Name == lab.WorkerC().Name {
			from = d.workerC
		}
		l.Boot = append(l.Boot, runjson.BootBaseline{VM: runjson.Name(vm.Name), KernelPath: b.Kernel, InitrdPath: b.Initrd,
			Cmdline: b.Cmdline, KernelSHA256: runjson.SHA256(b.KernelSHA256), InitrdSHA256: runjson.SHA256(b.InitrdSHA256),
			Release: b.Release, ProcCmdline: b.ProcCmdline, BuildRecordSHA256: runjson.SHA256(from)})
		k.Declared.Releases = append(k.Declared.Releases, runjson.HostRelease{Host: runjson.Name(vm.Name), Release: b.Release})
	}
	for _, m := range d.Lab.StealHosts() {
		if id := ref("steal-" + m); id != "" {
			l.StealTime = append(l.StealTime, runjson.StealTime{Host: runjson.Name(m), File: id})
		}
	}
	if id := ref("reverted"); id != "" {
		if l.Reverted, err = reverted(rc.Dir, id); err != nil {
			return nil, err
		}
	}
	for i, w := range s.After.StealWindows {
		if w.To.Before(s.Start) || w.From.After(s.End) {
			continue
		}
		l.Maintenance = append(l.Maintenance, runjson.Maintenance{ID: runjson.ID(fmt.Sprintf("steal-%d", i+1)),
			From: w.From.UTC(), To: w.To.UTC(), Source: "steal-time", Record: ref("steal-" + lab.HostRole),
			Detail: fmt.Sprintf("steal over %.2f of the lab host's CPU time between samples about 1 s apart", StealThreshold)})
	}
	l.Maintenance = append(l.Maintenance, runWindows(s, ref)...)
	k.Before = kernelReadings(kernelStates(s.Gates.Host, s.Gates.VMs), ref("kernel-before"))
	if s.Measured {
		after := kernelStates(s.After.Host, s.After.VMs)
		k.After = kernelReadings(after, ref("kernel-after"))
		k.TaintAdded = s.After.TaintAdded != 0
	}
	return l, nil
}

// revertedFile is labctl's record of the worker that the case reverted
// during the run, in the run's directory.
const revertedFile = "lab/reverted.json"

// reverted reads revertedFile in dir, whose ID is id.
func reverted(dir string, id runjson.ID) (*runjson.Reverted, error) {
	var w labctl.WorkerStep
	if err := readJSON(filepath.Join(dir, revertedFile), &w); err != nil {
		return nil, fmt.Errorf("%s: %w", revertedFile, err)
	}
	if w.Op != "revert" {
		return nil, fmt.Errorf("%s: its step is %q, not a revert", revertedFile, w.Op)
	}
	return &runjson.Reverted{VM: runjson.Name(w.VM), At: w.Started.UTC(), Record: id}, nil
}

// runWindows are the maintenance windows of the sources other than steal
// time that fired in run s: a machine that booted again, a clock chronyd
// stepped, kernel clock messages. None tells when within the run, so each
// window is the whole run.
func runWindows(s Session, ref func(string) runjson.ID) []runjson.Maintenance {
	var out []runjson.Maintenance
	add := func(src runjson.MaintenanceSource, m, record, detail string) {
		out = append(out, runjson.Maintenance{ID: runjson.ID(string(src) + "-" + m), From: s.Start.UTC(), To: s.End.UTC(),
			Source: src, Record: ref(record), Detail: detail})
	}
	for _, m := range slices.Compact(slices.Sorted(slices.Values(slices.Concat(s.BootChanged, s.After.BootIDChanged)))) {
		add("boot-id-change", m, "kernel-after", m+" booted again during the run")
	}
	for _, m := range s.Stepped {
		add("clock-step", m, "chronyd-"+m, "chronyd stepped the clock of "+m)
	}
	for _, rec := range s.Monitors {
		if rec.Source == "kernel-clock-message" && rec.Samples > 0 {
			add("kernel-clock-message", rec.Host, "kernel-"+rec.Host, fmt.Sprintf("%d kernel clock messages on %s", rec.Samples, rec.Host))
		}
	}
	return out
}

// monitored are the sources of maintenance windows a run watches.
var monitored = []string{"clock-step", "kernel-clock-message", "boot-id-change", "steal-time"}

// monitors are the watches on each source of maintenance windows of run
// s in dir, over every machine: one covers the run only if each machine's
// did. A journal source has the span of each journal the run read.
func monitors(s Session, dir string, ref func(string) runjson.ID) []runjson.Monitor {
	var out []runjson.Monitor
	for _, src := range monitored {
		var m *runjson.Monitor
		ready, sampled := true, true
		for _, rec := range s.Monitors {
			if rec.Source != src {
				continue
			}
			if m == nil {
				m = &runjson.Monitor{Source: runjson.MaintenanceSource(src), File: ref("lab-monitors"), From: rec.From, To: rec.To,
					LastSampleAt: &rec.LastSample, EndReason: EndStopped}
			}
			if rec.From.After(m.From) {
				m.From = rec.From
			}
			if rec.To.Before(m.To) {
				m.To = rec.To
			}
			if rec.LastSample.Before(*m.LastSampleAt) {
				m.LastSampleAt = &rec.LastSample
			}
			if rec.End != EndStopped && m.EndReason == EndStopped {
				m.EndReason = runjson.MonitorEnd(rec.End)
			}
			ready, sampled = ready && rec.Ready, sampled && !rec.LastSample.IsZero()
		}
		if m == nil {
			continue
		}
		m.From, m.To = m.From.UTC(), m.To.UTC()
		if ready {
			m.ReadyAt = &m.From
		}
		if !sampled {
			m.LastSampleAt = nil
		} else {
			*m.LastSampleAt = m.LastSampleAt.UTC()
		}
		if src == "clock-step" || src == "kernel-clock-message" {
			for _, rec := range s.Monitors {
				if rec.Source != src {
					continue
				}
				if start, end, err := journalSpan(dir, rec.Host); err == nil {
					m.Journals = append(m.Journals, runjson.Journal{Host: runjson.Name(rec.Host), CursorFrom: start.Cursor, CursorTo: end.Cursor,
						BootID: start.BootID, CursorFromAt: time.Unix(0, start.HostNS).UTC(), CursorToAt: time.Unix(0, end.HostNS).UTC()})
				}
			}
		}
		out = append(out, *m)
	}
	return out
}

// journalSpan reads where the run in dir began and ended reading the
// journal of machine.
func journalSpan(dir, machine string) (JournalStart, journalEnd, error) {
	var start JournalStart
	var end journalEnd
	b, serr := os.ReadFile(filepath.Join(dir, "lab", "journal-start-"+machine+".json"))
	e, eerr := os.ReadFile(filepath.Join(dir, "lab", "journal-end-"+machine+".json"))
	return start, end, errors.Join(serr, eerr, json.Unmarshal(b, &start), json.Unmarshal(e, &end))
}

// bridgeNetfilter is the bridge netfilter check of s before and, for a
// measured run, after.
func bridgeNetfilter(s Session, ref func(string) runjson.ID) runjson.BridgeNetfilterState {
	check := func(h HostFacts, file string) *runjson.BridgeNetfilter {
		c := h.Bridge.Record(h.BridgeAt, ref(file), []string{lab.MediaBridge, lab.MgmtBridge})
		return &c
	}
	bn := runjson.BridgeNetfilterState{Before: *check(s.Gates.Host, "bridge-netfilter-before")}
	if s.Measured {
		bn.After = check(s.After.Host, "bridge-netfilter-after")
		bn.Changed = len(bridgenf.Changed(s.Gates.Host.Bridge, s.After.Host.Bridge)) > 0
	}
	return bn
}

// hostState is the SHA-256 of the host's state the run kept in dir, out of
// the evidence: each file's name and content, by name. A run stopped
// before it read the host kept none.
func hostState(dir string) (runjson.SHA256, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var all bytes.Buffer
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&all, "%s\n%d\n%s", e.Name(), len(b), b)
	}
	return runjson.SHA256(sha(all.Bytes())), nil
}

// kernelStates are the kernels of the lab host and the VMs, by machine.
func kernelStates(h HostFacts, vms map[string]VMFacts) map[string]lab.KernelState {
	k := map[string]lab.KernelState{lab.HostRole: h.Kernel}
	for vm, f := range vms {
		k[vm] = f.Kernel
	}
	return k
}

// kernelReadings lists the kernels read, by machine, from record.
func kernelReadings(k map[string]lab.KernelState, record runjson.ID) []runjson.KernelReading {
	var out []runjson.KernelReading
	for _, m := range slices.Sorted(maps.Keys(k)) {
		if k[m].Release == "" {
			continue // not read
		}
		out = append(out, runjson.KernelReading{Host: runjson.Name(m), Tainted: k[m].Tainted, Release: k[m].Release,
			BootID: k[m].BootID, Record: record})
	}
	return out
}

// smokeChecks are the checks of run s that run.json records: whether it
// ran, then its smoke checks, then each part of its verdict but smoke and
// evidence, whose notes say what the part did not judge.
func smokeChecks(s Session) []runjson.SmokeCheck {
	why := slices.Concat(notStarted(s), s.Execution)
	out := []runjson.SmokeCheck{{Name: "run", OK: len(why) == 0, Error: printable(strings.Join(why, "; "))}}
	out = append(out, g0a.SmokeChecks(s.Smoke)...)
	for _, p := range s.Verdict.Parts {
		if p.Name == "smoke" || p.Name == "evidence" {
			continue
		}
		c := runjson.SmokeCheck{Name: "lab " + p.Name, OK: p.OK, Detail: printable(strings.Join(p.Notes, "; "))}
		if !p.OK {
			c.Error = printable(strings.Join(p.Reasons, "; "))
		}
		out = append(out, c)
	}
	return out
}

// notStarted is why s did not start: each gate that held it back.
func notStarted(s Session) []string {
	why := slices.Clone(s.Gates.NotStarted)
	for _, p := range s.PreRun {
		if p.Reason != "" {
			why = append(why, p.Reason)
		}
	}
	return why
}

// printable makes s one line of printable ASCII, as run.json's reasons
// are.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return '?'
		}
		return r
	}, s)
}

// build is what the run ran on: the tools, each machine's kernel as the
// run read it, and the lab's platform and cluster.
func build(s Session, d Deps) runjson.Build {
	v := d.Build.Versions
	b := runjson.Build{
		Tools:    runjson.Tools{Go: runtime.Version(), ContainerRuntime: "containerd " + v.Containerd},
		Kernels:  []runjson.Kernel{{Host: lab.HostRole, Role: lab.HostRole, Release: s.Gates.Host.Kernel.Release}},
		Platform: &runjson.Platform{Libvirt: s.Gates.Host.Libvirt, QEMU: s.Gates.Host.QEMU, CPUModel: cpuModel(), BareMetal: s.Gates.Host.BareMetal},
		Kubernetes: &runjson.Kubernetes{Version: v.Kubernetes, Containerd: v.Containerd, Runc: v.Runc,
			CNIPlugins: strings.Split(v.KubernetesCNIDeb, "-")[0], Flannel: v.Flannel},
	}
	for _, vm := range d.Lab.Names() {
		f, ok := s.Gates.VMs[vm]
		if !ok {
			continue
		}
		br := f.Boot
		b.Kernels = append(b.Kernels, runjson.Kernel{Host: runjson.Name(vm), Role: "vm", Release: f.Kernel.Release,
			Boot: &runjson.VMBoot{KernelPath: br.Kernel, InitrdPath: br.Initrd, Cmdline: br.Cmdline,
				KernelSHA256: runjson.SHA256(br.KernelSHA256), InitrdSHA256: runjson.SHA256(br.InitrdSHA256),
				ProcCmdline: br.ProcCmdline, Record: "boot-before"}})
	}
	return b
}

// tools adds to t the versions of tcpdump and libpcap on the lab host,
// which the run kept in dir, and pjsua's, which its image's label gives.
func tools(t *runjson.Tools, images []g0a.Image, dir string) error {
	for _, im := range images {
		if im.Ref == g0a.PjsuaImage {
			t.Pjsua = im.Labels["dra-voip.upstream.version"]
		}
	}
	out, err := os.ReadFile(filepath.Join(dir, "lab", "tcpdump-version.txt"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil // the run stopped before its workload
	}
	if err == nil {
		t.Tcpdump, t.Libpcap, err = g0a.ParseTcpdumpVersion(out)
	}
	return err
}

// recordInjections adds to r what run rc injected, each on the main
// timeline, and the SHA-256 of the nftclock that injected, if one did.
func recordInjections(r *runjson.Run, rc RunContext) error {
	b, err := os.ReadFile(filepath.Join(rc.Dir, injectionsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = json.Unmarshal(b, &r.Injections)
	}
	if err != nil {
		return err
	}
	for i, in := range r.Injections {
		if in.Kind != "pre-block" {
			r.Events.FaultInjections++
		}
		if in.Observer == "nftclock" && r.Build.Tools.Nftclock == "" {
			sum, err := os.ReadFile(filepath.Join(rc.Dir, nftclockSum))
			if err != nil {
				return err
			}
			r.Build.Tools.Nftclock = runjson.SHA256(strings.TrimSpace(string(sum)))
		}
		switch {
		case in.Host != lab.HostRole:
			if err := toMain(&r.Injections[i], probeFile(rc, string(in.Host))); err != nil {
				return fmt.Errorf("injection %s: %w", in.ID, err)
			}
		case in.Observed && in.EMinMain == nil && in.EMin != nil && in.EMax != nil:
			// The lab host's clock is the main timeline: no ε_rel. Without
			// both ends, Validate says which one is missing.
			width := float64(in.EMax.Sub(*in.EMin)) / float64(time.Millisecond)
			r.Injections[i].EMinMain, r.Injections[i].EMaxMain, r.Injections[i].WidthMs = in.EMin, in.EMax, &width
		}
	}
	return nil
}

// toMain moves injection in, on a VM's clock, to the main timeline by its
// ε_rel: the larger of the bounds the VM's probes in file give at its two
// ends. Without a bound at an end, or with no end, it has none.
func toMain(in *runjson.Injection, file string) error {
	rec, err := readRecord(file)
	if err != nil {
		return err
	}
	var eps float64
	for _, t := range []*time.Time{in.EMin, in.EMax} {
		if t == nil {
			continue
		}
		_, _, e, err := clock.Epsilon(rec.Probes, t.UnixNano(), lab.BuildRateBound)
		if errors.Is(err, clock.ErrEmptyIntersection) {
			in.EpsilonRelEmpty = true
			return nil
		}
		if err != nil {
			return err
		}
		eps = max(eps, e)
	}
	if in.EMin == nil {
		in.EpsilonRelEmpty = true
		return nil
	}
	ms, d := eps/1e6, time.Duration(math.Ceil(eps))
	lo := in.EMin.Add(-d)
	in.EpsilonRelMs, in.EMinMain = &ms, &lo
	if in.EMax != nil {
		hi := in.EMax.Add(d)
		width := float64(hi.Sub(lo)) / float64(time.Millisecond)
		in.EMaxMain, in.WidthMs = &hi, &width
	}
	return nil
}

// kubeConfigSums adds to k the SHA-256 of the kubelet's and containerd's
// configs, which every node must have alike, from the sums the run kept
// in dir, and whether runc uses systemd cgroups on every node.
func kubeConfigSums(k *runjson.Kubernetes, l lab.Lab, dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, "lab", "kube-configs.sha256"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil // the run stopped before its workload
	}
	if err != nil {
		return err
	}
	// sums[file][node] is the SHA-256 of file on node.
	sums := map[string]map[string]string{}
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) == 3 {
			if sums[f[2]] == nil {
				sums[f[2]] = map[string]string{}
			}
			sums[f[2]][f[0]] = f[1]
		}
	}
	for i, field := range []*runjson.SHA256{&k.KubeletConfigSHA256, &k.ContainerdConfigSHA256} {
		seen := map[string]bool{}
		for _, node := range clusterNodes(l) {
			sum, ok := sums[kubeConfigs[i]][node]
			if !ok {
				return fmt.Errorf("no SHA-256 of %s from %s", kubeConfigs[i], node)
			}
			seen[sum] = true
		}
		if len(seen) != 1 {
			return fmt.Errorf("the nodes have %d SHA-256 of %s, want one", len(seen), kubeConfigs[i])
		}
		*field = runjson.SHA256(slices.Collect(maps.Keys(seen))[0])
	}
	var cgroups map[string]bool
	if b, err = os.ReadFile(filepath.Join(dir, systemdCgroupFile)); err == nil {
		err = json.Unmarshal(b, &cgroups)
	}
	if err != nil {
		return err
	}
	k.SystemdCgroup = true
	for _, node := range clusterNodes(l) {
		on, ok := cgroups[node]
		if !ok {
			return fmt.Errorf("no containerd config of %s", node)
		}
		k.SystemdCgroup = k.SystemdCgroup && on
	}
	return nil
}

// kamailioRecord is the Kamailio of the run rc: its image as the
// build loaded it, its config files and the settings read from them,
// which kamailio -c accepted in the running Kamailio, and which Kamailio
// had at the start and the end of the run. When a helm step crosses the
// call, g2CfgReads checks the two. A run that started no Kamailio has none.
func kamailioRecord(d Deps, rc RunContext, files []runjson.File) (*runjson.Kamailio, error) {
	dir := rc.Dir
	if _, err := os.Stat(filepath.Join(dir, g0a.KamailioCheckLog)); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	k := &runjson.Kamailio{}
	for _, im := range d.Build.Images {
		if im.Ref == kamailiocfg.Image {
			k.Image = runjson.ImageID(im.ConfigDigest)
		}
	}
	for _, f := range files {
		switch f.ID {
		case "kamailio-cfg":
			k.CfgSHA256 = f.SHA256
		case "kamailio-sets":
			k.SetsSHA256 = f.SHA256
		}
	}
	cfg := g0a.G0Cfg
	if d.G2 {
		cfg = g0a.G2Cfg
	}
	var err error
	if k.Modparams, err = g0a.Modparams(filepath.Join(dir, cfg)); err != nil {
		return nil, err
	}
	if rc.g2CfgChanges() {
		k.CfgReads, err = g2CfgReads(rc)
		return k, err
	}
	parts := []string{cfg}
	if !d.G2 {
		parts = append(parts, "kamailio/g0-sets.cfg", "kamailio/g0-variant.cfg")
	}
	var want []byte
	for _, name := range parts {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		want = append(want, b...)
	}
	for _, at := range []runjson.CfgReadAt{"start", "end"} {
		got, err := os.ReadFile(filepath.Join(dir, kamailioReadFile(at)))
		if err == nil && !bytes.Equal(got, want) {
			err = fmt.Errorf("%s: the running Kamailio did not have the run's config", kamailioReadFile(at))
		}
		if err != nil {
			return nil, err
		}
		reads, err := g0a.KamailioConfigReads(dir, cfg, at)
		if err != nil {
			return nil, err
		}
		k.CfgReads = append(k.CfgReads, reads...)
	}
	return k, nil
}

// g2CfgReads are the settings read in run rc, whose call a helm step
// crosses, from the g2.cfg at its start and the one at its end. Kamailio
// must start with the one before the step, and end with the one after it
// or, when the step did not run or changed nothing, still with the first.
func g2CfgReads(rc RunContext) ([]runjson.CfgRead, error) {
	// The older chart's, or this build's without a name.
	chart := func(name string) ([]byte, error) {
		b := kamailio.G2
		var err error
		if name != "" {
			b, err = os.ReadFile(name)
		}
		// The chart's template drops the final newlines.
		return bytes.TrimRight(b, "\n"), err
	}
	before, berr := chart(rc.G2CfgFrom)
	after, aerr := chart(rc.G2CfgTo)
	start, serr := os.ReadFile(filepath.Join(rc.Dir, g0a.G2StartCfg))
	end, eerr := os.ReadFile(filepath.Join(rc.Dir, kamailioReadFile("end")))
	kept, kerr := os.ReadFile(filepath.Join(rc.Dir, g0a.G2Cfg))
	if err := errors.Join(berr, aerr, serr, eerr, kerr); err != nil {
		return nil, err
	}
	switch {
	case !bytes.Equal(start, before):
		return nil, fmt.Errorf("%s: not the g2.cfg before the helm step", g0a.G2StartCfg)
	case !bytes.Equal(end, after) && !bytes.Equal(end, start):
		return nil, fmt.Errorf("%s: not the g2.cfg before or after the helm step", kamailioReadFile("end"))
	case !bytes.Equal(kept, end):
		return nil, fmt.Errorf("%s: not the g2.cfg at the end", g0a.G2Cfg)
	}
	reads, err := g0a.StageConfigReads(rc.Dir, g0a.G2StartCfg, "start")
	last, lerr := g0a.StageConfigReads(rc.Dir, g0a.G2Cfg, "end")
	return append(reads, last...), errors.Join(err, lerr)
}

// cpuModel is the lab host's CPU model, as /proc/cpuinfo names it.
func cpuModel() string {
	b, _ := fs.ReadFile(hostRoot, "proc/cpuinfo")
	for l := range strings.Lines(string(b)) {
		if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == "model name" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// processes are the UAs of the calls of a run of it with call c, and the
// relays, by the images the build loaded, which the image-id gate found
// running.
func processes(d Deps, c g0a.Call, it *Item, ref func(string) runjson.ID) ([]runjson.UA, []runjson.Process, error) {
	image := map[string]runjson.ImageID{}
	for _, im := range d.Build.Images {
		image[im.Ref] = runjson.ImageID(im.ConfigDigest)
	}
	su, err := setupOf(it, d.Topology, c)
	if err != nil {
		return nil, nil, err
	}
	args, err := callArgs(d.Topology, it, c, su)
	_, pjsua := it.pjsua()
	var uas []runjson.UA
	for _, ua := range it.uas(c) {
		vm, herr := d.Lab.HostOf(ua)
		if err = errors.Join(err, herr); err != nil {
			return nil, nil, err
		}
		u := runjson.UA{Name: runjson.Name(ua), Host: runjson.Name(vm.Name), Image: image[pjsua],
			Argv: append([]string{"pjsua"}, args[ua]...), WAV: ref(ua + "-wav"), Log: ref(ua + "-log"),
			Stdout: ref(ua + "-stdout"), WAVPoll: ref(ua + "-wav-poll")}
		// As in G0a, only the log may be missing, as when pjsua was killed.
		if u.WAV != "" && u.Stdout != "" && u.WAVPoll != "" {
			uas = append(uas, u)
		}
	}
	var relays []runjson.Process
	for _, rl := range d.Topology.Relays {
		vm, err := d.Lab.HostOf(rl.Name)
		if err != nil {
			return nil, nil, err
		}
		relays = append(relays, runjson.Process{Name: runjson.Name(rl.Name), Host: runjson.Name(vm.Name),
			Image: image[it.rtpengine()], Argv: runjson.Texts(relayArgs(d.Topology, rl, su))})
	}
	return uas, relays, nil
}

// clocks is the clock evidence of run s in rc: the clocksource of the lab
// host and of each VM of the clock set and, for a measured run, each VM's
// probes and readings as clock.Summarize summed them up.
func clocks(s Session, rc RunContext, ref func(string) runjson.ID) *runjson.Clocks {
	k := &runjson.Clocks{R: lab.BuildRateBound, LimitMs: float64(lab.BuildEpsilonMax) / 1e6,
		Clocksource: []runjson.Clocksource{{Host: lab.HostRole, Role: lab.HostRole, Value: s.Gates.Host.Clocksource}}}
	for _, vm := range rc.Sets.Clock {
		k.Set = append(k.Set, runjson.Name(vm))
		if f, ok := s.Gates.VMs[vm]; ok {
			k.Clocksource = append(k.Clocksource, runjson.Clocksource{Host: runjson.Name(vm), Role: "vm", Value: f.Clocksource})
		}
		sum, ok := s.Summaries[vm]
		i := slices.IndexFunc(s.PreRun, func(p PreRunResult) bool { return p.VM == vm })
		if !ok || i < 0 {
			continue
		}
		pre := s.PreRun[i]
		p := runjson.Probes{VM: runjson.Name(vm), File: ref("probe-" + vm), Count: sum.Count, Lost: sum.Lost, Gaps: sum.Gaps,
			FirstAt: nsTime(sum.FirstAt), LastAt: nsTime(sum.LastAt),
			PreRun:             runjson.PreRun{From: nsTime(int64(pre.From)), To: nsTime(int64(pre.To)), EpsilonMs: pre.EpsilonMs},
			EmptyIntersections: sum.EmptyIntersections, UncoveredReadings: sum.Uncovered, Feasible: sum.Feasible,
			Steps:         runjson.StepCounts{HostFirst: sum.Steps.HostFirst, HostLast: sum.Steps.HostLast, VMFirst: sum.Steps.VMFirst, VMLast: sum.Steps.VMLast},
			FinalReported: sum.FinalReported, IdentityChanged: sum.IdentityChanged, StepHappened: sum.StepHappened}
		if w := sum.WarmupT1; w != nil {
			p.PreRun.WarmupT1 = new(nsTime(*w))
		}
		if sum.LastT2 != 0 {
			p.LastT2 = new(nsTime(sum.LastT2))
		}
		// The readings are the polls of the recordings, on the VM's clock.
		if at := sum.LastReadingAt; at != nil {
			p.LastReadingAt, p.MaxEpsilonMs = new(nsTime(*at)), new(sum.MaxEpsilonMs)
		}
		k.Probes = append(k.Probes, p)
	}
	return k
}

// chrony adds to k the wait of each VM of the clock set for its chrony,
// the chronyd journal and the chronyc tracking samples of the lab host
// and of each VM of the set, and the domain events of the run s in rc.
func chrony(k *runjson.Clocks, s Session, rc RunContext, ref func(string) runjson.ID) {
	p := clock.DefaultConvergeParams()
	cv := &runjson.Convergence{Params: runjson.ConvergeParams{RefID: p.RefID, Leap: p.Leap, MaxSkewPpm: p.MaxSkewPPM,
		MaxSystemTimeS: p.MaxSystemTime, IntervalS: p.Interval.Seconds(), MaxWaitS: p.MaxWait.Seconds()}}
	for _, vm := range rc.Sets.Clock {
		c := s.Gates.VMs[vm].Convergence
		if c.From.IsZero() {
			continue // the run stopped before the wait
		}
		// The chrony monitor samples tracking each second from before the wait.
		cv.VMs = append(cv.VMs, runjson.VMConvergence{VM: runjson.Name(vm), WaitFrom: c.From.UTC(), WaitTo: c.To.UTC(),
			Samples: ref("tracking-" + vm), Converged: c.Converged,
			Last: runjson.TrackingSample{RefID: c.Last.RefID, Leap: c.Last.Leap, SkewPpm: c.Last.Skew, SystemTimeS: c.Last.SystemTime}})
	}
	if len(cv.VMs) > 0 {
		k.Convergence = cv
	}
	for _, m := range append([]string{lab.HostRole}, rc.Sets.Clock...) {
		if id := ref("tracking-" + m); id != "" {
			k.Tracking = append(k.Tracking, id)
		}
		start, end, err := journalSpan(rc.Dir, m)
		if err != nil {
			continue
		}
		k.Chronyd = append(k.Chronyd, runjson.Chronyd{Host: runjson.Name(m), Log: ref("chronyd-" + m),
			CursorFrom: start.Cursor, CursorTo: end.Cursor, CursorFromAt: nsTime(start.HostNS), CursorToAt: nsTime(end.HostNS),
			BootIDFrom: start.BootID, BootIDTo: end.BootID, From: nsTime(start.RealtimeNS), To: nsTime(end.RealtimeNS),
			Stepped: slices.Contains(s.Stepped, m)})
	}
	for _, rec := range s.Monitors {
		if rec.Source != "domain-events" {
			continue
		}
		ev := k.DomainEvents
		if ev == nil {
			ev = &runjson.DomainEvents{File: ref("domain-events"), From: rec.From.UTC(), To: rec.To.UTC()}
			for _, n := range s.ClockEvents {
				ev.Count += n
			}
			k.DomainEvents = ev
		}
		if rec.From.After(ev.From) {
			ev.From = rec.From.UTC()
		}
		if rec.To.Before(ev.To) {
			ev.To = rec.To.UTC()
		}
	}
}

// nsTime is ns of a clock's CLOCK_REALTIME as a time in UTC.
func nsTime(ns int64) time.Time { return time.Unix(0, ns).UTC() }

// fileEntry is a file of a run directory: its ID, kind and path.
type fileEntry struct{ id, kind, path string }

// evidenceFiles are the files of run rc of call c that run.json may name;
// g2 says that Kamailio is the chart's.
func evidenceFiles(rc RunContext, c g0a.Call, g2 bool) []fileEntry {
	var list []fileEntry
	for _, ua := range rc.Item.uas(c) {
		list = append(list, fileEntry{ua + "-wav", "wav", ua + "/out/rec.wav"}, fileEntry{ua + "-log", "pjsua-log", ua + "/out/pjsua.log"},
			fileEntry{ua + "-stdout", "pjsua-stdout", ua + "/out/stdout.log"}, fileEntry{ua + "-wav-poll", "wav-poll", ua + "/out/wavpoll.txt"},
			fileEntry{ua + "-wrapper-log", "wrapper-log", ua + "/out/wrapper.log"})
	}
	for _, m := range append([]string{lab.HostRole}, lab.VMNames()...) {
		list = append(list, fileEntry{"steal-" + m, "steal-time", "lab/steal-" + m + ".txt"})
	}
	list = append(list, fileEntry{"bridge-pcap", "pcap", "capture/bridge.pcap"}, fileEntry{"bridge-stderr", "tcpdump-stderr", "capture/tcpdump.stderr"})
	// The taps' captures, which the analyzer's judgments name.
	for _, vm := range lab.VMNames() {
		pcap, stderr, _, _ := captureFiles("", lab.MediaTap(vm))
		list = append(list, fileEntry{tapID(vm) + "-pcap", "pcap", pcap}, fileEntry{tapID(vm) + "-stderr", "tcpdump-stderr", stderr})
		// Those that recapture set aside, which netemChecks reads.
		for n := 1; n < redials; n++ {
			list = append(list, fileEntry{fmt.Sprintf("%s-pcap-%d", tapID(vm), n), "pcap", fmt.Sprintf("capture-%d/%s", n, filepath.Base(pcap))})
		}
	}
	if rc.Item.behindNAT() {
		pcap, stderr, _, _ := natFiles("")
		list = append(list, fileEntry{"nat-inside-pcap", "pcap", pcap}, fileEntry{"nat-inside-stderr", "tcpdump-stderr", stderr})
		for _, when := range []string{"setup", "call"} {
			list = append(list, fileEntry{"nat-ruleset-" + when, "nft-ruleset", "nat/ruleset-" + when + ".txt"},
				fileEntry{"nat-conntrack-" + when, "lab-record", "nat/conntrack-" + when + ".txt"})
		}
	}
	if g2 {
		for _, vm := range lab.VMNames() {
			pcap, stderr, _, _ := relayFiles("", vm)
			list = append(list, fileEntry{relayID(vm) + "-pcap", "pcap", pcap}, fileEntry{relayID(vm) + "-stderr", "tcpdump-stderr", stderr},
				fileEntry{relayID(vm) + "-filter-validation", "filter-validation", relayFilterFile("", vm)})
		}
		list = append(list, fileEntry{"kamailio-cfg", "kamailio-cfg", g0a.G2Cfg}, fileEntry{"kamailio-sets", "kamailio-cfg", g2Sets})
	} else {
		list = append(list, fileEntry{"kamailio-cfg", "kamailio-cfg", g0a.G0Cfg},
			fileEntry{"kamailio-sets", "kamailio-cfg", "kamailio/g0-sets.cfg"}, fileEntry{"kamailio-variant", "kamailio-cfg", "kamailio/g0-variant.cfg"})
	}
	for _, at := range []runjson.CfgReadAt{"start", "end"} {
		list = append(list, fileEntry{"kamailio-read-" + string(at), "kamailio-cfg", kamailioReadFile(at)})
	}
	list = append(list, fileEntry{"kamailio-check", "kamailio-check", g0a.KamailioCheckLog},
		fileEntry{"kamailio-check-start", "kamailio-check", g0a.KamailioStartCheckLog})
	// The images of ours that the lab build may have.
	for _, im := range []string{"pjsua", "pjsua-dtls", "rtpengine", "rtpengine-26.3"} {
		list = append(list, fileEntry{im + "-sbom", "sbom", "images/" + im + "/sbom.txt"})
	}
	// A probed VM without readings keeps its probes as evidence too.
	for _, vm := range rc.Sets.Probe {
		list = append(list, fileEntry{"probe-" + vm, "clock-probes", "clock/probe-" + vm + ".txt"})
	}
	for _, m := range append([]string{lab.HostRole}, rc.Sets.Clock...) {
		list = append(list, fileEntry{"tracking-" + m, "chrony-tracking", "lab/chrony-tracking-" + m + ".txt"},
			fileEntry{"chronyd-" + m, "chronyd-log", "lab/chronyd-" + m + ".txt"})
	}
	list = append(list, fileEntry{"domain-events", "domain-events", "lab/domain-events.txt"},
		fileEntry{"nftclock-stderr", "harness-log", nftclockStderr}, fileEntry{"nft-table-after", "nft-counters", tableAfter},
		fileEntry{"g0run-log", "harness-log", queryLog})
	for _, b := range rc.Item.calls(c) {
		list = append(list, fileEntry{b.Caller + "-ng-query", "ng-query", g0a.QueryFile(b.Caller)})
	}
	for _, id := range []string{g0a.PreBlockID, g0a.BlockID, g0a.UnblockID, g0a.StopID, g0a.StopID + "-polls", foreignID, g0a.ReplayID, g0a.WrongKeyID} {
		list = append(list, fileEntry{id + "-readings", "observer-readings", "injections/" + id + ".readings.txt"})
	}
	for _, m := range append([]string{lab.HostRole}, rc.Sets.Boot...) {
		list = append(list, fileEntry{"kernel-" + m, "kernel-log", "lab/kernel-" + m + ".txt"})
	}
	list = append(list, fileEntry{"boot-before", "boot-check", "lab/before/vms.json"},
		fileEntry{"kernel-before", "kernel-state", "lab/before/kernel.json"}, fileEntry{"kernel-after", "kernel-state", "lab/after/kernel.json"},
		fileEntry{"bridge-netfilter-before", "bridge-netfilter", "lab/before/host.json"},
		fileEntry{"bridge-netfilter-after", "bridge-netfilter", "lab/after/host.json"},
		fileEntry{"nft-ruleset", "nft-ruleset", "lab/before/nft-ruleset.txt"}, fileEntry{"lab-monitors", "maintenance-monitor", "lab/monitors.json"},
		fileEntry{"netem-calibration", "netem-calibration", netemCalibrationFile}, fileEntry{"tc-qdisc", "tc-qdisc", tcQdiscFile})
	if rc.Reverted != "" {
		list = append(list, fileEntry{"reverted", "lab-record", revertedFile})
	}
	// The records that tie the gates and the verdict to this run.
	for _, name := range []string{"gates.json", "verdict.json", "before/revert.json", "before/runs-since-revert.json",
		"before/routes.json", "before/meminfo.txt", "after/after.json", "after/routes.json", "scheduling.json", filepath.Base(firstCallFile), filepath.Base(secondCallFile)} {
		id := "lab-" + strings.NewReplacer("/", "-", ".", "-").Replace(name)
		list = append(list, fileEntry{id, "lab-record", "lab/" + name})
	}
	return list
}

// listFiles returns the files of list that exist under dir, with their
// SHA-256 and size.
func listFiles(dir string, list []fileEntry) ([]runjson.File, error) {
	var files []runjson.File
	for _, e := range list {
		name := filepath.Join(dir, e.path)
		fi, err := os.Stat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var sum string
		if err == nil {
			sum, err = lab.FileSHA256(name)
		}
		if err != nil {
			return nil, err
		}
		files = append(files, runjson.File{ID: runjson.ID(e.id), Kind: runjson.FileKind(e.kind), Path: runjson.RelPath(e.path),
			SHA256: runjson.SHA256(sum), Bytes: fi.Size()})
	}
	return files, nil
}

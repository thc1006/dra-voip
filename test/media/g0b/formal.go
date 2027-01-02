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
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g2"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// JudgeFormal judges the formal run in dir by o and writes its run.json
// again: the analyzer's judgments, one for each tap that was to stay idle,
// and path, the G2 path's judgments, whose evidence files are files, with
// rec, the G2 record, which a run of g2.cfg needs once judged. The
// verdict comes from them; the lab's facts, its verdict's failed parts, a
// netem that did not hold, a missing Kamailio record, a call that run.json
// lacks or that was cut short, a file that is not as run.json lists it, a
// tap that lacks frames of the bridge and a capture that wrongly expects a
// relay VM's packets make a run without failures INVALID, as does a
// judgment that the item needs and the analyzer did not make. An item
// that is apart is also judged on its second call's preparation. In a
// run of M20, premises voids two kinds of failures. RTCP missing on a
// leg counts for M01 alone, as in baseline.Outcome. A run that did not
// start keeps its verdict, and one that passed before is INVALID in
// run.json after an error.
func JudgeFormal(dir string, o oracle.Params, path []runjson.Judgment, files []runjson.File, rec *runjson.G2) (runjson.Run, error) {
	f, err := os.Open(filepath.Join(dir, "run.json"))
	if err != nil {
		return runjson.Run{}, err
	}
	r, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close()); err != nil {
		return r, err
	}
	if r.Purpose != "formal" {
		return r, fmt.Errorf("run %s is not a formal run", r.RunID)
	}
	if len(r.NotStarted) > 0 {
		return r, nil
	}
	it, ok := baseline.Find("g0b", r.CaseID, string(r.Variant))
	if !ok {
		return r, fmt.Errorf("run %s: G0b has no item of case %s, variant %q", r.RunID, r.CaseID, r.Variant)
	}
	if err := offline.Unhold(dir, r); err != nil {
		return r, err
	}
	r.Judgments, r.Verdict = nil, nil
	res, err := analyzeItem(dir, it, o)
	if err != nil {
		return r, err
	}
	for _, j := range res.Seen.Judgments {
		if r.CaseID == "M01" || !baseline.RTCPMissing(j) {
			r.Judgments = append(r.Judgments, g0a.Judgment(j))
		}
	}
	idle, err := idleJudgments(dir, r)
	if err != nil {
		return r, err
	}
	path = slices.Concat(idle, path)
	if itemOf(r).apart() {
		path = append(path, secondCallJudgment(dir, r))
	}
	if r.CaseID == "M20" {
		path = premises(path)
	}
	if it := itemOf(r); it.overSRTP() || it.overDTLS() {
		path = append(path, srtpJudgment(dir, r, files))
	}
	if r.CaseID == "NG15" {
		path = append(path, noHandshakeJudgment(dir, r))
	}
	r.Judgments = append(r.Judgments, path...)
	runjson.SetWindows(&r)
	sum, n, err := g0a.HashFile(filepath.Join(dir, analysis.File))
	if err != nil {
		return r, err
	}
	r.Files = slices.DeleteFunc(r.Files, func(f runjson.File) bool { return f.ID == "analysis" })
	r.Files = append(r.Files, runjson.File{ID: "analysis", Kind: "analysis", Path: analysis.File, SHA256: runjson.SHA256(sum), Bytes: n})
	// A run judged again keeps each entry, so that fileChecks sees a change.
	for _, f := range files {
		if !slices.ContainsFunc(r.Files, func(g runjson.File) bool { return g.ID == f.ID }) {
			r.Files = append(r.Files, f)
		}
	}
	r.G2 = rec
	facts, parts, err := environment(dir, r)
	if err != nil {
		return r, err
	}
	r.Verdict = g2.Verdict(r, facts, "judgment")
	if r.Verdict.Value == "PASS" && len(parts) > 0 {
		r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: parts}
	}
	if out, _ := baseline.Outcome(it, res.Seen); r.Verdict.Value == "PASS" && !out.Holds {
		r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "unknown", Reasons: out.Reasons}
	}
	return r, g0a.WriteRunJSON(dir, r)
}

// environment is why the lab may not count r in dir: its facts, and the
// failed parts of its verdict with a netem that did not hold, a missing
// Kamailio record, a call that run.json lacks or that was cut short, a file
// that is not as it lists it, a tap that lacks frames of the bridge and a
// capture that wrongly expects a relay VM's packets.
func environment(dir string, r runjson.Run) (facts, parts []runjson.Reason, err error) {
	v, err := finalVerdict(dir)
	if err != nil {
		return nil, nil, err
	}
	facts, parts = labFacts(r, v)
	parts = append(parts, netemChecks(dir, r)...)
	parts = append(parts, natChecks(dir, r)...)
	parts = append(parts, callChecks(dir, r)...)
	parts = append(parts, fileChecks(dir, r.Files)...)
	parts = append(parts, lengthChecks(dir, r)...)
	parts = append(parts, tapsLost(dir, r)...)
	parts = append(parts, expectChecks(r)...)
	// run.json needs this record of G0's runs alone.
	if r.Kamailio == nil {
		parts = append(parts, "observation-requirement/kamailio-record: run.json has no kamailio record, which comes from logs/kamailio-check.log")
	}
	return facts, parts, nil
}

// callChecks names each call of r that run.json has no directions of, which
// the analyzer then does not judge. run.json has both of a call or none.
func callChecks(dir string, r runjson.Run) []runjson.Reason {
	const key = "observation-requirement/call-directions: "
	first, err := g0a.ReadCall(dir)
	if err != nil {
		return []runjson.Reason{runjson.Reason(key + err.Error())}
	}
	var out []runjson.Reason
	for _, c := range itemOf(r).calls(first) {
		c = Answered(r, c)
		if !slices.ContainsFunc(r.Directions, func(d runjson.Direction) bool { return string(d.From) == c.Caller && string(d.To) == c.Callee }) {
			out = append(out, runjson.Reason(fmt.Sprintf(key+"run.json has no direction from %s to %s", c.Caller, c.Callee)))
		}
	}
	return out
}

// callSlack is how much shorter than planned a call may be.
const callSlack = time.Second

// lengthChecks names each call of the run r in dir that was shorter than
// planned, or whose ACK or BYE cp's tap does not show. A tap that cannot
// be read is the one reason then.
func lengthChecks(dir string, r runjson.Run) []runjson.Reason {
	const key = "execution/call-length: "
	it := itemOf(r)
	first, err := g0a.ReadCall(dir)
	in, ierr := AnalysisInput(dir, it.Item, oracle.Params{})
	if err := cmp.Or(err, ierr); err != nil {
		return []runjson.Reason{runjson.Reason(key + g0a.MaskText(dir, err.Error()))}
	}
	pcap := filepath.Join(dir, in.Points[0].Path)
	if _, _, err := capture.ReadUDP(pcap); err != nil {
		return []runjson.Reason{runjson.Reason(judge.ObservationInput.Reason(fmt.Sprintf("capture %s: %s", in.Points[0].ID, g0a.MaskText(dir, err.Error()))))}
	}
	udps := readTap(dir, pcap, in.NAT)
	var out []runjson.Reason
	for _, c := range it.calls(first) {
		c = Answered(r, c)
		_, connect, bye, _ := g0a.CallTimes(udps, in.Topology, c)
		if connect.IsZero() || bye.IsZero() {
			out = append(out, runjson.Reason(fmt.Sprintf(key+"%s has no ACK or no BYE of the call from %s to %s", in.Points[0].ID, c.Caller, c.Callee)))
		} else if d := bye.Sub(connect); d < c.Duration-callSlack {
			out = append(out, runjson.Reason(fmt.Sprintf(key+"the call from %s to %s lasted %v of %v", c.Caller, c.Callee, d, c.Duration)))
		}
	}
	return out
}

// fileChecks names each of files, which the run.json in dir lists, that is
// not the run's: it is missing or has another SHA-256. The judge writes the
// analysis itself.
func fileChecks(dir string, files []runjson.File) []runjson.Reason {
	files = slices.DeleteFunc(slices.Clone(files), func(f runjson.File) bool { return f.ID == "analysis" })
	var out []runjson.Reason
	for _, err := range g0a.CheckFiles(dir, files) {
		out = append(out, runjson.Reason("observation-requirement/file-sha256: "+g0a.MaskText(dir, err.Error())))
	}
	return out
}

// Environment returns why the environment of the judged formal run r in
// dir did not hold. r's verdict does not say so when r failed.
func Environment(dir string, r runjson.Run) ([]runjson.Reason, error) {
	facts, parts, err := environment(dir, r)
	return slices.Concat(facts, parts), err
}

// itemOf is the item r names.
func itemOf(r runjson.Run) *Item {
	return &Item{Item: baseline.Item{CaseID: r.CaseID, Variant: string(r.Variant)}}
}

// Answered returns call c of r with the UA that answered it as its callee.
func Answered(r runjson.Run, c g0a.Call) g0a.Call {
	c, _ = itemOf(r).judged(c)
	return c
}

// premises are js, whose failures of the inventory and of an idle tap are
// voids: they do not show that the oracle judged the call the case needs.
func premises(js []runjson.Judgment) []runjson.Judgment {
	js = slices.Clone(js)
	for i, j := range js {
		if j.Result != "fail" || j.ID != "path-drawn" && !strings.HasPrefix(string(j.ID), "path-idle-") {
			continue
		}
		js[i].Result, js[i].Reasons = "void", nil
		for _, why := range j.Reasons {
			js[i].Reasons = append(js[i].Reasons, runjson.Reason(judge.ExecutionPremise.Reason(string(why))))
		}
	}
	return js
}

// idleJudgments are, for each tap of r in dir that was to stay idle,
// whether its capture holds no datagram to or from a UA of r's call. M20's
// stop-relay places a second call beside it, which may go through the
// other relay. A capture that may have missed datagrams is void. Without
// Kamailio's pick, a tap that carried the call fails when the call's SDPs
// name a relay behind another tap: that relay was not chosen, or this one
// was to stay idle. If they name none, taps that carried the call fail when
// more than one did: one relay takes a call. The tap of the relay that the
// SDPs name is not judged, and any other is void.
func idleJudgments(dir string, r runjson.Run) ([]runjson.Judgment, error) {
	call, err := g0a.ReadCall(dir)
	if err != nil {
		return nil, err
	}
	call = Answered(r, call)
	uas := []string{call.Caller, call.Callee}
	t, picked, terr := runTopology(dir)
	var named string
	var taps []runjson.ID
	if !picked {
		if t, named, taps, err = unpickedTaps(dir, call); err != nil {
			return nil, err
		}
	}
	var out []runjson.Judgment
	saw := map[int]runjson.Reason{} // by index in out, the taps that carried the call
	for _, h := range r.CaptureHealth {
		if h.Expect != "idle" && !slices.Contains(taps, h.Capture) {
			continue
		}
		if h.Expect == "idle" && (!picked || terr != nil) {
			return nil, fmt.Errorf("the topology of Kamailio's pick: %w", cmp.Or(terr, fs.ErrNotExist))
		}
		c, path, ok := captureOf(dir, r, h.Capture)
		if !ok {
			return nil, fmt.Errorf("capture %s has no pcap", h.Capture)
		}
		udps, st, rerr := capture.ReadUDP(path)
		if rerr != nil {
			rerr = errors.New(g0a.MaskText(dir, rerr.Error()))
		}
		n := 0
		var first time.Time
		for _, u := range udps {
			for _, ua := range t.UAs {
				if slices.Contains(uas, ua.Name) && (u.Src.Addr() == ua.IP || u.Dst.Addr() == ua.IP) {
					if n++; n == 1 {
						first = u.At
					}
				}
			}
		}
		j := runjson.Judgment{ID: runjson.ID("path-idle-" + strings.TrimPrefix(string(h.Capture), "tap-lm-")), Kind: "path", Result: "holds",
			Evidence: []runjson.ID{h.Capture}, EvidenceFrom: &c.Start, EvidenceTo: &c.End}
		carried := fmt.Sprintf("content/path-idle: %s saw %d datagrams of the call's UAs", h.Capture, n)
		at := "; the first at " + first.UTC().Format(time.RFC3339Nano)
		if n > 0 {
			saw[len(out)] = runjson.Reason(carried + at)
		}
		if n > 0 && (picked || named != "") {
			j.Result = "fail"
			if !picked {
				carried += ", whose SDPs name " + named
			}
			j.Reasons = []runjson.Reason{runjson.Reason(carried + at)}
			out = append(out, j)
			continue
		}
		if !picked {
			j.Result = "void"
			j.Reasons = []runjson.Reason{runjson.Reason(offline.NoPickReason)}
		}
		if why := idleLost(dir, r, h, c, st, rerr); why != "" {
			j.Result = "void"
			j.Reasons = append(j.Reasons, runjson.Reason(judge.ObservationInput.Reason(fmt.Sprintf("%s %s", h.Capture, why))))
		} else if st.Frames == 0 {
			j.Evidence = append(j.Evidence, "bridge")
		}
		out = append(out, j)
	}
	if !picked && named == "" && len(saw) > 1 {
		for i, why := range saw {
			out[i].Result, out[i].Reasons = "fail", []runjson.Reason{why}
		}
	}
	return out, nil
}

// unpickedTaps returns, for a run of the G2 path in dir without Kamailio's
// pick, its topology, the relay that both SDPs which the relay rewrote for
// call c name, or "", and the taps of the other relays. Another run has none.
func unpickedTaps(dir string, c g0a.Call) (t topology.Topology, named string, taps []runjson.ID, err error) {
	t, g2, err := ownTopology(dir)
	if !g2 || err != nil {
		return t, "", nil, err
	}
	l := runLab(dir)
	vm := func(host string) string {
		h, _ := l.HostOf(host)
		return h.Name
	}
	pcap, _, _, _ := captureFiles(dir, lab.MediaTap(vm("kamailio")))
	udps, _, _ := capture.ReadUDP(pcap) // unread, it has no SDP
	_, legs, ok := g0a.SIPCall(udps, t, c)
	i := slices.IndexFunc(t.Relays, func(r topology.Relay) bool {
		return ok && r.InMedia(legs.RelayForCaller) && r.InMedia(legs.RelayForCallee)
	})
	if i >= 0 {
		named = t.Relays[i].Name
	}
	for _, r := range t.Relays {
		if i < 0 || vm(r.Name) != vm(named) {
			taps = append(taps, runjson.ID(tapID(vm(r.Name))))
		}
	}
	return t, named, taps, nil
}

// captureOf returns capture id of r and the path of its pcap in dir.
func captureOf(dir string, r runjson.Run, id runjson.ID) (c runjson.Capture, path string, ok bool) {
	i := slices.IndexFunc(r.Captures, func(c runjson.Capture) bool { return c.ID == id })
	k := slices.IndexFunc(r.Files, func(f runjson.File) bool { return i >= 0 && f.ID == r.Captures[i].PCAP })
	if k < 0 {
		return c, "", false
	}
	return r.Captures[i], filepath.Join(dir, string(r.Files[k].Path)), true
}

// idleLost says how the capture c of an idle tap of r in dir, with health h
// and whose pcap reads as st or fails with rerr, may have missed a
// datagram, or returns "".
func idleLost(dir string, r runjson.Run, h runjson.CaptureHealth, c runjson.Capture, st capture.Stats, rerr error) string {
	why := captureLost(h, c, st.Frames, rerr)
	switch {
	case why != "":
		return why
	case st.Frames == 0 && st.IncompleteTail:
		return "is empty and ends inside a record"
	case st.Frames == 0:
		return emptyLost(dir, r, c)
	case st.Lost() != nil:
		return st.Lost().Error()
	}
	return ""
}

// captureLost says how the capture c, with health h and whose pcap holds n
// frames or fails with rerr, may have missed a frame of the call, or
// returns "". h.Stop.OK needs a packet after the BYE, which an idle tap
// need not see.
func captureLost(h runjson.CaptureHealth, c runjson.Capture, n int, rerr error) string {
	captured, err := g0a.TcpdumpStats(string(c.Stderr), nil)
	switch {
	case rerr != nil:
		return "cannot be read: " + rerr.Error()
	case !c.Start.Before(h.Ready.CallStartAt):
		return "did not run from before the call"
	case h.Stop.IntervalEnd == nil || c.Stop.At == nil || c.Stop.At.Before(*h.Stop.IntervalEnd) || c.Stop.ExitCode != 0:
		return "did not run until the BYE"
	case c.Lost != "":
		return c.Lost
	case !h.Drops.OK:
		return "dropped packets"
	case err != nil:
		return "has no usable packet counts: " + err.Error()
	case n == 0 && captured > 0:
		return fmt.Sprintf("is empty, but tcpdump captured %d frames", captured)
	case captured != n:
		return fmt.Sprintf("holds %d frames of the %d tcpdump captured", n, captured)
	}
	return ""
}

// expectChecks names each capture of r that expects ng-backend but is not
// of a VM's lo, or relay-vm but is not of all a VM's interfaces. Those two
// are ready without the call's SIP or RTP.
func expectChecks(r runjson.Run) []runjson.Reason {
	var out []runjson.Reason
	for _, h := range r.CaptureHealth {
		iface, ok := map[runjson.CaptureExpect]string{"ng-backend": "lo", "relay-vm": "any"}[h.Expect]
		i := slices.IndexFunc(r.Captures, func(c runjson.Capture) bool { return c.ID == h.Capture })
		if !ok || i >= 0 && r.Captures[i].Interface == iface &&
			slices.ContainsFunc(r.Build.Kernels, func(k runjson.Kernel) bool { return k.Host == r.Captures[i].Host && k.Role == "vm" }) {
			continue
		}
		out = append(out, runjson.Reason(judge.ObservationInput.Reason(fmt.Sprintf("%s expects %s, but is not a capture of a VM's %s", h.Capture, h.Expect, iface))))
	}
	return out
}

// due reports whether a frame that the media bridge carried crosses vm's
// tap. The low bit of the first byte marks a group address.
func due(f capture.Frame, vm lab.VM) bool {
	mac := lab.MediaMAC(vm)
	return f.Dst[0]&1 == 1 || f.Dst.String() == mac || f.Src.String() == mac
}

// tapsLost names each tap capture of r in dir that lacks frames due on it
// which the bridge's capture has from the call's start to its BYE. A hole
// in a tap without media, as cp's, shows in nothing else.
func tapsLost(dir string, r runjson.Run) []runjson.Reason {
	var out []runjson.Reason
	why := func(id string, err error) {
		out = append(out, runjson.Reason(judge.ObservationInput.Reason(fmt.Sprintf("%s is not compared with the bridge: %s", id, g0a.MaskText(dir, err.Error())))))
	}
	_, path, ok := captureOf(dir, r, "bridge")
	if !ok {
		return nil
	}
	bridge, err := capture.ReadFrames(path)
	if err == nil && len(bridge) == 0 {
		err = errors.New("its capture has no frame")
	}
	if err != nil {
		why("a tap", err)
		return out
	}
	l := runLab(dir)
	for _, h := range r.CaptureHealth {
		vm, err := l.VM(strings.TrimPrefix(string(h.Capture), "tap-lm-"))
		_, path, ok := captureOf(dir, r, h.Capture)
		if err != nil || !ok || h.Stop.IntervalEnd == nil {
			continue
		}
		frames, err := capture.ReadFrames(path)
		if err != nil {
			why(string(h.Capture), err)
			continue
		}
		has := map[string]int{}
		for _, f := range frames {
			has[string(f.Data)]++
		}
		n := 0
		for _, f := range bridge {
			if !due(f, vm) || f.At.Before(h.Ready.CallStartAt) || f.At.After(*h.Stop.IntervalEnd) {
				continue
			}
			if has[string(f.Data)]--; has[string(f.Data)] < 0 {
				n++
			}
		}
		if n > 0 {
			out = append(out, runjson.Reason(judge.ObservationInput.Reason(fmt.Sprintf("%s lacks %d frames that the bridge carried", h.Capture, n))))
		}
	}
	return out
}

// emptyLost says how the tap capture c of r in dir, which holds no frame,
// may have missed one, or returns "". A frame to a group address goes to
// every tap of the media bridge, and one to or from a VM crosses its tap.
// The bridge's capture shows all of them but those dropped in prerouting.
func emptyLost(dir string, r runjson.Run, c runjson.Capture) string {
	vm, err := lab.G0b().VM(strings.TrimPrefix(string(c.ID), "tap-lm-"))
	if err != nil {
		return "is empty: " + err.Error()
	}
	b, path, ok := captureOf(dir, r, "bridge")
	i := slices.IndexFunc(r.CaptureHealth, func(h runjson.CaptureHealth) bool { return h.Capture == "bridge" })
	if !ok || i < 0 {
		return "is empty and the run has no bridge capture"
	}
	frames, err := capture.ReadFrames(path)
	if err != nil {
		err = errors.New(g0a.MaskText(dir, err.Error()))
	}
	if why := captureLost(r.CaptureHealth[i], b, len(frames), err); why != "" {
		return "is empty and the bridge capture " + why
	}
	if !r.CaptureHealth[i].Whole() {
		return "is empty and the bridge capture is not whole from the connect to the BYE"
	}
	if len(frames) == 0 {
		return "is empty and so is the bridge capture, which had the call"
	}
	for _, f := range frames {
		if due(f, vm) && !f.At.Before(c.Start) && !f.At.After(*c.Stop.At) {
			return fmt.Sprintf("is empty, but the bridge carried a frame from %s to %s at %s", f.Src, f.Dst, f.At.UTC().Format(time.RFC3339Nano))
		}
	}
	return ""
}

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

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g2"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// JudgeFormal judges the formal run in dir by o and writes its run.json
// again: the analyzer's judgments, one for each tap that was to stay idle,
// and path, the G2 path's judgments, whose evidence files are files, with
// rec, the G2 record, which a run of g2.cfg needs once judged. The
// verdict comes from them; the lab's facts, its verdict's failed parts, a
// netem that did not hold and a missing Kamailio record make a run without
// failures INVALID, as does a judgment that the item needs and the analyzer
// did not make. An item that is apart is also judged on its second call's
// preparation. In a run of M20, premises voids two kinds of failures. RTCP
// missing on a leg counts for M01 alone, as in baseline.Outcome. A run that
// did not start keeps its verdict.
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
	res, err := analyzeItem(dir, it, o)
	if err != nil {
		return r, err
	}
	r.Judgments = nil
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
	r.Judgments = append(r.Judgments, path...)
	runjson.SetWindows(&r)
	sum, n, err := g0a.HashFile(filepath.Join(dir, analysis.File))
	if err != nil {
		return r, err
	}
	// A run judged again keeps one entry of each file.
	r.Files = slices.DeleteFunc(r.Files, func(f runjson.File) bool {
		return f.ID == "analysis" || slices.ContainsFunc(files, func(g runjson.File) bool { return g.ID == f.ID })
	})
	r.Files = append(r.Files, runjson.File{ID: "analysis", Kind: "analysis", Path: analysis.File, SHA256: runjson.SHA256(sum), Bytes: n})
	r.Files = append(r.Files, files...)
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
// failed parts of its verdict with a netem that did not hold and a missing
// Kamailio record.
func environment(dir string, r runjson.Run) (facts, parts []runjson.Reason, err error) {
	v, err := finalVerdict(dir)
	if err != nil {
		return nil, nil, err
	}
	facts, parts = labFacts(r, v)
	parts = append(parts, netemChecks(dir, r)...)
	parts = append(parts, natChecks(dir, r)...)
	// run.json needs this record of G0's runs alone.
	if r.Kamailio == nil {
		parts = append(parts, "observation-requirement/kamailio-record: run.json has no kamailio record, which comes from logs/kamailio-check.log")
	}
	return facts, parts, nil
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
// other relay. A capture that may have missed datagrams is void.
func idleJudgments(dir string, r runjson.Run) ([]runjson.Judgment, error) {
	call, err := g0a.ReadCall(dir)
	if err != nil {
		return nil, err
	}
	call = Answered(r, call)
	uas := []string{call.Caller, call.Callee}
	var out []runjson.Judgment
	for _, h := range r.CaptureHealth {
		if h.Expect != "idle" {
			continue
		}
		t, ok, err := runTopology(dir)
		if !ok || err != nil {
			return nil, fmt.Errorf("the topology of Kamailio's pick: %v", cmp.Or(err, fs.ErrNotExist))
		}
		i := slices.IndexFunc(r.Captures, func(c runjson.Capture) bool { return c.ID == h.Capture })
		k := slices.IndexFunc(r.Files, func(f runjson.File) bool { return i >= 0 && f.ID == r.Captures[i].PCAP })
		if k < 0 {
			return nil, fmt.Errorf("capture %s has no pcap", h.Capture)
		}
		udps, st, rerr := capture.ReadUDP(filepath.Join(dir, string(r.Files[k].Path)))
		if rerr != nil {
			rerr = errors.New(g0a.MaskText(dir, rerr.Error()))
		}
		n := 0
		for _, u := range udps {
			for _, ua := range t.UAs {
				if slices.Contains(uas, ua.Name) && (u.Src.Addr() == ua.IP || u.Dst.Addr() == ua.IP) {
					n++
				}
			}
		}
		c := r.Captures[i]
		j := runjson.Judgment{ID: runjson.ID("path-idle-" + strings.TrimPrefix(string(h.Capture), "tap-lm-")), Kind: "path", Result: "holds",
			Evidence: []runjson.ID{h.Capture}, EvidenceFrom: &c.Start, EvidenceTo: &c.End}
		if n > 0 {
			j.Result = "fail"
			j.Reasons = []runjson.Reason{runjson.Reason(fmt.Sprintf("content/path-idle: %s saw %d datagrams of the call's UAs", h.Capture, n))}
		} else if why := idleLost(h, c, st, rerr); why != "" {
			j.Result = "void"
			j.Reasons = []runjson.Reason{runjson.Reason(judge.ObservationInput.Reason(fmt.Sprintf("%s %s", h.Capture, why)))}
		}
		out = append(out, j)
	}
	return out, nil
}

// idleLost says how the capture c of an idle tap, with health h and whose
// pcap reads as st or fails with rerr, may have missed a datagram, or
// returns "". h.Stop.OK needs a packet after the BYE, which an idle tap
// need not see. Each VM broadcasts ARP during a call, so a capture
// without a frame saw nothing.
func idleLost(h runjson.CaptureHealth, c runjson.Capture, st capture.Stats, rerr error) string {
	captured, err := g0a.TcpdumpStats(string(c.Stderr), nil)
	switch {
	case rerr != nil:
		return "cannot be read: " + rerr.Error()
	case !c.Start.Before(h.Ready.CallStartAt):
		return "did not run from before the call"
	case h.Stop.IntervalEnd == nil || c.Stop.At == nil || c.Stop.At.Before(*h.Stop.IntervalEnd) || c.Stop.ExitCode != 0:
		return "did not run until the BYE"
	case !h.Drops.OK:
		return "dropped packets"
	case err != nil:
		return "has no usable packet counts: " + err.Error()
	case st.Frames == 0:
		return "is empty"
	case captured != st.Frames:
		return fmt.Sprintf("holds %d frames of the %d tcpdump captured", st.Frames, captured)
	case st.Truncated+st.FragmentsDropped > 0:
		return "has frames cut short or fragments not put together"
	}
	return ""
}

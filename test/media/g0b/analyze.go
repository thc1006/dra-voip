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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// analyzeRun is offline.Analyze; tests replace it.
var analyzeRun = offline.Analyze

// Analyze judges the G0b run in dir by o and writes to its run.json the
// judgments, the analysis file and the outcome. A run that did not start
// is not judged.
func Analyze(dir string, o oracle.Params) (baseline.RunResult, error) {
	f, err := os.Open(filepath.Join(dir, "run.json"))
	if err != nil {
		return baseline.RunResult{}, err
	}
	r, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close()); err != nil {
		return baseline.RunResult{}, err
	}
	items := baseline.Items("g0b")
	i := slices.IndexFunc(items, func(it baseline.Item) bool { return it.CaseID == r.CaseID && runjson.Variant(it.Variant) == r.Variant })
	switch {
	case r.Outcome == nil || i < 0:
		return baseline.RunResult{}, fmt.Errorf("run %s is not of a G0b baseline item", r.RunID)
	case len(r.NotStarted) > 0:
		return baseline.RunResult{NotCounted: reasonStrings(r.Outcome.NotCounted)}, nil
	}
	res, err := analyzeRun(analysisInput(dir, items[i], o))
	if err != nil {
		return baseline.RunResult{}, err
	}
	var v lab.FinalVerdict
	b, err := os.ReadFile(filepath.Join(dir, "lab", "verdict.json"))
	if err == nil {
		err = json.Unmarshal(b, &v)
	}
	if err != nil {
		return baseline.RunResult{}, err
	}
	out := outcome(r, res, v)
	r.Outcome, r.Judgments = &out, nil
	for _, j := range res.Seen.Judgments {
		r.Judgments = append(r.Judgments, g0a.Judgment(j))
	}
	file, err := listFiles(dir, []fileEntry{{"analysis", "analysis", analysis.File}})
	if err != nil {
		return baseline.RunResult{}, err
	}
	r.Files = append(slices.DeleteFunc(r.Files, func(f runjson.File) bool { return f.ID == "analysis" }), file...)
	if err := g0a.WriteRunJSON(dir, r); err != nil {
		return baseline.RunResult{}, err
	}
	return baseline.RunResult{Judgments: res.Seen.Judgments, NotCounted: reasonStrings(out.NotCounted), Mix: res.Seen.Mix}, nil
}

// analysisInput is what the analyzer reads of a run of it in dir: each
// VM's tap, cp's first for the calls' SIP, and for each host of the
// topology its VM's tap. The bridge is for M01's smoke check only, but
// run.json has the health of the bridge's capture alone: the capture
// premise is read there, and a negative column at a tap is void.
func analysisInput(dir string, it baseline.Item, o oracle.Params) offline.Input {
	l := lab.G0b()
	t := (&Item{Item: it}).Topology(topology.G0b())
	in := offline.Input{Dir: dir, Item: it, Oracle: o, Topology: t, HostPoints: map[string]string{}}
	cp, _ := l.HostOf("kamailio")
	vms := slices.DeleteFunc(l.Names(), func(vm string) bool { return vm == cp.Name })
	for _, vm := range append([]string{cp.Name}, vms...) {
		pcap, _, _, _ := captureFiles("", lab.MediaTap(vm))
		in.Points = append(in.Points, offline.Point{ID: tapID(vm), Path: pcap})
	}
	var hosts []string
	for _, ua := range t.UAs {
		hosts = append(hosts, ua.Name)
	}
	for _, r := range t.Relays {
		hosts = append(hosts, r.Name)
	}
	for _, h := range hosts {
		if vm, err := l.HostOf(h); err == nil {
			in.HostPoints[h] = tapID(vm.Name)
		}
	}
	return in
}

// outcome is the analyzer's outcome of run r, res, with why the lab does
// not count it: a change of its bridge netfilter or kernel taint, and a
// failed part of its verdict v unless a judgment failed, as a failure is
// not discounted. A check's outcome says that it counts toward nothing.
func outcome(r runjson.Run, res offline.Result, v lab.FinalVerdict) runjson.Outcome {
	o := res.Outcome
	var facts, parts []runjson.Reason
	if r.Lab != nil && r.Lab.BridgeNetfilter.Changed {
		facts = append(facts, "execution/bridge-netfilter-change: the lab host's bridge netfilter changed during the run")
	}
	if r.Lab != nil && r.Lab.KernelState.TaintAdded {
		facts = append(facts, "execution/kernel-taint-added: a kernel taint bit was set during the run")
	}
	for _, p := range v.Parts {
		for _, why := range p.Reasons {
			if judge.KeyOf(why).Category() != "maintenance" {
				why = judge.ExecutionPremise.Reason(p.Name + " part of the lab's verdict: " + why)
			}
			parts = append(parts, runjson.Reason(printable(why)))
		}
	}
	if !slices.ContainsFunc(res.Seen.Judgments, func(j judge.Judgment) bool { return j.Result == judge.Fail }) {
		facts = append(facts, parts...)
		parts = nil
	}
	o.Reasons = slices.Concat(o.Reasons, facts, parts)
	o.NotCounted = append(o.NotCounted, facts...)
	o.Holds = o.Holds && len(o.NotCounted) == 0
	if r.Purpose == "check" {
		o.Reasons = append(o.Reasons, checkRun)
	}
	return o
}

// reasonStrings returns rs as strings.
func reasonStrings(rs []runjson.Reason) []string {
	var out []string
	for _, r := range rs {
		out = append(out, string(r))
	}
	return out
}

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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/srtp"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// analyzeRun is offline.Analyze; tests replace it.
var analyzeRun = offline.Analyze

// Analyze judges the G0b run in dir by o and writes to its run.json the
// judgments, the analysis file and the outcome, which the lab's verdict
// amends. A run that did not start is not judged.
func Analyze(dir string, o oracle.Params) (baseline.RunResult, error) {
	return offline.JudgeRun(dir, func(it baseline.Item) (offline.Result, error) {
		return analyzeItem(dir, it, o)
	}, func(r *runjson.Run, res offline.Result) (runjson.Outcome, error) {
		v, err := finalVerdict(dir)
		if err != nil {
			return runjson.Outcome{}, err
		}
		out := outcome(*r, res, v, append(fileChecks(dir, r.Files), lengthChecks(dir, *r)...))
		if r.Purpose == "robustness" {
			why := netemChecks(dir, *r)
			out.Reasons, out.NotCounted = append(out.Reasons, why...), append(out.NotCounted, why...)
			out.Holds = out.Holds && len(why) == 0
			out = robustnessOutcome(out, res.Seen.Judgments)
		}
		return out, nil
	})
}

// analyzeItem runs the analyzer on the run of it in dir by o.
func analyzeItem(dir string, it baseline.Item, o oracle.Params) (offline.Result, error) {
	in, err := AnalysisInput(dir, it, o)
	if err != nil {
		return offline.Result{}, err
	}
	if in.Netem, err = netemDelays(dir); err != nil {
		return offline.Result{}, err
	}
	return analyzeRun(in)
}

// finalVerdict reads the lab's verdict of the run in dir.
func finalVerdict(dir string) (lab.FinalVerdict, error) {
	var v lab.FinalVerdict
	b, err := os.ReadFile(filepath.Join(dir, "lab", "verdict.json"))
	if err == nil {
		err = json.Unmarshal(b, &v)
	}
	return v, err
}

// runTopology reads the topology with Kamailio's pick that a run of the G2
// path keeps in dir, and reports whether there is one.
func runTopology(dir string) (topology.Topology, bool, error) {
	var t topology.Topology
	ok, err := readTopology(filepath.Join(dir, topologyFile), &t)
	return t, ok, err
}

func callers(calls []g0a.Call) []string {
	var names []string
	for _, c := range calls {
		names = append(names, c.Caller)
	}
	return names
}

// errNoTopology is the error of a G2 run that kept neither topology.
var errNoTopology = fmt.Errorf("a G2 run has no %s and no %s: %w", topologyFile, ownTopologyFile, fs.ErrNotExist)

// ownTopology reads the topology of the G2 run in dir without Kamailio's
// pick, and reports whether dir is of a G2 run. One that kept neither file
// has an error: its relays are not G0b's.
func ownTopology(dir string) (topology.Topology, bool, error) {
	var t topology.Topology
	if ok, err := readTopology(filepath.Join(dir, ownTopologyFile), &t); ok {
		return t, true, err
	}
	_, err := os.Stat(filepath.Join(dir, g0a.G2Cfg))
	if errors.Is(err, fs.ErrNotExist) {
		return t, false, nil
	}
	return t, true, cmp.Or(err, errNoTopology)
}

// readTopology reads the JSON file at path into v and reports whether
// there is one.
func readTopology(path string, v any) (bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return true, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return true, nil
}

// runLab is the lab of the run in dir, with worker-c in worker-a's place
// when its tap was captured.
func runLab(dir string) lab.Lab {
	l := lab.G0b()
	pcap, _, _, _ := captureFiles(dir, lab.MediaTap(lab.WorkerC().Name))
	if _, err := os.Stat(pcap); err == nil {
		return l.WithWorkerC()
	}
	return l
}

// AnalysisInput is what the analyzer reads of a run of it in dir: each
// VM's tap, cp's first for the calls' SIP, and for each host of the
// topology its VM's tap. The bridge is for M01's smoke check only. In
// the items whose relay-1 advertises a wrong address, that address is
// relay-1's, as G0a's analysis has it. In X01, Fork is the UA that only
// rang. In N01 and N02 the taps are read through the NAT: ua-a is at its
// address inside, and still seen at its VM's tap, on the lab host's clock;
// where the NAT drops the RTP to it, it is seen inside.
func AnalysisInput(dir string, it baseline.Item, o oracle.Params) (offline.Input, error) {
	l := runLab(dir)
	item := &Item{Item: it}
	t := item.Topology(topology.G0b())
	c, cerr := g0a.ReadCall(dir)
	var noPick []string
	kept, g2, err := runTopology(dir)
	if !g2 {
		kept, g2, err = ownTopology(dir)
		noPick = callers(item.calls(c))
	}
	if g2 {
		err = cmp.Or(err, cerr)
	}
	if err != nil {
		return offline.Input{}, err
	}
	if g2 {
		t = kept
	}
	if su, _ := setupOf(item, t, g0a.Call{}); su.advertise.IsValid() {
		i := slices.IndexFunc(t.Relays, func(r topology.Relay) bool { return r.Name == "relay-1" })
		t.Relays[i].IP = su.advertise
	}
	in := offline.Input{Dir: dir, Item: it, Oracle: o, Topology: t, HostPoints: map[string]string{}}
	if g2 {
		in.NoPick = noPick
	}
	switch {
	case item.overSRTP():
		in.Keys = srtp.SDESKeys
	case item.overDTLS():
		in.Keys = dtlsMediaKeys(dir, t, c)
	}
	if cerr == nil {
		_, in.Fork = item.judged(c)
		if item.behindNAT() {
			n, inner, err := item.behind(t, c.Caller)
			if err != nil {
				return offline.Input{}, err
			}
			in.Topology, in.NAT = g0a.WithUA(t, inner), &n
		}
	}
	cp, _ := l.HostOf("kamailio")
	vms := slices.DeleteFunc(l.Names(), func(vm string) bool { return vm == cp.Name })
	for _, vm := range append([]string{cp.Name}, vms...) {
		pcap, _, _, _ := captureFiles("", lab.MediaTap(vm))
		in.Points = append(in.Points, offline.Point{ID: tapID(vm), Path: pcap})
	}
	if in.NAT != nil {
		in.Points = append(in.Points, offline.NATPoints[1])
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
	// The VM's tap still sees the RTP that the NAT behind it drops.
	if in.NAT != nil && in.NAT.DropReturn.IsValid() {
		in.HostPoints[offline.NATHost] = in.HostPoints[c.Caller]
		in.HostPoints[c.Caller] = offline.NATPoints[1].ID
	}
	seen := slices.Collect(maps.Values(in.HostPoints))
	for _, vm := range vms {
		if !slices.Contains(seen, tapID(vm)) {
			in.NoHost = append(in.NoHost, tapID(vm))
		}
	}
	return in, nil
}

// robustnessOutcome is what a robustness run with judgments js came to,
// from its outcome o as the item's: negative when the negative condition
// held; otherwise, with no failure and nothing that keeps it from
// counting, injection-invalid or else void, with the reasons of those
// judgments, which then holds.
func robustnessOutcome(o runjson.Outcome, js []judge.Judgment) runjson.Outcome {
	if o.Holds || len(o.NotCounted) > 0 || slices.ContainsFunc(js, func(j judge.Judgment) bool { return j.Result == judge.Fail }) {
		return o
	}
	for _, res := range []judge.Result{judge.InjectionInvalid, judge.Void} {
		var why []runjson.Reason
		for _, j := range js {
			for _, r := range j.Reasons {
				if j.Result == res && !slices.Contains(why, runjson.Reason(r)) {
					why = append(why, runjson.Reason(r))
				}
			}
		}
		if len(why) > 0 {
			o.Declared, o.DeclaredReasons, o.Holds = runjson.Declared(res), why, true
			return o
		}
	}
	return o
}

// outcome is the analyzer's outcome of run r, res, with why the lab does
// not count it: a change of its bridge netfilter or kernel taint, and a
// failed part of its verdict v or why, what else voids it, unless a
// judgment failed, as a failure is not discounted. A check's outcome says
// that it counts toward nothing.
func outcome(r runjson.Run, res offline.Result, v lab.FinalVerdict, why []runjson.Reason) runjson.Outcome {
	o := res.Outcome
	facts, parts := labFacts(r, v)
	for _, n := range why {
		// The analyzer names a capture that it cannot read too.
		if !slices.Contains(o.Reasons, n) {
			parts = append(parts, n)
		}
	}
	if !slices.ContainsFunc(res.Seen.Judgments, func(j judge.Judgment) bool { return j.Result == judge.Fail }) {
		facts = append(facts, parts...)
		parts = nil
	} else if len(facts) == 0 {
		facts = discounted(r)
	}
	o.Reasons = slices.Concat(o.Reasons, facts, parts)
	o.NotCounted = append(o.NotCounted, facts...)
	o.Holds = o.Holds && len(o.NotCounted) == 0
	if r.Purpose == "check" {
		o.Reasons = append(o.Reasons, checkRun)
	}
	return o
}

// discounted names a window of each failed judgment of r when every
// failure is one maintenance could cause and lies in a window, which
// keeps the run from counting; otherwise none.
func discounted(r runjson.Run) []runjson.Reason {
	source := map[runjson.ID]runjson.MaintenanceSource{}
	if r.Lab != nil {
		for _, m := range r.Lab.Maintenance {
			source[m.ID] = m.Source
		}
	}
	var out []runjson.Reason
	for _, j := range r.Judgments {
		if j.Result != "fail" {
			continue
		}
		if !runjson.Sensitive(j) || len(j.MaintenanceWindows) == 0 {
			return nil
		}
		id := j.MaintenanceWindows[0]
		out = append(out, runjson.Reason(fmt.Sprintf("maintenance/%s: judgment %s lies in window %s", source[id], j.ID, id)))
	}
	return out
}

// labFacts are why the lab may not count run r: a change of its bridge
// netfilter or kernel taint, and the failed parts of its verdict v.
func labFacts(r runjson.Run, v lab.FinalVerdict) (facts, parts []runjson.Reason) {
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
	return facts, parts
}

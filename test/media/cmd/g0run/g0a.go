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

package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/suite"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// analyzeOffline and analyzerCommits are offline.Analyze and
// g0a.Commits, seams for tests.
var analyzeOffline, analyzerCommits = offline.Analyze, g0a.Commits

// analyzeG0a judges the G0a baseline run in dir by o, on the bridge
// capture and the topology of its item, a NAT item's also on the capture
// inside the NAT with the caller at its inside address, and writes the
// result to its run.json as offline.JudgeRun does, with the commit that analyzed it,
// which may be later than the run's. A run that wrote no run.json is not
// judged; one whose capture netns changed during the capture does not
// count, but its failures stand; nor does one whose load1 before the
// capture was over gate, if set, unless a failure overturns its item.
func analyzeG0a(dir string, o oracle.Params, gate *suite.LoadGate) (baseline.RunResult, error) {
	if _, err := os.Stat(filepath.Join(dir, "run.json")); errors.Is(err, fs.ErrNotExist) {
		return baseline.RunResult{NotCounted: []string{judge.ExecutionNotJudged.Reason("the run wrote no run.json")}}, nil
	}
	return offline.JudgeRun(dir, func(it baseline.Item) (offline.Result, error) {
		in := offline.Input{Dir: dir, Item: it, Oracle: o, Topology: itemTopology(it), Points: offline.G0aPoints}
		if m, ok := g0a.NATModes[it.CaseID]; ok {
			c, err := g0a.ReadCall(dir)
			if err != nil {
				return offline.Result{}, err
			}
			t, n, err := g0a.NATTopology(in.Topology, c.Caller, m)
			if err != nil {
				return offline.Result{}, err
			}
			in.Topology, in.NAT, in.Points, in.HostPoints = t, &n, offline.NATPoints, map[string]string{c.Caller: offline.NATPoints[1].ID}
		}
		return analyzeOffline(in)
	}, func(r *runjson.Run, res offline.Result) (runjson.Outcome, error) {
		c, err := analyzerCommits()
		if err != nil {
			return runjson.Outcome{}, err
		}
		r.Commits.Analyzer = c.Analyzer
		out := res.Outcome
		if g := r.G0aBridgeNetfilter; g != nil && g.Ruleset.Changed() {
			why := runjson.Reason(judge.ExecutionHostStateChange.Reason("the capture netns gained or lost ct rules or a nat chain"))
			out.Reasons = append(out.Reasons, why)
			out.NotCounted = append(out.NotCounted, why)
			out.Holds = false
		}
		// A failure stands unless the item declares fail, whose failures
		// are what it shows.
		overturned := res.Outcome.Declared != "fail" && slices.ContainsFunc(res.Seen.Judgments, func(j judge.Judgment) bool { return j.Result == judge.Fail })
		if g := r.G0aBridgeNetfilter; gate != nil && g != nil && !overturned {
			l := calib.Load{LoadAvg1: g.Load.Before.Load1, CPUSomeAvg10: g.Load.Before.SomeAvg10}
			if why := calib.OverLoadGate(calib.Gate{Load1: gate.Load1}, l); why != "" {
				out.Reasons = append(out.Reasons, runjson.Reason(why))
				out.NotCounted = append(out.NotCounted, runjson.Reason(why))
				out.Holds = false
			}
		}
		return out, nil
	})
}

// itemTopology is the G0a topology a run of it is judged on: in
// crosstalk same-relay both calls use relay-1, and in the wrong
// advertised IP variants relay-1 has the address it put in the SDP.
func itemTopology(it baseline.Item) topology.Topology {
	t := topology.G0a()
	switch it.Variant {
	case "same-relay":
		return kamailiocfg.Variant{SameRelay: true}.Topology(t)
	case "wrong-advertised-ip", "wrong-ip-no-auto-rec":
		i := slices.IndexFunc(t.Relays, func(x topology.Relay) bool { return x.Name == "relay-1" })
		t.Relays[i].IP = g0a.WrongAdvertisedIP
	}
	return t
}

// t1File is where suite analyze writes the comparison of T1's runs.
const t1File = "t1-pairs.txt"

// checkT1 compares, with calib.T1Pairs, the r of the delayed direction,
// ua-b to ua-a, of the T1 runs of the suite in dir that suite.json
// keeps and that hold, judged by batch b, writes the pairs to t1File,
// which SHA256SUMS lists once every run has its result, and says on w
// whether they hold. A pair over B, or with X apart by more
// than B's premise allows, is an error: the analyzer or the premise is
// wrong (11.1). Without three such runs of each delay the comparison is
// void, with the reasons. A suite without T1 gets no file.
func checkT1(dir string, b oracle.Batch, w io.Writer) error {
	s, err := suite.Load(dir)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(s.Runs, func(r suite.Run) bool { return r.CaseID == "T1" }) {
		return nil
	}
	var runs []calib.T1Run
	for _, sr := range s.Runs {
		if sr.CaseID != "T1" || sr.Result == nil || sr.Result.Decision != "keep" {
			continue
		}
		run := filepath.Join(dir, string(sr.RunID))
		r, err := readRunJSON(run)
		if err != nil {
			return err
		}
		if r.Outcome == nil || !r.Outcome.Holds {
			continue
		}
		a, err := analysis.Read(run)
		if err != nil {
			return err
		}
		delay, err := time.ParseDuration(string(sr.Variant))
		if err != nil {
			return err
		}
		i := slices.IndexFunc(a.Directions, func(d analysis.Direction) bool { return d.Direction.From == "ua-b" && d.Direction.To == "ua-a" })
		if i < 0 || a.Directions[i].FirstSample == nil {
			return fmt.Errorf("run %s holds but its analysis has no first real sample from ua-b", sr.RunID)
		}
		f := a.Directions[i].FirstSample
		runs = append(runs, calib.T1Run{RunID: string(sr.RunID), DelayMs: int(delay.Milliseconds()), RMs: f.RMs, XMs: f.XMs, W0Causal: b.W0CausalMs})
	}
	pairs, stops := calib.T1Pairs(runs)
	var out strings.Builder
	var over []string
	for _, p := range pairs {
		fmt.Fprintf(&out, "%s %s r differs by %.3f ms, at most %.3f; X by %.3f\n", p.A, p.B, p.DiffMs, p.LimitMs, p.XDiffMs)
		if p.Over || p.XOver {
			over = append(over, p.A+" "+p.B)
		}
	}
	for _, s := range stops {
		fmt.Fprintf(&out, "void: %s\n", s)
	}
	// The pairs change until the suite's last run has its result.
	if slices.ContainsFunc(s.Runs, func(r suite.Run) bool { return r.Result == nil }) {
		err = os.WriteFile(filepath.Join(dir, t1File), []byte(out.String()), 0o644)
	} else {
		err = suite.WriteSum(dir, t1File, []byte(out.String()))
	}
	if err != nil {
		return err
	}
	switch {
	case len(over) > 0:
		return fmt.Errorf("T1's r or X differs over its limit in %s: see %s", strings.Join(over, ", "), t1File)
	case len(stops) > 0:
		_, err = fmt.Fprintf(w, "T1 across delays is void: %s\n", strings.Join(stops, "; "))
	default:
		_, err = fmt.Fprintf(w, "T1 across delays holds in %d pairs: see %s\n", len(pairs), t1File)
	}
	return err
}

// readRunJSON reads the run.json of run directory dir.
func readRunJSON(dir string) (runjson.Run, error) {
	f, err := os.Open(filepath.Join(dir, "run.json"))
	if err != nil {
		return runjson.Run{}, err
	}
	r, err := runjson.Decode(f)
	return r, errors.Join(err, f.Close())
}

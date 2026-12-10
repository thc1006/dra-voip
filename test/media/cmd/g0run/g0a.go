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
	"io/fs"
	"os"
	"path/filepath"
	"slices"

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
// capture and the topology of its item, and writes the result to its
// run.json as offline.JudgeRun does, with the commit that analyzed it,
// which may be later than the run's. A run that wrote no run.json is not
// judged; one whose capture netns changed during the capture does not
// count, but its failures stand; nor does one whose load1 before the
// capture was over gate, if set, unless a failure overturns its item.
func analyzeG0a(dir string, o oracle.Params, gate *suite.LoadGate) (baseline.RunResult, error) {
	if _, err := os.Stat(filepath.Join(dir, "run.json")); errors.Is(err, fs.ErrNotExist) {
		return baseline.RunResult{NotCounted: []string{judge.ExecutionNotJudged.Reason("the run wrote no run.json")}}, nil
	}
	return offline.JudgeRun(dir, func(it baseline.Item) (offline.Result, error) {
		return analyzeOffline(offline.Input{Dir: dir, Item: it, Oracle: o, Topology: itemTopology(it), Points: offline.G0aPoints})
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

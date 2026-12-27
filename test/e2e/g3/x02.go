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

package g3

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sippout"
)

// X02Steps are the calls held at once at each step of X02's ladder.
var X02Steps = []int{1, 10, 50}

// X02Ports is what one look at relay-1 found.
type X02Ports struct {
	Sessions     int `json:"sessions"`
	MediaSockets int `json:"mediaSockets"`
}

// X02Step is x02lab.sh's step-TOTAL.json, whose derived part, worked out
// from these, is not judged.
type X02Step struct {
	Total       int `json:"total"`
	OracleCalls int `json:"oracleCalls"`
	SIPpCalls   int `json:"sippCalls"`
	// SIPp's calls in progress just before and just after the oracle calls.
	SIPpBefore     int `json:"sippBefore"`
	SIPpAfter      int `json:"sippAfter"`
	SIPpSuccessful int `json:"sippSuccessful"`
	SIPpExit       int `json:"sippExit"`
	// The exit status of g0run judge on the oracle calls' run, step-TOTAL.
	OracleExit int `json:"oracleExit"`
	// The look with the most sessions while the oracle calls ran, if any.
	During *X02Ports `json:"during"`
}

// X02 judges the ladder: x02-held, SIPp placed its calls and held them
// all through each step's oracle calls, but for a failed one, which is
// x02-load's; x02-oracle, each step's oracle calls hold; x02-load, all of
// SIPp's calls ended well and each got its RTP back; and x02-sessions,
// relay-1 had all of a step's calls at once. A file that cannot be read
// voids what is judged from it.
func X02(dir string) ([]g1.Observation, error) {
	var unheld, oracle, uncounted, load, unloaded, sessions, unseen []string
	for _, n := range X02Steps {
		// A result that the file lacks, or that is null, stays -1.
		s := X02Step{SIPpSuccessful: -1, SIPpExit: -1, OracleExit: -1}
		err := readJSON(filepath.Join(dir, fmt.Sprintf("step-%d.json", n)), &s)
		if err == nil && (s.OracleCalls < 1 || s.OracleCalls+s.SIPpCalls != n) {
			err = fmt.Errorf("step-%d.json is not one of %d calls: %+v", n, n, s)
		}
		// SIPp exits 1 when a call failed and 253 when one got no RTP back.
		failed := s.SIPpExit == 1 || s.SIPpExit == 253
		if err != nil {
			for _, voids := range []*[]string{&unheld, &uncounted, &unloaded, &unseen} {
				*voids = append(*voids, err.Error())
			}
			// The files beside it may still show a failure.
			if bad, _ := oracleFailed(dir, n); bad {
				oracle = append(oracle, fmt.Sprintf("step %d: a judgment of its oracle calls failed", n))
			}
			if _, silent, _ := echoed(filepath.Join(dir, fmt.Sprintf("rtt-%d.csv", n))); silent > 0 {
				load = append(load, fmt.Sprintf("step %d: %d of SIPp's calls got no RTP back", n, silent))
			}
			if failed {
				load = append(load, fmt.Sprintf("step %d: SIPp exited %d", n, s.SIPpExit))
			}
			continue
		}
		held := failed || s.SIPpExit == 0 && s.SIPpBefore == s.SIPpCalls && s.SIPpAfter == s.SIPpCalls
		if !held {
			unheld = append(unheld, fmt.Sprintf("step %d: SIPp held %d calls before the oracle calls and %d after, not %d, and exited %d",
				n, s.SIPpBefore, s.SIPpAfter, s.SIPpCalls, s.SIPpExit))
		}
		if s.OracleExit != 0 {
			why := fmt.Sprintf("step %d: g0run judge exited %d", n, s.OracleExit)
			switch bad, err := oracleFailed(dir, n); {
			case bad:
				oracle = append(oracle, why)
			case err != nil:
				uncounted = append(uncounted, err.Error())
			default:
				uncounted = append(uncounted, why+" and no judgment that counts failed")
			}
		}
		switch {
		case s.During == nil:
			unseen = append(unseen, fmt.Sprintf("step %d: no look at relay-1 during the oracle calls", n))
		case s.During.Sessions < n && s.During.MediaSockets >= 4*n && s.SIPpExit == 0:
			unseen = append(unseen, fmt.Sprintf("step %d: relay-1's log has %d sessions, but its block has the %d sockets of %d calls", n, s.During.Sessions, s.During.MediaSockets, n))
		case s.During.Sessions < n && !held:
			unseen = append(unseen, fmt.Sprintf("step %d: relay-1 had %d sessions at most, but SIPp did not hold its calls", n, s.During.Sessions))
		case s.During.Sessions != n:
			sessions = append(sessions, fmt.Sprintf("step %d: relay-1 had %d sessions at most, not %d", n, s.During.Sessions, n))
		}
		if s.SIPpCalls == 0 {
			continue
		}
		calls, silent, err := echoed(filepath.Join(dir, fmt.Sprintf("rtt-%d.csv", n)))
		if silent > 0 || failed || s.SIPpExit == 0 && s.SIPpSuccessful >= 0 && s.SIPpSuccessful != s.SIPpCalls {
			load = append(load, fmt.Sprintf("step %d: of SIPp's %d calls %d succeeded and %d got no RTP back, and it exited %d", n, s.SIPpCalls, s.SIPpSuccessful, silent, s.SIPpExit))
		}
		switch {
		case err != nil:
			unloaded = append(unloaded, err.Error())
		case s.SIPpExit != 0 && !failed:
			unloaded = append(unloaded, fmt.Sprintf("step %d: SIPp exited %d", n, s.SIPpExit))
		case s.SIPpSuccessful < 0 && !failed:
			unloaded = append(unloaded, fmt.Sprintf("step %d: no count of SIPp's calls that succeeded", n))
		case calls != s.SIPpCalls && !failed:
			unloaded = append(unloaded, fmt.Sprintf("rtt-%d.csv has %d calls, not %d", n, calls, s.SIPpCalls))
		}
	}
	return []g1.Observation{g1.NewObservation("x02-held", nil, unheld), g1.NewObservation("x02-oracle", oracle, uncounted),
		g1.NewObservation("x02-load", load, unloaded), g1.NewObservation("x02-sessions", sessions, unseen)}, nil
}

// oracleFailed reports whether a judgment that counts failed in the run of
// step n's oracle calls.
func oracleFailed(dir string, n int) (bool, error) {
	var run runjson.Run
	if err := readJSON(filepath.Join(dir, fmt.Sprintf("step-%d", n), "run.json"), &run); err != nil {
		return false, err
	}
	return judgmentFailed(run), nil
}

// judgmentFailed reports whether a judgment of run failed that counts.
func judgmentFailed(run runjson.Run) bool {
	failed := slices.ContainsFunc(run.Judgments, func(j runjson.Judgment) bool {
		// The oracle fails a run for this reason too, whose judgment is void.
		return j.Result == "fail" || slices.ContainsFunc(j.Reasons, func(r runjson.Reason) bool {
			return judge.KeyOf(string(r)) == judge.DerivationCleanMatch
		})
	})
	return failed && run.Outcome != nil && len(run.Outcome.NotCounted) == 0
}

// echoed counts the calls in SIPp's RTT file name, and those whose probes
// did not come back.
func echoed(name string) (calls, silent int, err error) {
	f, err := os.Open(name)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = f.Close() }()
	rows, err := sippout.ReadRTT(f)
	for _, r := range rows {
		if r.Window != 0 {
			continue
		}
		calls++
		if r.Matched == 0 {
			silent++
		}
	}
	return calls, silent, err
}

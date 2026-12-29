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
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// twoCalls returns run, a crosstalk different-relay run in dir whose two
// calls last length, as one run for each call: with the call's own Call-ID,
// NG requests, directions and BYE, and the smoke checks that run.json has only
// for a run of one call. Other calls may have run beside them.
func twoCalls(dir string, run runjson.Run, length time.Duration) ([]runjson.Run, error) {
	var t topology.Topology
	var v lab.FinalVerdict
	if err := readJSON(filepath.Join(dir, "topology.json"), &t); err != nil {
		return nil, err
	}
	if err := readJSON(filepath.Join(dir, "lab", "verdict.json"), &v); err != nil {
		return nil, err
	}
	if err := v.Check(v.BuildID, string(run.RunID)); err != nil {
		return nil, err
	}
	udps, _, err := capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap"))
	if err != nil {
		return nil, err
	}
	var runs []runjson.Run
	var relays []string
	calls := []g0a.Call{{Caller: "ua-a", Callee: "ua-b", Duration: length}, {Caller: "ua-c", Callee: "ua-d", Duration: length}}
	for i, c := range calls {
		relay, err := t.Relay(t.Sets[c.Caller])
		if err != nil {
			return nil, err
		}
		if slices.Contains(relays, relay.Name) {
			return nil, fmt.Errorf("both calls went through %s", relay.Name)
		}
		relays = append(relays, relay.Name)
		caller, err := t.UA(c.Caller)
		if err != nil {
			return nil, err
		}
		r := run
		r.Smoke = append(runChecks(v, netip.AddrPortFrom(caller.IP, t.SIPPort)), g0a.SmokeChecks(callChecks(dir, t, c, calls[1-i]))...)
		r.Directions = slices.DeleteFunc(slices.Clone(run.Directions), func(d runjson.Direction) bool {
			return string(d.From) != c.Caller && string(d.To) != c.Caller
		})
		id, _, _ := g0a.SIPCall(udps, t, c)
		r.Resolved.CallIDs = []string{id}
		if r.NGRequests, err = g0a.CallNGRequests(udps, t, id); err != nil {
			return nil, err
		}
		// The bridge's capture is of both calls, but each has its own end.
		var bridge runjson.CaptureHealth
		if i := slices.IndexFunc(run.CaptureHealth, isBridge); i >= 0 {
			bridge = run.CaptureHealth[i]
		}
		bridge.Stop.IntervalEnd = nil
		if _, _, bye, _ := g0a.CallTimes(udps, t, c); !bye.IsZero() {
			bridge.Stop.IntervalEnd = &bye
		}
		r.CaptureHealth = []runjson.CaptureHealth{bridge}
		runs = append(runs, r)
	}
	return runs, nil
}

// analyzeCalls is the analysis of a call and the one beside it; tests
// replace it.
var analyzeCalls = g0a.AnalyzeBeside

// callChecks are the checks of call c, with those of its UAs' recordings
// for the tones of other, the call beside it.
func callChecks(dir string, t topology.Topology, c, other g0a.Call) []g0a.Check {
	return slices.DeleteFunc(analyzeCalls(dir, t, c, other), func(ch g0a.Check) bool {
		return strings.HasPrefix(ch.Name, other.Caller) || strings.HasPrefix(ch.Name, other.Callee)
	})
}

// runChecks are the smoke checks of what v says failed in the run, for the
// call of the UA at caller: "run" for its steps, without the other call's
// wait for the 200 to its BYE, and one that is not judged for each other
// part that failed.
func runChecks(v lab.FinalVerdict, caller netip.AddrPort) []runjson.SmokeCheck {
	var ran []string
	var parts []runjson.SmokeCheck
	for _, p := range v.Parts {
		if p.OK || p.Name == "evidence" {
			continue
		}
		var other []string
		for _, r := range p.Reasons {
			step, errs, _ := strings.Cut(r, ": ")
			if !strings.HasPrefix(step, "execution/") {
				other = append(other, r)
				continue
			}
			lines := slices.DeleteFunc(strings.Split(errs, "\n"), func(l string) bool {
				return byeWait.MatchString("execution/call: "+l) && !strings.HasPrefix(l, caller.String()+" ")
			})
			if len(lines) > 0 {
				ran = append(ran, step+": "+strings.Join(lines, "; "))
			}
		}
		if len(other) > 0 {
			parts = append(parts, runjson.SmokeCheck{Name: "lab " + p.Name, Detail: strings.Join(other, "; ") + ": ", Error: "not judged"})
		}
	}
	return append(parts, runjson.SmokeCheck{Name: "run", OK: len(ran) == 0, Error: strings.Join(ran, "; ")})
}

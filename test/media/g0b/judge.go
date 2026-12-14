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
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// Session is one G0b M01 run as RunM01 saw it, Smoke its smoke checks. Start is when every
// monitor was ready and End is taken before they stop. Execution holds
// why the run itself failed; Measured is set once the needs-revert mark
// is down, when the measurement starts. Summaries, ClockEvents,
// BootChanged and Stepped are the clock evidence by machine.
type Session struct {
	RunID, Dir  string
	BuildID     string
	Start, End  time.Time
	Gates       GateResult
	After       After
	PreRun      []PreRunResult
	Tail        map[string]TailCoverage
	Monitors    []MonitorRecord
	Readings    []Reading
	CallEnd     time.Time
	Verdict     lab.FinalVerdict
	Execution   []string
	Measured    bool
	Summaries   map[string]clock.Summary
	ClockEvents map[string]int
	BootChanged []string
	Stepped     []string
	Smoke       []g0a.Check
	// Item is the baseline item the run ran; nil for the smoke M01.
	Item *Item
	// ProbesStopped is when the probes were stopped, on the host's clock.
	ProbesStopped time.Time
}

// judgedSources are the monitors the verdict needs; chrony's samples are
// diagnostics only.
var judgedSources = []string{"steal-time", "domain-events", "boot-id-change", "kernel-clock-message", "clock-step"}

// executionPart is the part of the verdict a failed step of a run would
// have judged; any other step is smoke's.
var executionPart = map[string]string{"gates": "precondition", "probes": "clock", "readings": "clock", "post-run": "post-run"}

var slug = regexp.MustCompile(`[^a-z0-9]+`)

// Judge gives the one verdict of a run: stdout, smoke.txt, gates.json,
// verdict.json and the exit status all come from it. It covers the smoke
// checks and the lab's gates of one call, not a design 8.1 PASS.
func Judge(s Session, smoke []g0a.Check, cleanupErr, evidenceErr error) lab.FinalVerdict {
	parts := map[string][]string{}
	add := func(part string, why ...string) { parts[part] = append(parts[part], why...) }
	var pre []string
	for _, r := range s.Gates.NotStarted {
		switch g := gateOf(r); {
		case g == "epsilon-rel" || g == "probe-coverage":
			add("clock", r)
		case judge.KeyOf(r) == judge.ExecutionNotStarted:
			// The step's error is also in Execution, which judges it by its step.
		default:
			pre = append(pre, r)
		}
	}
	add("precondition", pre...)
	for _, e := range s.Execution {
		part, ok := executionPart[gateOf(e)]
		if !ok {
			part = "smoke"
		}
		add(part, e)
	}
	if s.Measured && s.Item == nil && len(smoke) == 0 && len(s.Execution) == 0 {
		add("smoke", "execution/smoke: no smoke checks ran")
	}
	for _, c := range smoke {
		if c.Err != nil {
			add("smoke", fmt.Sprintf("content/%s: %v", strings.Trim(slug.ReplaceAllString(strings.ToLower(c.Name), "-"), "-"), c.Err))
		}
	}
	for _, r := range s.PreRun {
		if r.Reason != "" {
			add("clock", r.Reason)
		}
	}
	if s.Measured {
		for _, vm := range slices.Sorted(maps.Keys(s.Tail)) {
			if !s.Tail[vm].Covered {
				add("clock", fmt.Sprintf("observation-requirement/probe-coverage: %s: probes end %.0f ms after its last reading, under 100", vm, s.Tail[vm].MarginMs))
			}
		}
		for _, vm := range slices.Sorted(maps.Keys(s.Summaries)) {
			sum := s.Summaries[vm]
			for _, v := range sum.Void {
				add("clock", vm+": "+v)
			}
			if !sum.FinalReported {
				add("clock", fmt.Sprintf("observation-requirement/probe-coverage: %s: the probe record has no final line from the VM", vm))
			}
		}
	}
	for _, m := range s.Stepped {
		add("clock", "environment-assumption/clock-step: chronyd stepped the clock of "+m)
	}
	if len(s.Monitors) > 0 || s.Measured {
		for _, src := range judgedSources {
			if !slices.ContainsFunc(s.Monitors, func(m MonitorRecord) bool { return m.Source == src }) {
				add("monitors", "observation-requirement/"+src+": no monitor")
			}
		}
	}
	for _, m := range s.Monitors {
		switch {
		case !slices.Contains(judgedSources, m.Source):
		case m.End != EndStopped:
			add("monitors", fmt.Sprintf("observation-requirement/%s: %s %s", m.Source, m.Host, m.End))
		case !s.Start.IsZero() && (m.From.After(s.Start) || m.To.Before(s.End)):
			add("monitors", fmt.Sprintf("observation-requirement/%s: %s does not cover the run", m.Source, m.Host))
		}
	}
	for _, vm := range slices.Sorted(maps.Keys(s.ClockEvents)) {
		if n := s.ClockEvents[vm]; n > 0 {
			add("monitors", fmt.Sprintf("environment-assumption/domain-event: %s: %d pause, resume, restore or migration events", vm, n))
		}
	}
	for _, m := range s.BootChanged {
		add("monitors", "maintenance/boot-id-change: "+m+" booted again during the run")
	}
	a := s.After
	add("post-run", a.Changed...)
	add("post-run", a.Void...)
	if a.TaintAdded != 0 {
		add("post-run", fmt.Sprintf("environment-assumption/kernel-taint: taint bits %d set during the run", a.TaintAdded))
	}
	for _, m := range a.BootIDChanged {
		add("post-run", "maintenance/boot-id-change: "+m+" has another boot ID")
	}
	for _, w := range a.StealWindows {
		if !w.To.Before(s.Start) && !w.From.After(s.End) {
			add("post-run", fmt.Sprintf("maintenance/steal-time: the lab host's steal was over %.2f from %s to %s", StealThreshold, w.From.Format(time.RFC3339Nano), w.To.Format(time.RFC3339Nano)))
		}
	}
	if cleanupErr != nil {
		add("cleanup", "execution/cleanup: "+cleanupErr.Error())
	}
	if evidenceErr != nil {
		add("evidence", "execution/evidence: "+evidenceErr.Error())
	}
	v := lab.FinalVerdict{Schema: lab.VerdictSchema, BuildID: s.BuildID, RunID: s.RunID, OK: true}
	for _, p := range lab.VerdictParts {
		v.Parts = append(v.Parts, lab.VerdictPart{Name: p, OK: len(parts[p]) == 0, Reasons: parts[p], Notes: notes(s, p)})
		v.OK = v.OK && len(parts[p]) == 0
	}
	return v
}

// notes says what the clock part rests on: the readings are only each
// poll of the recordings, as the UA wrapper writes no w0, recorder
// disconnect or anchor yet, and the probes, stopped once the outputs
// were pulled, reach past the last poll by each VM's margin.
func notes(s Session, part string) []string {
	if part != "clock" || !s.Measured {
		return nil
	}
	n := []string{"readings: wavpoll only; w0, recorder disconnect and the last recording anchor are not read"}
	for _, vm := range slices.Sorted(maps.Keys(s.Tail)) {
		n = append(n, fmt.Sprintf("%s: probes stopped at %s, %.0f ms past the last wavpoll on its clock",
			vm, s.ProbesStopped.UTC().Format(time.RFC3339Nano), s.Tail[vm].MarginMs))
	}
	return n
}

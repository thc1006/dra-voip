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
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// goodSession is a run in which everything held.
func goodSession() Session {
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	s := Session{RunID: "20261207T120000Z-a1b2", BuildID: "lab-20261207T100000Z-a1b2", Start: t0, End: t0.Add(time.Minute),
		Measured: true, PreRun: []PreRunResult{{VM: "ua-1"}, {VM: "ua-2"}},
		Tail:      map[string]TailCoverage{"ua-1": {Covered: true, MarginMs: 120}, "ua-2": {Covered: true, MarginMs: 130}},
		Summaries: map[string]clock.Summary{"ua-1": {FinalReported: true}, "ua-2": {FinalReported: true}}}
	for _, src := range judgedSources {
		s.Monitors = append(s.Monitors, MonitorRecord{Source: src, Host: "ua-1", Ready: true, End: EndStopped,
			From: t0.Add(-time.Second), To: t0.Add(2 * time.Minute)})
	}
	return s
}

func TestJudge(t *testing.T) {
	t0 := goodSession().Start
	smoke := []g0a.Check{{Name: "call confirmed"}}
	for _, tc := range []struct {
		part, reason string
		edit         func(s *Session, smoke *[]g0a.Check, cleanup, evidence *error)
	}{
		{"", "", func(*Session, *[]g0a.Check, *error, *error) {}},
		{"post-run", "environment-assumption/bridge-netfilter: ", func(s *Session, _ *[]g0a.Check, _, _ *error) {
			s.After.Changed = []string{"environment-assumption/bridge-netfilter: BrNetfilterLoaded changed"}
		}},
		{"post-run", "environment-assumption/kernel-taint: taint bits 512", func(s *Session, _ *[]g0a.Check, _, _ *error) { s.After.TaintAdded = 512 }},
		{"post-run", "maintenance/boot-id-change: ua-1", func(s *Session, _ *[]g0a.Check, _, _ *error) { s.After.BootIDChanged = []string{"ua-1"} }},
		{"post-run", "maintenance/steal-time: ", func(s *Session, _ *[]g0a.Check, _, _ *error) {
			s.After.StealWindows = []lab.Window{{From: t0.Add(10 * time.Second), To: t0.Add(11 * time.Second)}}
		}},
		{"monitors", "environment-assumption/domain-event: ua-2: 2", func(s *Session, _ *[]g0a.Check, _, _ *error) {
			s.ClockEvents = map[string]int{"ua-1": 0, "ua-2": 2}
		}},
		{"monitors", "observation-requirement/clock-step: ua-1 lost", func(s *Session, _ *[]g0a.Check, _, _ *error) { s.Monitors[4].End = EndLost }},
		{"monitors", "observation-requirement/steal-time: ua-1 does not cover", func(s *Session, _ *[]g0a.Check, _, _ *error) {
			s.Monitors[0].To = t0.Add(30 * time.Second)
		}},
		{"clock", "observation-requirement/probe-coverage: ua-2: probes end 99 ms", func(s *Session, _ *[]g0a.Check, _, _ *error) {
			s.Tail["ua-2"] = TailCoverage{MarginMs: 99}
		}},
		{"clock", "observation-requirement/probe-coverage: ua-1: the probe record has no final line", func(s *Session, _ *[]g0a.Check, _, _ *error) {
			s.Summaries["ua-1"] = clock.Summary{}
		}},
		{"clock", "environment-assumption/clock-step: chronyd stepped the clock of ua-2", func(s *Session, _ *[]g0a.Check, _, _ *error) { s.Stepped = []string{"ua-2"} }},
		{"clock", "declared-limit/epsilon-rel: ua-2", func(s *Session, _ *[]g0a.Check, _, _ *error) {
			s.PreRun[1].Reason = "declared-limit/epsilon-rel: ua-2: 21.000 ms before the run, over 20 ms"
		}},
		{"smoke", "content/call-confirmed: no CONFIRMED", func(_ *Session, c *[]g0a.Check, _, _ *error) {
			*c = []g0a.Check{{Name: "call confirmed", Err: errors.New("no CONFIRMED")}}
		}},
		{"smoke", "execution/push-inputs: ", func(s *Session, _ *[]g0a.Check, _, _ *error) {
			s.Execution = []string{"execution/push-inputs: scp failed"}
		}},
		{"precondition", "execution/gates: ip rule", func(s *Session, _ *[]g0a.Check, _, _ *error) {
			s.Execution = []string{"execution/gates: ip rule failed"}
		}},
		// A step that stops the run before its call records its error twice.
		{"smoke", "execution/netem: tc", func(s *Session, _ *[]g0a.Check, _, _ *error) {
			s.Execution = []string{"execution/netem: tc failed"}
			s.Gates.NotStarted = []string{"execution/not-started: netem: tc failed"}
		}},
		{"post-run", "execution/post-run: ", func(s *Session, _ *[]g0a.Check, _, _ *error) {
			s.Execution = []string{"execution/post-run: no lab/before"}
		}},
		{"clock", "execution/probes: ", func(s *Session, _ *[]g0a.Check, _, _ *error) {
			s.Execution = []string{"execution/probes: no final line"}
		}},
		{"precondition", "precondition/lab-table: ", func(s *Session, _ *[]g0a.Check, _, _ *error) {
			s.Gates.NotStarted = []string{"precondition/lab-table: table bridge dravoip_lab is missing"}
		}},
		{"cleanup", "execution/cleanup: relay-1 not deleted", func(_ *Session, _ *[]g0a.Check, c, _ *error) { *c = errors.New("relay-1 not deleted") }},
		{"evidence", "execution/evidence: verdict.json", func(_ *Session, _ *[]g0a.Check, _, e *error) { *e = errors.New("verdict.json: disk full") }},
	} {
		s, c := goodSession(), smoke
		var cleanup, evidence error
		tc.edit(&s, &c, &cleanup, &evidence)
		v := Judge(s, c, cleanup, evidence)
		if err := v.Check(s.BuildID, s.RunID); err != nil {
			t.Fatalf("%s: %v", tc.reason, err)
		}
		if v.OK != (tc.part == "") {
			t.Errorf("%q: ok %v", tc.reason, v.OK)
		}
		for _, p := range v.Parts {
			if bad := p.Name == tc.part; p.OK == bad || bad && (len(p.Reasons) != 1 || !strings.HasPrefix(p.Reasons[0], tc.reason)) {
				t.Errorf("%q: part %+v", tc.reason, p)
			}
		}
	}
}

func TestJudgeClockNotes(t *testing.T) {
	s := goodSession()
	s.ProbesStopped = s.Start.Add(40 * time.Second)
	v := Judge(s, []g0a.Check{{Name: "call confirmed"}}, nil, nil)
	n := strings.Join(v.Parts[2].Notes, "\n")
	if !v.OK || !strings.Contains(n, "readings: wavpoll only") || !strings.Contains(n, "ua-2: probes stopped at 2026-12-07T12:00:40Z, 130 ms past the last wavpoll") {
		t.Errorf("clock notes %q", v.Parts[2].Notes)
	}
	for i, p := range v.Parts {
		if i != 2 && len(p.Notes) > 0 {
			t.Errorf("part %s has notes", p.Name)
		}
	}
}

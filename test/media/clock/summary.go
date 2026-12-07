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

package clock

import (
	"errors"
	"fmt"
	"time"
)

// SummaryInput is what Summarize needs besides one VM's probe record.
type SummaryInput struct {
	// PreRunFrom and PreRunTo bound the window probed before the run, ns
	// of the host's clock.
	PreRunFrom, PreRunTo int64
	// Readings are the VM's readings the run maps to the main timeline, ns
	// of the VM's clock; none if the run did not start.
	Readings   []int64
	R, LimitMs float64
	// Clocksource is the VM's.
	Clocksource    string
	ChronydStepped bool
	// DomainEvents counts the VM's pauses, resumes and migrations.
	DomainEvents int
}

// Steps holds each side's first and last step counts. The host's count
// starts at 0, when probe arms its timer, so a HostFirst other than 0 is a
// step too.
type Steps struct {
	HostFirst, HostLast, VMFirst, VMLast int64
}

// Summary is one VM's clock evidence for a run. Times are ns: FirstAt,
// LastAt and WarmupT1 of the host's clock, LastT2 and LastReadingAt of the
// VM's.
type Summary struct {
	Count, Lost, Gaps int
	FirstAt, LastAt   int64
	// WarmupT1 is the last answered probe sent before the pre-run window.
	WarmupT1        *int64
	PreRunEpsilonMs float64
	// LastT2 is the last answered probe's; LastReadingAt is nil without
	// readings.
	LastT2        int64
	LastReadingAt *int64
	MaxEpsilonMs  float64
	// EmptyIntersections and Uncovered count the readings whose bounds do
	// not intersect and those without an answered probe on one side.
	EmptyIntersections, Uncovered int
	Feasible                      bool
	Steps                         Steps
	FinalReported                 bool
	IdentityChanged               bool
	StepHappened                  bool
	StepWhy                       string
	LimitMs                       float64
	ChronydStepped                bool
	DomainEvents                  int
	// NotStart holds why the run must not start, Void why judgments that
	// compare this VM's clock with the host's are void.
	NotStart, Void []string
}

// Summarize sums up one VM's probe record for a run and the gates that keep
// the run from starting: a clocksource other than kvm-clock, no answered
// probe within 50 ms before the pre-run window, and a pre-run epsilon over
// the limit. Each gate gives a reason of its own. Each reading and each
// pre-run probe scans every probe, so the cost grows with their product.
func Summarize(rec Record, in SummaryInput) Summary {
	s := Summary{Count: len(rec.Probes), Gaps: rec.Gaps, LimitMs: in.LimitMs,
		ChronydStepped: in.ChronydStepped, DomainEvents: in.DomainEvents}
	s.StepHappened, s.StepWhy = StepHappened(rec)
	s.Feasible, _, _ = Feasible(rec.Probes, in.R)
	var vm first[Identity]
	for i, p := range rec.Probes {
		if i == 0 {
			s.FirstAt, s.Steps.HostFirst = p.T1, p.StepsHost
		}
		s.LastAt, s.Steps.HostLast = p.T1, p.StepsHost
		if p.Lost {
			s.Lost++
			continue
		}
		if !vm.seen {
			s.Steps.VMFirst = p.StepsVM
		}
		vm.see(p.VM)
		s.LastT2, s.Steps.VMLast = p.T2, p.StepsVM
		if p.T1 < in.PreRunFrom {
			s.WarmupT1 = new(p.T1)
		}
	}
	if f := rec.Final; f != nil {
		s.Steps.HostLast = f.StepsHost
		if !f.Missing {
			s.FinalReported, s.Steps.VMLast = true, f.StepsVM
			vm.see(f.VM)
		}
	}
	s.IdentityChanged = vm.differs

	for _, v := range in.Readings {
		if s.LastReadingAt == nil || v > *s.LastReadingAt {
			s.LastReadingAt = new(v)
		}
		switch _, _, eps, err := Epsilon(rec.Probes, v, in.R); {
		case errors.Is(err, ErrEmptyIntersection):
			s.EmptyIntersections++
		case err != nil:
			s.Uncovered++
		default:
			s.MaxEpsilonMs = max(s.MaxEpsilonMs, eps/1e6)
		}
	}

	add := func(format string, a ...any) { s.NotStart = append(s.NotStart, fmt.Sprintf(format, a...)) }
	if in.Clocksource != "kvm-clock" {
		add("precondition/clocksource: %q", in.Clocksource)
	}
	if s.WarmupT1 == nil || *s.WarmupT1 < in.PreRunFrom-near {
		add("observation-requirement/probe-coverage: no answered probe within 50 ms before the pre-run window")
	}
	eps, err := PreRun(rec.Probes, in.PreRunFrom, in.PreRunTo, in.R)
	s.PreRunEpsilonMs = eps / 1e6
	switch {
	case errors.Is(err, ErrEmptyIntersection):
		add("environment-assumption/clock-empty: pre-run window: %v", err)
	case err != nil:
		add("observation-requirement/probe-coverage: pre-run window: %v", err)
	case s.PreRunEpsilonMs > in.LimitMs:
		add("declared-limit/epsilon-rel: %.3f ms before the run, over %g ms", s.PreRunEpsilonMs, in.LimitMs)
	}
	s.Void = s.VoidReasons()
	return s
}

// VoidReasons works out from s why the judgments that compare this VM's
// clock with the host's are void: a step, a probe record that does not fit
// the rate bound, an empty intersection, a domain event, an epsilon over the
// limit, or a reading the probes do not cover, which includes probing for
// less than 100 ms after the last reading.
func (s Summary) VoidReasons() []string {
	var why []string
	add := func(format string, a ...any) { why = append(why, fmt.Sprintf(format, a...)) }
	if s.StepHappened {
		add("environment-assumption/clock-step: %s", s.StepWhy)
	}
	if s.ChronydStepped {
		add("environment-assumption/clock-step: chronyd stepped the clock")
	}
	if !s.Feasible {
		add("environment-assumption/clock-infeasible: the probes do not fit the rate bound")
	}
	if s.EmptyIntersections > 0 {
		add("environment-assumption/clock-empty: %d readings", s.EmptyIntersections)
	}
	if s.DomainEvents > 0 {
		add("environment-assumption/domain-event: %d pause, resume or migration events", s.DomainEvents)
	}
	if s.MaxEpsilonMs > s.LimitMs {
		add("declared-limit/epsilon-rel: %.3f ms during the run, over %g ms", s.MaxEpsilonMs, s.LimitMs)
	}
	if s.Uncovered > 0 {
		add("observation-requirement/probe-coverage: %d readings without a probe on one side", s.Uncovered)
	}
	if last := s.LastReadingAt; last != nil && s.LastT2 < *last+100_000_000 {
		add("observation-requirement/probe-coverage: probes end %v after the last reading, under 100ms", time.Duration(s.LastT2-*last))
	}
	return why
}

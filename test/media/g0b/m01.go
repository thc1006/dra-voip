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
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// ops are the steps of a run that reach the lab; RunM01 takes them from
// Deps and tests fake them.
type ops interface {
	preCheck(ctx context.Context, rc RunContext) ([]string, error)
	startMonitors(ctx context.Context, rc RunContext) (monitorSet, error)
	preRun(ctx context.Context, rc RunContext) (GateResult, error)
	startProbes(ctx context.Context, rc RunContext) (probeSet, error)
	clearNeedsRevert(runID string) error
	now() time.Time
}

type monitorSet interface {
	Stop(ctx context.Context) ([]MonitorRecord, error)
	ClockEvents() map[string]int
	BootChanged() []string
	Chronyd(machine string) []string
}

type probeSet interface {
	PreRun(ctx context.Context) ([]PreRunResult, error)
	Stop(ctx context.Context, readings []Reading) (map[string]TailCoverage, error)
}

// teardownTimeout bounds a run's teardown, on a context of its own.
const teardownTimeout = 2 * time.Minute

func runM01(ctx context.Context, o ops, d Deps, rc RunContext, c g0a.Call) (Session, error) {
	s := Session{RunID: rc.RunID, Dir: rc.Dir, BuildID: d.Build.BuildID}
	if err := g0a.Prepare(rc.Dir, rc.RunID, d.Topology, c, 0, "podman"); err != nil {
		return s, err
	}
	r := &run{o: o, d: d, rc: rc, c: c, s: &s}
	r.steps(ctx)
	return s, r.finish(ctx)
}

// run is a run in progress: what it started, to stop, and what its gates
// found.
type run struct {
	o      ops
	d      Deps
	rc     RunContext
	c      g0a.Call
	s      *Session
	ran    []string
	mons   monitorSet
	probes probeSet
	errs   []error
}

func (r *run) exec(item string, err error) {
	r.s.Execution = append(r.s.Execution, fmt.Sprintf("execution/%s: %v", item, err))
}

func (r *run) steps(ctx context.Context) {
	o, rc, s := r.o, r.rc, r.s
	why, err := o.preCheck(ctx, rc)
	if r.ran = PreCheckRan(why); err != nil {
		why = append(why, reason("lab-build", "%v", err))
	}
	if s.Gates.NotStarted = why; len(why) > 0 {
		return
	}
	r.ran = append(r.ran, "monitor-ready")
	if r.mons, err = o.startMonitors(ctx, rc); err != nil {
		s.Gates.NotStarted = []string{err.Error()}
		return
	}
	s.Start = o.now()
	g, err := o.preRun(ctx, rc)
	if s.Gates = g; err != nil {
		r.exec("gates", err)
	}
	if err != nil || len(g.NotStarted) > 0 {
		return
	}
	r.ran = append(r.ran, "epsilon-rel", "probe-coverage")
	if r.probes, err = o.startProbes(ctx, rc); err == nil {
		s.PreRun, err = r.probes.PreRun(ctx)
	}
	if err != nil {
		s.Gates.NotStarted = append(s.Gates.NotStarted, reason("probe-coverage", "%v", err))
	}
}

// finish stops what the run started, in reverse, takes End, stops the
// monitors, judges and writes gates.json and verdict.json, on a context
// of its own, so a canceled run is stopped too.
func (r *run) finish(ctx context.Context) error {
	o, rc, s := r.o, r.rc, r.s
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), teardownTimeout)
	defer cancel()
	if r.probes != nil {
		tail, err := r.probes.Stop(tctx, s.Readings)
		s.Tail = tail
		if err != nil && s.Measured {
			r.exec("probes", err)
		}
	}
	s.End = o.now()
	if r.mons != nil {
		recs, err := r.mons.Stop(tctx)
		s.Monitors, s.ClockEvents, s.BootChanged = recs, r.mons.ClockEvents(), r.mons.BootChanged()
		if err != nil {
			r.errs = append(r.errs, err)
		}
		for _, m := range append([]string{lab.HostRole}, rc.Sets.Clock...) {
			if stepped(r.mons.Chronyd(m)) {
				s.Stepped = append(s.Stepped, m)
			}
		}
	}
	return r.record()
}

// record judges the run and writes its gates and verdict; the verdict
// says when a record could not be written, and the mark stays unless the
// run held.
func (r *run) record() error {
	s, rc := r.s, r.rc
	reasons := slices.Clone(s.Gates.NotStarted)
	for _, p := range s.PreRun {
		if p.Reason != "" {
			reasons = append(reasons, p.Reason)
		}
	}
	g := lab.GatesRecord{Schema: lab.GatesSchema, BuildID: s.BuildID, RunID: s.RunID, Names: GateNames,
		VMs: rc.Sets.Clock, Gates: Outcomes(slices.Concat(s.Gates.Ran, r.ran), reasons),
		ConvergenceSeconds: s.Gates.ConvergenceSeconds, ConvergenceWallSeconds: s.Gates.ConvergenceWallSeconds}
	if err := os.MkdirAll(filepath.Join(rc.Dir, "lab"), 0o700); err != nil {
		return err
	}
	gerr := lab.WriteRecord(filepath.Join(rc.Dir, "lab", "gates.json"), g)
	s.Verdict = Judge(*s, nil, nil, errors.Join(append(r.errs, gerr)...))
	if err := lab.WriteRecord(filepath.Join(rc.Dir, "lab", "verdict.json"), s.Verdict); err != nil {
		return err
	}
	if s.Verdict.OK {
		return r.o.clearNeedsRevert(s.RunID)
	}
	return nil
}

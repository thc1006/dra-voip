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
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// ops are the steps of a run that reach the lab; RunM01 takes them from
// Deps and tests fake them.
type ops interface {
	preCheck(ctx context.Context, rc RunContext) ([]string, error)
	startMonitors(ctx context.Context, rc RunContext) (monitorSet, error)
	preRun(ctx context.Context, rc RunContext) (GateResult, error)
	startProbes(ctx context.Context, rc RunContext) (probeSet, error)
	markNeedsRevert(runID string) error
	bumpRunCount() error
	push(ctx context.Context, rc RunContext, c g0a.Call) error
	startNAT(ctx context.Context, rc RunContext) error
	saveNAT(ctx context.Context, rc RunContext, when string) error
	startNetem(ctx context.Context, rc RunContext, taps []netemTap) (netemSet, []string, error)
	startCaptures(ctx context.Context, rc RunContext) (captureSet, error)
	startWorkload(ctx context.Context, rc RunContext, c g0a.Call) error
	checkImages(ctx context.Context, rc RunContext, c g0a.Call) []string
	call(ctx context.Context, rc RunContext, c g0a.Call, ended <-chan struct{}, redo again) (time.Time, error)
	pull(ctx context.Context, rc RunContext, c g0a.Call) error
	postRun(ctx context.Context, rc RunContext, before GateResult) (After, error)
	teardown(ctx context.Context, rc RunContext) (cleanup, evidence error)
	clearNeedsRevert(runID string) error
	analyze(rc RunContext, c g0a.Call) []g0a.Check
	chooseRelay(rc RunContext, c g0a.Call) error
	writeRunJSON(rc RunContext, s Session, c g0a.Call) error
	recordBuild(ctx context.Context, rc RunContext, workload bool) error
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

type netemSet interface {
	Stop(ctx context.Context) error
}

type captureSet interface {
	Stop(ctx context.Context) (map[string]g0a.StopResult, error)
	BridgeDone() <-chan struct{}
}

// teardownTimeout bounds a run's teardown, on a context of its own.
const teardownTimeout = 2 * time.Minute

type abortKey struct{}

// WithAbort returns ctx with abort, whose close ends the stops and the
// teardown of a run that ctx's own end does not.
func WithAbort(ctx context.Context, abort <-chan struct{}) context.Context {
	return context.WithValue(ctx, abortKey{}, abort)
}

// Abort returns the abort WithAbort put in ctx, or nil.
func Abort(ctx context.Context) <-chan struct{} {
	abort, _ := ctx.Value(abortKey{}).(<-chan struct{})
	return abort
}

// stopContext is a context for stopping a run: it outlives ctx for
// teardownTimeout, unless the abort of WithAbort closes.
func stopContext(ctx context.Context) (context.Context, context.CancelFunc) {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), teardownTimeout)
	if abort := Abort(ctx); abort != nil {
		select {
		case <-abort:
			cancel()
		default:
		}
		go func() {
			select {
			case <-abort:
				cancel()
			case <-sctx.Done():
			}
		}()
	}
	return sctx, cancel
}

func runM01(ctx context.Context, o ops, d Deps, rc RunContext, c g0a.Call) (Session, error) {
	s := Session{RunID: rc.RunID, Dir: rc.Dir, BuildID: d.Build.BuildID, Item: rc.Item}
	su, err := setupOf(rc.Item, d.Topology, c)
	if err != nil {
		return s, err
	}
	// G0's Kamailio does not fork, adds no alias behind a NAT and takes no
	// SRTP profile.
	if (rc.Item.fork() != nil || su.nat != nil || su.srtp != nil) && !d.G2 {
		return s, fmt.Errorf("%s runs only on the G2 path", rc.Item.CaseID)
	}
	if su.duration > 0 {
		c.Duration = su.duration
	}
	if d.G2 && rc.Item.apart() {
		c.Duration += redialExtra
	}
	// run.json records the item's seed and oracle, whose tone the
	// analysis plays back.
	seed, tone := uint64(0), g0a.DefaultTone
	if rc.Item != nil {
		seed, tone = rc.Item.Seed, g0a.OracleTone(rc.Item.Oracle)
	}
	if err := g0a.PrepareTone(rc.Dir, rc.RunID, d.Topology, c, seed, tone, "podman"); err != nil {
		return s, err
	}
	for _, b := range rc.Item.calls(c)[1:] {
		if err := g0a.LayOutUAs(rc.Dir, d.Topology, b, seed, tone, "podman"); err != nil {
			return s, err
		}
	}
	// The fork's UA plays as a callee; the caller's file is written again,
	// the same.
	if f := rc.Item.fork(); f != nil {
		fc := g0a.Call{Caller: c.Caller, Callee: f.To, Duration: c.Duration}
		if err := g0a.LayOutUAs(rc.Dir, d.Topology, fc, seed, tone, "podman"); err != nil {
			return s, err
		}
	}
	if !d.G2 {
		if err := g0a.WriteVariant(rc.Dir, su.kamailio); err != nil {
			return s, err
		}
	}
	if su.mix != nil {
		if err := g0a.WriteMix(rc.Dir, d.Topology, c, *su.mix, seed, tone); err != nil {
			return s, err
		}
	}
	r := &run{o: o, d: d, rc: rc, c: c, s: &s, su: su}
	r.steps(ctx)
	return s, r.finish(ctx)
}

// run is a run in progress: what it started, to stop, and what its gates
// found.
type run struct {
	o        ops
	d        Deps
	rc       RunContext
	c        g0a.Call
	su       setup
	s        *Session
	ran      []string
	mons     monitorSet
	probes   probeSet
	caps     captureSet
	netem    netemSet
	started  bool // workload or inputs on the VMs: tear down
	workload bool // Kamailio and the relays started
	smoke    []g0a.Check
	errs     []error
}

// checkModules and checkLoaded are g0a.CheckModules and
// g0a.MissingModules, which read the lab host's /proc/modules; tests
// replace them.
var checkModules, checkLoaded = g0a.CheckModules, g0a.MissingModules

// netemModules are what tc loads for a netem tap.
var netemModules = []string{"sch_netem", "sch_htb", "cls_u32"}

// missingModules is why the run must not start: a kernel module the rules
// it loads or its netem need is not loaded, and nft or tc would load it.
func (r *run) missingModules() []string {
	var out []string
	add := func(why runjson.Reason, err error) {
		if err != nil {
			why = runjson.Reason(judge.PreconditionKernelModule.Reason(err.Error()))
		}
		if why != "" {
			out = append(out, string(why))
		}
	}
	var rules []string
	for _, t := range r.su.timed {
		rules = append(rules, t.Rule)
	}
	if len(rules) > 0 {
		add(checkModules(rules...))
	}
	if len(r.su.netem) > 0 {
		add(checkLoaded(netemModules...))
	}
	return out
}

func (r *run) exec(item string, err error) {
	r.s.Execution = append(r.s.Execution, fmt.Sprintf("execution/%s: %v", item, err))
}

// stop is exec for a step before the call that is judged: the run did not
// start.
func (r *run) stop(item string, err error) {
	r.exec(item, err)
	r.s.Gates.NotStarted = append(r.s.Gates.NotStarted, judge.ExecutionNotStarted.Reason(fmt.Sprintf("%s: %v", item, err)))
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
		why := err.Error()
		if gateOf(why) != "monitor-ready" {
			why = reason("monitor-ready", "%v", err)
		}
		s.Gates.NotStarted = []string{why}
		return
	}
	s.Start = o.now()
	g, err := o.preRun(ctx, rc)
	// Checked after the gates, so that run.json has the lab they read.
	g.NotStarted = append(g.NotStarted, r.missingModules()...)
	if s.Gates = g; err != nil {
		r.stop("gates", err)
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
	if err != nil || slices.ContainsFunc(s.PreRun, func(p PreRunResult) bool { return p.Reason != "" }) {
		return
	}
	// The mark first: a run cut between the two then must revert, which
	// resets the count.
	if err := o.markNeedsRevert(rc.RunID); err != nil {
		r.stop("needs-revert", err)
		return
	}
	if err := o.bumpRunCount(); err != nil {
		r.stop("run-count", err)
		return
	}
	s.Measured = true
	r.started = true
	// Before the push: a robustness run that fails later keeps its netem
	// records.
	r.ran = append(r.ran, "netem")
	r.netem, why, err = o.startNetem(ctx, rc, r.su.netem)
	if err != nil {
		// The netem gate's own reason, so gates.json does not pass it.
		r.exec("netem", err)
		s.Gates.NotStarted = append(s.Gates.NotStarted, reason("netem", "%v", err))
		return
	}
	if len(why) > 0 {
		s.Gates.NotStarted = append(s.Gates.NotStarted, why...)
		return
	}
	if err := o.push(ctx, rc, r.c); err != nil {
		r.stop("push-inputs", err)
		return
	}
	if r.su.nat != nil {
		if err := o.startNAT(ctx, rc); err != nil {
			r.stop("nat", err)
			return
		}
	}
	if r.caps, err = o.startCaptures(ctx, rc); err != nil {
		r.stop("capture", err)
		return
	}
	if err := o.startWorkload(ctx, rc, r.c); err != nil {
		r.stop("workload", err)
		return
	}
	r.workload = true
	r.ran = append(r.ran, "image-id")
	if bad := o.checkImages(ctx, rc, r.c); len(bad) > 0 {
		for _, b := range bad {
			s.Gates.NotStarted = append(s.Gates.NotStarted, reason("image-id", "%s", b))
		}
		return
	}
	s.CallEnd, err = o.call(ctx, rc, r.c, r.caps.BridgeDone(), r.recapture)
	switch {
	case errors.Is(err, errOtherRelay):
		r.stop("call", err)
		return
	case err != nil:
		r.exec("call", err)
	}
	if r.su.nat != nil {
		if err := o.saveNAT(ctx, rc, "call"); err != nil {
			r.exec("nat", err)
		}
	}
	if err := o.pull(ctx, rc, r.c); err != nil {
		r.exec("pull-outputs", err)
		return
	}
	if len(r.su.calleeEnv) > 0 {
		if err := g0a.CheckConnect(rc.Dir, r.c.Callee); err != nil {
			r.exec("connect", fmt.Errorf("the callee's schedule does not count from the connect: %w", err))
		}
	}
	if s.Readings, err = readings(rc, r.d.Lab, r.c); err != nil {
		r.exec("readings", err)
	}
}

// recapture ends the captures of try n of the first call after their tail,
// keeps them in capture-N and starts the run's captures anew.
func (r *run) recapture(ctx context.Context, n int) (<-chan struct{}, error) {
	if err := r.d.Sleep(ctx, captureTail(r.d.G2)); err != nil {
		return nil, err
	}
	caps, dir := r.caps, filepath.Join(r.rc.Dir, "capture")
	r.caps = nil
	_, err := caps.Stop(ctx)
	if err == nil {
		err = os.Rename(dir, fmt.Sprintf("%s-%d", dir, n))
	}
	if err == nil {
		err = os.Mkdir(dir, 0o700)
	}
	if err != nil {
		return nil, err
	}
	if caps, err = r.o.startCaptures(ctx, r.rc); err != nil {
		return nil, err
	}
	r.caps = caps
	return caps.BridgeDone(), nil
}

// captureTail is how long the captures run on after the call's end, which
// shows in them: lab.CaptureTail holds its tail, and on the G2 path three
// seconds hold the delete that the gate forwards to the relay's backend
// after the BYE.
func captureTail(g2 bool) time.Duration {
	if g2 {
		return 3 * time.Second
	}
	return lab.CaptureTail
}

// finish stops what the run started, takes the lab after the run and End,
// stops the monitors, tears the workload down, judges and writes gates.json
// and verdict.json. Teardown has a context of its own, so a canceled run is
// torn down too.
func (r *run) finish(ctx context.Context) error {
	// On the G2 path the stop's reading says which worker's clock the run read.
	r.rc.Sets.Clock = r.rc.Sets.settled(r.s.Readings)
	o, rc, s := r.o, r.rc, r.s
	tctx, cancel := stopContext(ctx)
	defer cancel()
	if r.probes != nil {
		s.ProbesStopped = o.now()
		tail, err := r.probes.Stop(tctx, s.Readings)
		s.Tail = tail
		if err != nil && s.Measured {
			r.exec("probes", err)
		}
	}
	if r.caps != nil && !s.CallEnd.IsZero() {
		_ = r.d.Sleep(tctx, captureTail(r.d.G2))
	}
	// Before the captures, which must have all that netem counted.
	if r.netem != nil {
		if err := r.netem.Stop(tctx); err != nil {
			r.exec("netem", err)
		}
	}
	if r.caps != nil {
		if _, err := r.caps.Stop(tctx); err != nil {
			r.exec("capture", err)
		}
	}
	if s.Measured {
		a, err := o.postRun(tctx, rc, s.Gates)
		if s.After = a; err != nil {
			r.exec("post-run", err)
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
	// A run held back by its gates records its build too.
	if !s.Start.IsZero() {
		if err := o.recordBuild(tctx, rc, r.workload); err != nil {
			r.errs = append(r.errs, err)
		}
	}
	var cleanupErr error
	if r.started {
		// Teardown gets its own 2 minutes, whatever the stops before took.
		dctx, dcancel := stopContext(ctx)
		var evErr error
		cleanupErr, evErr = o.teardown(dctx, rc)
		dcancel()
		if evErr != nil {
			r.errs = append(r.errs, evErr)
		}
	}
	// The oracle judges an item's run, not the smoke checks, on the relay
	// Kamailio chose.
	switch {
	case s.Measured && s.Item == nil:
		r.smoke = o.analyze(rc, r.c)
		s.Smoke = r.smoke
	case s.Measured:
		if err := o.chooseRelay(rc, r.c); err != nil {
			r.errs = append(r.errs, fmt.Errorf("the relay Kamailio chose: %w", err))
		}
	}
	if s.Measured {
		s.Summaries = summaries(rc, s)
	}
	return r.record(cleanupErr)
}

// record judges the run and writes its gates and verdict; the verdict
// says when a record could not be written, and the mark stays unless the
// run held.
func (r *run) record(cleanupErr error) error {
	s, rc := r.s, r.rc
	reasons := notStarted(*s)
	g := lab.GatesRecord{Schema: lab.GatesSchema, BuildID: s.BuildID, RunID: s.RunID, Names: lab.GateNames,
		VMs: rc.Sets.Clock, Gates: Outcomes(slices.Concat(s.Gates.Ran, r.ran), reasons),
		ConvergenceSeconds: s.Gates.ConvergenceSeconds, ConvergenceWallSeconds: s.Gates.ConvergenceWallSeconds}
	if err := os.MkdirAll(filepath.Join(rc.Dir, "lab"), 0o700); err != nil {
		return err
	}
	gerr := lab.WriteRecord(filepath.Join(rc.Dir, "lab", "gates.json"), g)
	s.Verdict = Judge(*s, r.smoke, cleanupErr, errors.Join(append(r.errs, gerr)...))
	verdict := filepath.Join(rc.Dir, "lab", "verdict.json")
	if err := lab.WriteRecord(verdict, s.Verdict); err != nil {
		return err
	}
	// run.json names verdict.json by its SHA-256; when it cannot be
	// written there is none, and verdict.json says why.
	if err := r.o.writeRunJSON(rc, *s, r.c); err != nil {
		s.Verdict = Judge(*s, r.smoke, cleanupErr, errors.Join(append(r.errs, gerr, err)...))
		if err := lab.WriteRecord(verdict, s.Verdict); err != nil {
			return err
		}
	}
	// A stop of relay-1 leaves the lab to revert, even when the run held.
	if s.Verdict.OK && !r.su.stops() {
		return r.o.clearNeedsRevert(s.RunID)
	}
	return nil
}

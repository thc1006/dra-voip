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
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0a/cli"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/suite"
)

const suiteUsage = `usage: g0run suite new -env ENV -oracle FILE (-out-root DIR | -allow-unapproved) [-seed N] [-only LIST] [-purpose P] [-netem-delay-ms N] [-netem-jitter-ms N]
       g0run suite capture -dir DIR -oracle FILE [-- VARIANT-FLAGS...]
       g0run suite analyze -dir DIR -oracle FILE

suite new plans a G0 baseline suite of environment ENV, g0a-podman,
g0a-docker or g0b, with oracle FILE: three rounds of every item, each in
an order shuffled by seed N, random by default. A g0b baseline suite
has each item's three runs back to back, and with -purpose check its
runs are checks of the lab. A g0b suite with -purpose robustness runs
M20 port-block and stop-relay three times each under netem jitter:
a delay of 150 ms and a jitter of 140 ms, the design's series. With
-netem-delay-ms or -netem-jitter-ms it is another experiment, which
suite.json records as netem and robustness.txt names in its first line.
Over 70 ms of jitter, the design's series included, a suite is a stress
run: robustness.txt says that a call invalid for its pre-injection
placement is expected there, not a failure. It makes the suite's
directory under DIR, named by the suite ID, writes its suite.json and
prints the directory. FILE must be approved; with -allow-unapproved,
the suite goes under _output/scratch instead. With -only, the suite
runs only the items LIST names, comma-separated, each as CASE for all
its variants or as CASE/VARIANT. With -purpose calibration, the suite
is a calibration batch instead: five rounds, each in an order shuffled
by seed N, of four runs of M01 and one of each M20 variant and, in G0a,
of T2. A g0b calibration suite has no start gate.

suite capture runs, in order, each run of a G0a suite in DIR that is not
captured yet, as g0run variant -out-root DIR runs it with
VARIANT-FLAGS, with -purpose calibration in a calibration suite, and
records its run ID in suite.json. Before each run of a G0a suite, it
waits up to 10 minutes for the host's load1 to be at most the suite's
start gate of 32, and records in suite.json how the wait ended.
FILE must be the suite's oracle. A run that leaves no run directory
stops the capture; a later capture goes on from that run.

suite analyze analyzes each captured run of the suite in DIR, records
in suite.json what follows it, adds the reruns it needs for the next
capture, and lists the run's files in DIR/SHA256SUMS. In a baseline
suite, it judges each run with the suite's oracle FILE and writes the
judgments and the outcome to its run.json; labctl suite captures the
runs of a g0b suite. In a calibration suite, it measures each run with
FILE into the run's calib.json, which g0run calibrate reads. A run whose
wait for the start gate ran out, or whose host read a load1 over the
gate before its capture, is left out and, unless it is a rerun itself,
run again. Once each run of a robustness suite has its result, it
writes DIR/robustness.txt: how many runs of each item held the negative
condition, and each run's outcome.

Exit status: 0 on success, 1 on an error, 2 for a usage error.`

// runVariant is g0run variant, a seam for tests.
var runVariant = cli.Run

// captureRun captures run r of a suite of purpose in dir with g0run
// variant.
func captureRun(oracleFile string, purpose runjson.Purpose, flags []string, stdout, stderr io.Writer) suite.Capturer {
	return func(_ context.Context, dir string, r suite.Run) (runjson.RunID, error) {
		args := []string{"variant", "-case", r.CaseID, "-variant", string(r.Variant), "-out-root", dir, "-oracle", oracleFile}
		if purpose == "calibration" {
			args = append(args, "-purpose", "calibration")
		}
		var out bytes.Buffer
		// A failed check still leaves a run to analyze.
		_ = runVariant(append(args, flags...), &out, stderr)
		_, _ = stdout.Write(out.Bytes())
		first, _, _ := bufio.NewReader(&out).ReadLine()
		run := string(first)
		if fi, err := os.Stat(run); err != nil || !fi.IsDir() || filepath.Dir(run) != filepath.Clean(dir) {
			return "", fmt.Errorf("g0run variant left no run directory under %s", dir)
		}
		return runjson.RunID(filepath.Base(run)), nil
	}
}

// loadGate is the start gate of a G0a suite, the one the G0a podman
// calibration batch of 2026-12-10 was captured under.
var loadGate = suite.LoadGate{Load1: 32, WaitS: 600}

// readLoad and loadPoll are how and how often a G0a capture reads the
// load while it waits for the gate, seams for tests.
var readLoad, loadPoll = g0a.ReadLoad, 30 * time.Second

// gated captures run r with capture once the load1 that readLoad reads
// is at most g's, or g's wait ran out, and records how the wait ended in
// the run, the first not captured yet.
func gated(g suite.LoadGate, capture suite.Capturer) suite.Capturer {
	return func(ctx context.Context, dir string, r suite.Run) (runjson.RunID, error) {
		var w suite.LoadWait
		start := time.Now()
		for {
			l, err := readLoad()
			if err != nil {
				return "", err
			}
			waited := time.Since(start)
			w = suite.LoadWait{Load1: l.Load1, WaitedS: int(waited.Seconds())}
			if l.Load1 <= g.Load1 {
				break
			}
			if waited >= time.Duration(g.WaitS)*time.Second {
				w.Expired = true
				break
			}
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(loadPoll):
			}
		}
		s, err := suite.Load(dir)
		if err != nil {
			return "", err
		}
		i := slices.IndexFunc(s.Runs, func(r suite.Run) bool { return r.RunID == "" })
		s.Runs[i].LoadWait = &w
		if err := s.Save(dir); err != nil {
			return "", err
		}
		return capture(ctx, dir, r)
	}
}

// analyzeRun and analyzeG0b are analyzeG0a and g0b.Analyze, seams for
// tests.
var (
	analyzeRun = analyzeG0a
	analyzeG0b = g0b.Analyze
)

// calibrateRun is offline.Calibrate, a seam for tests.
var calibrateRun = offline.Calibrate

func suiteMain(args []string, stdout, stderr io.Writer) int {
	usage := func(err error) int {
		_, _ = fmt.Fprintf(stderr, "g0run suite: %v\n%s\n", err, suiteUsage)
		return 2
	}
	if len(args) == 0 || args[0] != "new" && args[0] != "capture" && args[0] != "analyze" {
		return usage(errors.New("no new, capture or analyze"))
	}
	f := flag.NewFlagSet("suite "+args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	env, oracleFile, root, dir := f.String("env", "", ""), f.String("oracle", "", ""), f.String("out-root", "", ""), f.String("dir", "", "")
	only, purpose := f.String("only", "", ""), f.String("purpose", "baseline", "")
	allow := f.Bool("allow-unapproved", false, "")
	nm := lab.DefaultNetem
	f.Int64Var(&nm.DelayMs, "netem-delay-ms", nm.DelayMs, "")
	f.Int64Var(&nm.JitterMs, "netem-jitter-ms", nm.JitterMs, "")
	// run.json's readers may hold numbers as doubles.
	seed := f.Uint64("seed", rand.Uint64N(1<<53), "")
	err := f.Parse(args[1:])
	switch {
	case err != nil:
	case f.NArg() > 0 && args[0] != "capture":
		err = fmt.Errorf("unexpected %q", f.Args())
	case args[0] != "new" && *dir == "":
		err = errors.New("no -dir")
	case *oracleFile == "":
		err = errors.New("no -oracle")
	case args[0] != "new":
	case *env != "g0a-podman" && *env != "g0a-docker" && *env != "g0b":
		err = fmt.Errorf("-env %q is not g0a-podman, g0a-docker or g0b", *env)
	case *purpose != "baseline" && *purpose != "calibration" && (*purpose != "check" && *purpose != "robustness" || *env != "g0b"):
		err = fmt.Errorf("-purpose %q is not baseline, calibration, or check or robustness of g0b", *purpose)
	case *allow == (*root != ""):
		err = errors.New("want one of -out-root and -allow-unapproved")
	case *purpose != "robustness" && nm != lab.DefaultNetem:
		err = errors.New("-netem-delay-ms and -netem-jitter-ms are for -purpose robustness")
	default:
		err = nm.Check()
	}
	if err != nil {
		return usage(err)
	}
	switch args[0] {
	case "analyze":
		err = analyze(*dir, *oracleFile, stdout)
	case "capture":
		err = capture(*dir, *oracleFile, f.Args(), stdout, stderr)
	default:
		items := baseline.Items(runjson.Environment(*env))
		switch *purpose {
		case "calibration":
			items = calibrationItems(items)
		case "robustness":
			items = slices.DeleteFunc(items, func(it baseline.Item) bool { return !robust(it) })
		}
		if *only != "" {
			if items, err = suite.Only(items, *only); err != nil {
				return usage(err)
			}
		}
		err = newSuite(stdout, runjson.Environment(*env), runjson.Purpose(*purpose), items, *oracleFile, *root, *allow, *seed, nm)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run suite %s: %v\n", args[0], err)
		return 1
	}
	return 0
}

func newSuite(stdout io.Writer, env runjson.Environment, purpose runjson.Purpose, items []baseline.Item, oracleFile, root string, allow bool, seed uint64, nm lab.Netem) error {
	sum, approved, err := suite.OracleSHA256(oracleFile, env, allow)
	if err != nil {
		return err
	}
	s := suite.Suite{ID: newRunID(), Environment: env, Purpose: purpose, Seed: seed, OracleSHA256: sum, Unapproved: !approved}
	switch {
	case purpose == "calibration":
		s.Runs = suite.Plan(items, 5, seed)
	case env == "g0b":
		s.Runs = suite.Groups(items, 3, seed)
	default:
		s.Runs = suite.Plan(items, 3, seed)
	}
	if env != "g0b" {
		s.LoadGate = new(loadGate)
	}
	if nm != lab.DefaultNetem {
		s.Netem = &nm
	}
	if !approved {
		root = suite.Scratch
	}
	dir, err := suite.New(root, s)
	// Two IDs of the same second are equal once in 65536 times.
	if errors.Is(err, fs.ErrExist) {
		s.ID = newRunID()
		dir, err = suite.New(root, s)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, dir)
	return err
}

func capture(dir, oracleFile string, flags []string, stdout, stderr io.Writer) error {
	s, err := suite.Load(dir)
	if err != nil {
		return err
	}
	if s.Environment == "g0b" {
		return errors.New("labctl suite captures a g0b suite")
	}
	sum, _, err := suite.OracleSHA256(oracleFile, s.Environment, s.Unapproved)
	if err != nil {
		return err
	}
	if sum != s.OracleSHA256 {
		return fmt.Errorf("%s has sha256 %s, but the suite's oracle has %s", oracleFile, sum, s.OracleSHA256)
	}
	// A signal stops the capture after the run it is in; that run tears
	// itself down.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c := captureRun(oracleFile, s.Purpose, flags, stdout, stderr)
	if s.LoadGate != nil {
		c = gated(*s.LoadGate, c)
	}
	return suite.Capture(ctx, dir, c)
}

// analyze analyzes the suite in dir, whose oracle oracleFile must be: a
// G0a baseline suite's runs with analyzeG0a, a g0b suite's with
// g0b.Analyze and a calibration suite's with measureCalibration.
func analyze(dir, oracleFile string, stdout io.Writer) error {
	s, err := suite.Load(dir)
	if err != nil {
		return err
	}
	load := oracle.LoadApproved
	if s.Unapproved {
		load = oracle.Load
	}
	p, sum, err := load(oracleFile)
	if err != nil {
		return err
	}
	if runjson.SHA256(sum) != s.OracleSHA256 {
		return fmt.Errorf("%s has sha256 %s, but the suite's oracle has %s", oracleFile, sum, s.OracleSHA256)
	}
	// Older G0a runs played g0a.DefaultTone whatever their oracle, and
	// run.json does not say which tone a run played.
	if t := g0a.OracleTone(p); s.Environment != "g0b" && t != g0a.DefaultTone {
		return fmt.Errorf("%s has tone %+v, but G0a runs play %+v", oracleFile, t, g0a.DefaultTone)
	}
	if s.Purpose == "calibration" {
		return measureCalibration(dir, s, p)
	}
	// run.json names the commit that analyzed a G0a run, which must then
	// be all there is to the analyzer.
	if s.Environment != "g0b" && !s.Unapproved {
		c, err := analyzerCommits()
		if err != nil {
			return err
		}
		if c.TestDirty {
			return fmt.Errorf("the analyzer's worktree at %s has uncommitted changes; analyze an approved suite from a clean one", c.Analyzer)
		}
	}
	judgeRun := func(run string) (baseline.RunResult, error) {
		r, err := readRunJSON(run)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return baseline.RunResult{}, err
		case len(r.NotStarted) == 0 && r.OracleSHA256 != s.OracleSHA256:
			return baseline.RunResult{}, fmt.Errorf("run %s ran with oracle %s, but the suite's oracle is %s", r.RunID, r.OracleSHA256, s.OracleSHA256)
		}
		if s.Environment == "g0b" {
			if err := checkNetem(run, s); err != nil {
				return baseline.RunResult{}, err
			}
			return analyzeG0b(run, p)
		}
		return analyzeRun(run, p, s.LoadGate)
	}
	if err := suite.Analyze(dir, judgeRun); err != nil {
		return err
	}
	b, err := p.Batch(string(s.Environment))
	if err != nil {
		return err
	}
	if err := checkT1(dir, b, stdout); err != nil || s.Purpose != "robustness" {
		return err
	}
	return robustnessSummary(dir, stdout)
}

// checkNetem fails when the run in directory run was put under another
// netem than suite s plans.
func checkNetem(run string, s suite.Suite) error {
	got, err := g0b.RunNetem(run)
	if err != nil || got == nil {
		return err
	}
	if want := cmp.Or(s.Netem, &lab.DefaultNetem); *got != *want {
		return fmt.Errorf("run %s ran under netem %+v, but the suite's is %+v", filepath.Base(run), *got, *want)
	}
	return nil
}

// robustnessFile sums up a robustness suite.
const robustnessFile = "robustness.txt"

// readRobustnessRun is readRunJSON for robustnessSummary; tests replace
// it.
var readRobustnessRun = readRunJSON

// robustnessSummary writes, once each run of the robustness suite in dir
// has its result, what the runs of each item came to, to robustnessFile,
// which SHA256SUMS lists, and to w: how many held the negative condition,
// or that the item cannot be evaluated when none did; how many were
// negative, injection-invalid, void, FAIL, not counted or none of these;
// the FAIL runs, which come first; and each run but those run again, with
// its outcome's reasons.
func robustnessSummary(dir string, w io.Writer) error {
	s, err := suite.Load(dir)
	if err != nil || slices.ContainsFunc(s.Runs, func(r suite.Run) bool { return r.Result == nil }) {
		return err
	}
	var b bytes.Buffer
	if n := s.Netem; n != nil {
		fmt.Fprintf(&b, "netem delay %d ms, jitter %d ms: not the design's series of %d and %d ms\n",
			n.DelayMs, n.JitterMs, lab.DefaultNetem.DelayMs, lab.DefaultNetem.JitterMs)
	}
	if n := cmp.Or(s.Netem, &lab.DefaultNetem); n.Stress() {
		fmt.Fprintf(&b, "stress run: jitter over %d ms, where a call invalid for its pre-injection placement is expected, not a failure\n",
			lab.StressJitterMs)
	}
	var items []string
	for _, r := range s.Runs {
		if it := r.CaseID + " " + string(r.Variant); !slices.Contains(items, it) {
			items = append(items, it)
		}
	}
	for _, it := range items {
		var runs bytes.Buffer
		var fails []string
		count := map[string]int{}
		n := 0
		for _, r := range s.Runs {
			if r.CaseID+" "+string(r.Variant) != it || r.Result.Decision == "rerun" {
				continue
			}
			run, err := readRobustnessRun(filepath.Join(dir, string(r.RunID)))
			if err != nil {
				return err
			}
			n++
			o := run.Outcome
			var class string
			var why []runjson.Reason
			switch {
			case o == nil:
				class = "not counted"
			case slices.ContainsFunc(run.Judgments, func(j runjson.Judgment) bool { return j.Result == "fail" }):
				class, why = "FAIL", o.Reasons
				fails = append(fails, string(r.RunID))
			case len(o.NotCounted) > 0:
				class, why = "not counted", o.NotCounted
			case !o.Holds:
				class, why = "none of these", o.Reasons
			default:
				class, why = string(o.Declared), o.DeclaredReasons
			}
			count[class]++
			fmt.Fprintf(&runs, "  %s %s", r.RunID, class)
			if len(why) > 0 {
				fmt.Fprintf(&runs, ": %q", why)
			}
			runs.WriteString("\n")
		}
		if held := count["negative"]; held == 0 {
			fmt.Fprintf(&b, "%s: cannot be evaluated, the negative condition held in none of %d runs\n", it, n)
		} else {
			fmt.Fprintf(&b, "%s: the negative condition held in %d of %d runs\n", it, held, n)
		}
		fmt.Fprintf(&b, "  negative %d, injection-invalid %d, void %d, FAIL %d, not counted %d, none of these %d\n",
			count["negative"], count["injection-invalid"], count["void"], count["FAIL"], count["not counted"], count["none of these"])
		if len(fails) > 0 {
			fmt.Fprintf(&b, "  FAIL in %s: look into these first\n", strings.Join(fails, ", "))
		}
		b.Write(runs.Bytes())
	}
	if err := suite.WriteSum(dir, robustnessFile, b.Bytes()); err != nil {
		return err
	}
	_, err = w.Write(b.Bytes())
	return err
}

// calibrationItems are the items of a round of a G0a calibration batch:
// M01 four times, and each M20 variant and T2 once.
func calibrationItems(items []baseline.Item) []baseline.Item {
	var out []baseline.Item
	for _, it := range items {
		switch it.CaseID {
		case "M01":
			out = append(out, it, it, it, it)
		case "M20", "T2":
			out = append(out, it)
		}
	}
	return out
}

// robust reports whether it is an item of a G0b robustness suite: the
// M20 variants that inject on the lab.
func robust(it baseline.Item) bool {
	return it.CaseID == "M20" && (it.Variant == "port-block" || it.Variant == "stop-relay")
}

// frameLossReruns is how many times a calibration item is run again for
// a UA's lost frames, a recorder overrun or a G0b block over its width
// limit before the runner counts as too noisy.
const frameLossReruns = 3

// notStarted records calibration run r in dir, which did not start, as
// left out of the batch, and returns its result: run again once for a
// cause in the environment, as a baseline run is, and otherwise left
// uncounted.
func notStarted(dir string, it baseline.Item, rj runjson.Run, r suite.Run) (suite.Result, error) {
	var why []string
	var done []runjson.RerunCategory
	for _, n := range rj.NotStarted {
		why = append(why, string(n))
	}
	for _, x := range r.Reruns {
		done = append(done, x.Category)
	}
	c := calib.Run{Environment: string(rj.Environment), Variant: calib.VariantOf(rj.CaseID, string(rj.Variant)), Reasons: why}
	if err := calib.WriteRun(dir, c); err != nil {
		return suite.Result{}, err
	}
	a := baseline.Next(it, baseline.RunResult{NotCounted: why}, done)
	res := suite.Result{Decision: "uncounted", Category: a.Category, Why: a.Why, Reasons: rj.NotStarted}
	if a.Decision == baseline.Rerun {
		res.Decision = "rerun"
	}
	return res, nil
}

// measureCalibration measures each run of the calibration suite s in
// dir with oracle p into the run's calib.json, against the host state of
// the suite's first run: a G0b run as the analyzer reads it, with no
// load gate.
func measureCalibration(dir string, s suite.Suite, p oracle.Params) error {
	if s.LoadGate == nil && s.Environment != "g0b" {
		return errors.New("the calibration suite has no loadGate")
	}
	var first *calib.HostState
	measure := func(run string, r suite.Run) (suite.Result, error) {
		it := baseline.Item{CaseID: r.CaseID, Variant: string(r.Variant)}
		// A run that did not start has no capture to measure.
		if rj, err := readRunJSON(run); err == nil && len(rj.NotStarted) > 0 {
			return notStarted(run, it, rj, r)
		}
		in := offline.Input{Dir: run, Oracle: p, Topology: itemTopology(it), Points: offline.G0aPoints}
		var gate calib.Gate
		if s.Environment == "g0b" {
			var err error
			if in, err = g0b.AnalysisInput(run, it, p); err != nil {
				return suite.Result{}, err
			}
		} else {
			gate = calib.Gate{Load1: s.LoadGate.Load1, Expired: r.LoadWait != nil && r.LoadWait.Expired}
		}
		c, h, err := calibrateRun(in, first, gate)
		if err != nil {
			return suite.Result{}, err
		}
		if first == nil {
			first = &h
		}
		res := suite.Result{Decision: "keep", Why: "included in the batch"}
		if !c.Included {
			res.Why = "left out of the batch"
		}
		for _, why := range c.Reasons {
			res.Reasons = append(res.Reasons, runjson.Reason(why))
		}
		// A run started over the load gate is run again, but not a rerun;
		// once a UA lost frames where nothing cut, a recorder overran or a
		// G0b block was over its width limit, up to frameLossReruns times,
		// whichever left the later runs out.
		has := func(rs []runjson.Reason, k judge.Key) bool {
			return slices.ContainsFunc(rs, func(s runjson.Reason) bool { return judge.KeyOf(string(s)) == k })
		}
		flawed := func(rs []runjson.Reason) bool {
			return has(rs, judge.ExecutionUAFrameLoss) || has(rs, judge.ExecutionRecorderOverrun) || has(rs, judge.LimitInjectionWidth)
		}
		over, lost := has(res.Reasons, judge.PreconditionHostLoad), flawed(res.Reasons)
		lossy := lost || slices.ContainsFunc(r.Reruns, func(x runjson.Rerun) bool { return flawed(x.Reasons) })
		if (over || lost) && (len(r.Reruns) == 0 || lossy && len(r.Reruns) < frameLossReruns) {
			res.Decision, res.Category = "rerun", "environment"
		}
		return res, nil
	}
	// An earlier analyze may have measured the first run already.
	if i := slices.IndexFunc(s.Runs, func(r suite.Run) bool { return r.RunID != "" }); i >= 0 && s.Runs[i].Result != nil {
		if _, err := measure(filepath.Join(dir, string(s.Runs[i].RunID)), s.Runs[i]); err != nil {
			return err
		}
	}
	return suite.Measure(dir, measure)
}

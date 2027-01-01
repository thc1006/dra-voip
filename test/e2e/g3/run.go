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
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/internal/proc/proctest"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/x04"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Case is a G3 case as a Runner runs it: its driver, a script in the
// repository that leaves a run's files in the directory it is given, on
// kind or on the lab, and its variants. HoldsRelay says that a run keeps
// a relay bound and not started on purpose, as StartDeadline checks, and
// Faults that it runs dra-voip-node's dravoip_faults build, which a kind
// driver builds itself and the lab installs from its stage; RelayFaults
// says the same of voip-relay's. Blocks is the blocks of each worker that
// the lab installs, one when 0. G2 says that the lab installs the G2 path
// for the run's seed, and Relays that it also starts g2path.sh's relay-1
// and relay-2; on that path BlocksOn, if set, names the one worker with
// blocks, and MediaPorts, if not 0, the media ports of each block. Lab,
// if set, holds the lab's fields of a case that differs on the lab.
type Case struct {
	ID                                          string
	Driver, LabDriver                           string
	Variants                                    []Variant
	HoldsRelay, Faults, RelayFaults, G2, Relays bool
	Blocks                                      int
	BlocksOn                                    string
	MediaPorts                                  int
	Lab                                         *Case
}

// OnLab is c as the lab runs it, with its lab driver.
func (c Case) OnLab() Case {
	if c.Lab != nil {
		c.Variants, c.HoldsRelay, c.Faults, c.Blocks = c.Lab.Variants, c.Lab.HoldsRelay, c.Lab.Faults, c.Lab.Blocks
		c.RelayFaults, c.G2, c.Relays = c.Lab.RelayFaults, c.Lab.G2, c.Lab.Relays
		c.BlocksOn, c.MediaPorts = c.Lab.BlocksOn, c.Lab.MediaPorts
	}
	c.Driver, c.Lab = c.LabDriver, nil
	return c
}

// Variant is a variant of a case and what its driver adds to the
// environment for it. Driver, if set, runs it in place of the case's
// driver, on kind and on the lab. Also names the cases whose text says
// "As" this one: each is judged by its own judge from the variant's run,
// into also/CASE of the attempt's directory. OracleCall names the call that
// the driver places with lib.sh's g2_call in a formal run, which G0's oracle
// then judges.
type Variant struct {
	Name       string
	Driver     string
	Env        []string
	Also       []string
	OracleCall string
	// Install adds hack/lab/g3.sh install options for this variant on
	// the lab.
	Install []string
}

// Runner runs attempts of G3 cases with the drivers of the repository
// Root at commit Head. Env is added to each driver's environment, and the
// run's purpose, series, attempt and seed as G3_PURPOSE, G3_SERIES,
// G3_ATTEMPT and G3_SEED. Setup,
// if set, readies the cluster before each driver for its run, which it
// may add to; the driver does not run when Setup fails. A canceled
// driver's process group gets TERM, and StopWait, 8 minutes when zero,
// to end before it is killed. Look, if set, runs after each
// driver and records in r what the run ran on. An error of Setup or Look
// voids the run. Files, if set, gives each driver its open files from fd
// 3 on, such as the lab lock. With StopFailed no variant runs after one
// that is not PASS, so that the cluster stays as that one left it. Also,
// if set, gets the summary of each case that a variant lists in Also.
type Runner struct {
	Root, Head string
	Env        []string
	StopWait   time.Duration
	Setup      func(ctx context.Context, r *g1.VariantRun, dir string) error
	Look       func(ctx context.Context, r *g1.VariantRun, dir string) error
	Files      func() []*os.File
	StopFailed bool
	Also       func(sum g1.Summary)
}

// Run runs attempt a of c in dir: the plan of a's variants, each one's run
// in dir/VARIANT, and the attempt's summary, and for each case that a
// variant lists in Also, its runs and summary in dir/also/CASE. An
// attempt that a summary would refuse is refused first. A variant whose
// run could not be written is named in the error, and missing in the
// summaries; one whose run for a case in Also could not, in that case's.
func (rn *Runner) Run(ctx context.Context, c Case, a g1.Attempt, seed uint64, dir string) (g1.Summary, error) {
	if err := a.Check(); err != nil {
		return g1.Summary{}, err
	}
	for _, v := range a.Variants {
		if !slices.ContainsFunc(c.Variants, func(cv Variant) bool { return cv.Name == v }) {
			return g1.Summary{}, fmt.Errorf("%s has no variant %q", c.ID, v)
		}
	}
	a, s, err := g1.WritePlan(dir, a, seed)
	if err != nil {
		return g1.Summary{}, err
	}
	var files []string
	var errs []error
	// The attempts of the cases in Also, and the runs they have.
	also, alsoFiles := map[string]g1.Attempt{}, map[string][]string{}
	stopped := false
	for _, v := range a.Variants {
		i := slices.IndexFunc(c.Variants, func(cv Variant) bool { return cv.Name == v })
		for _, x := range c.Variants[i].Also {
			ax, ok := also[x]
			if !ok {
				ax = a
				ax.CaseID, ax.Variants = x, nil
			}
			ax.Variants = append(ax.Variants, v)
			also[x] = ax
		}
		if stopped {
			continue
		}
		base, err := rn.variant(ctx, c, c.Variants[i], a.Start(v, s, rn.Head), filepath.Join(dir, v))
		stopped = rn.StopFailed && (err != nil || base.Verdict.Value != "PASS")
		if err != nil {
			errs = append(errs, fmt.Errorf("%s variant %q: %w", c.ID, v, err))
			continue
		}
		files = append(files, filepath.Join(v, "run.json"))
		for _, x := range c.Variants[i].Also {
			if err := judgeAlso(base, x, filepath.Join(dir, v), filepath.Join(dir, "also", x, v)); err != nil {
				errs = append(errs, fmt.Errorf("%s variant %q for %s: %w", c.ID, v, x, err))
				continue
			}
			alsoFiles[x] = append(alsoFiles[x], filepath.Join(v, "run.json"))
		}
	}
	sum, err := g1.WriteSummary(dir, a, files)
	errs = append(errs, err)
	for _, x := range slices.Sorted(maps.Keys(also)) {
		// None of x's variants may have run.
		out := filepath.Join(dir, "also", x)
		err := os.MkdirAll(out, 0o755)
		var ofX g1.Summary
		if err == nil {
			ofX, err = g1.WriteSummary(out, also[x], alsoFiles[x])
		}
		if err == nil && rn.Also != nil {
			rn.Also(ofX)
		}
		errs = append(errs, err)
	}
	return sum, errors.Join(errs...)
}

// variant runs v of c with the driver in dir, judges what it left and
// writes r there as run.json. It returns r as the runner made it, before
// c's judge, with the verdict of that judge.
func (rn *Runner) variant(ctx context.Context, c Case, v Variant, r g1.VariantRun, dir string) (g1.VariantRun, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return r, err
	}
	name := filepath.Join(dir, "driver.log")
	log, err := os.Create(name)
	if err != nil {
		return r, err
	}
	var setupErr error
	if rn.Setup != nil {
		setupErr = rn.Setup(ctx, &r, dir)
		r.Observations = append(r.Observations, held("g3-setup", "", setupErr))
	}
	if setupErr == nil {
		cmd := exec.CommandContext(ctx, filepath.Join(rn.Root, cmp.Or(v.Driver, c.Driver)), dir)
		cmd.Dir, cmd.Stdout, cmd.Stderr = rn.Root, log, log
		cmd.Env = slices.Concat(os.Environ(), rn.Env, v.Env, []string{"G3_PURPOSE=" + string(r.Purpose), fmt.Sprintf("G3_SERIES=%d", r.Series),
			fmt.Sprintf("G3_ATTEMPT=%d", r.Attempt), fmt.Sprintf("G3_SEED=%d", r.Seed.Value)})
		if rn.Files != nil {
			cmd.ExtraFiles = rn.Files()
		}
		// TERM runs a driver's own cleanup and reaches the step it runs.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.WaitDelay = cmp.Or(rn.StopWait, 8*time.Minute)
		var end time.Time
		cmd.Cancel = func() error {
			end = time.Now().Add(cmd.WaitDelay)
			return signalGroup(cmd.Process.Pid, syscall.SIGTERM)
		}
		err := cmd.Run()
		if !end.IsZero() {
			err = errors.Join(err, endGroup(cmd.Process.Pid, end))
		}
		r.Observations = append(r.Observations, held("g3-driver", "the driver ended: ", err, "driver-log"))
	}
	if err := log.Close(); err != nil {
		return r, err
	}
	b, err := os.ReadFile(name)
	if err == nil {
		err = r.Save(dir, "driver-log", "harness-log", "driver.log", b)
	}
	for _, f := range g0b.NetemFiles {
		if path := string(f.Path); exists(dir, path) {
			b, rerr := os.ReadFile(filepath.Join(dir, path))
			err = errors.Join(err, rerr, r.Save(dir, f.ID, f.Kind, path, b))
		}
	}
	if err != nil {
		return r, err
	}
	// A driver that failed may have left it cut.
	if b, err := os.ReadFile(filepath.Join(dir, "plan.json")); err == nil && json.Valid(b) {
		r.DriverPlan = b
	}
	if rn.Look != nil {
		r.Observations = append(r.Observations, held("g3-record", "", rn.Look(ctx, &r, dir)))
	}
	if r.G2 != nil {
		r.Observations = append(r.Observations, g1.KamailioGuards(guardsKind, r.G2))
	}
	if v.OracleCall != "" && (r.Purpose == "formal" || exists(dir, v.OracleCall, "run.json")) {
		r.Observations = append(r.Observations, placedCall("g3-oracle", dir, v.OracleCall, r.G2, nil))
	}
	base := r
	if err := r.JudgeFiles(c.ID, dir, dir, judgeOf(c.ID, r)); err != nil {
		return base, err
	}
	r.End = time.Now().UTC()
	base.End, base.Verdict = r.End, r.Verdict
	return base, r.Write(dir)
}

// signalGroup sends sig to the process group pgid of a driver. As a target
// of kill, 0 is the runner's own group and -1 every process.
func signalGroup(pgid int, sig syscall.Signal) error {
	if pgid <= 1 {
		return fmt.Errorf("%d is not a driver's process group", pgid)
	}
	return syscall.Kill(-pgid, sig)
}

// endGroup waits until the process group pgid has ended, and kills what is
// left of it at end. A call's g0run may outlive a canceled driver: it holds
// the lab lock until its captures are down.
func endGroup(pgid int, end time.Time) error {
	var killed error
	for ; ; time.Sleep(50 * time.Millisecond) {
		left, err := proctest.Running(pgid)
		if err != nil || len(left) == 0 {
			return errors.Join(killed, err)
		}
		if time.Now().Before(end) {
			continue
		}
		if killed != nil {
			return fmt.Errorf("%w, but still there: %q", killed, left)
		}
		killed = fmt.Errorf("killed after the canceled driver: %q", left)
		_ = signalGroup(pgid, syscall.SIGKILL)
		end = time.Now().Add(10 * time.Second)
	}
}

// placedCall is g1.PlacedCall; tests replace it, since it analyzes a call's
// captures.
var placedCall = g1.PlacedCall

// guardsKind is the observation of g2.cfg's guards over a run.
const guardsKind = "g3-kamailio-guards"

// judgeOf returns the judge of case id for r. A precondition that does not
// hold decides a run alone, so beside a guard that fails r it is named
// setup instead.
func judgeOf(id string, r g1.VariantRun) func(dir string) ([]g1.Observation, error) {
	judge := Judges[id]
	switch id {
	case "M05", "M06", "M08", "M09", "M09-MVP", "M13", "M14", "M19", "NG12", "NG13", "NG14", "NG15": // m05lab.sh runs M05, sipcaselab.sh the others
		judge = withNetem(id, r.Purpose == "formal", judge, "ua-a", "ua-b")
	case "M12", "X04": // x04lab.sh runs them
		uas, err := x04.CallUAs(string(r.Variant))
		if err != nil { // what the judge finds still fails the run
			return func(dir string) ([]g1.Observation, error) {
				obs, errJudge := judge(dir)
				if errJudge != nil {
					return obs, errJudge
				}
				return obs, err
			}
		}
		judge = withNetem(id, r.Purpose == "formal", judge, uas...)
	}
	if !slices.ContainsFunc(r.Observations, func(o g1.Observation) bool { return o.Kind == guardsKind && o.Result == "fail" }) {
		return judge
	}
	return func(dir string) ([]g1.Observation, error) {
		obs, err := judge(dir)
		for i, o := range obs {
			if k, ok := strings.CutSuffix(o.Kind, "-precondition"); ok && o.Result != "holds" {
				obs[i].Kind = k + "-setup"
			}
		}
		return obs, err
	}
}

// withNetem adds to what judge observes in a run of case id whether the
// calls of uas, as g0b.StartUANetem takes them, ran under the netem of the
// formal runs: always in a formal run, and in a check that has netem records.
func withNetem(id string, formal bool, judge func(dir string) ([]g1.Observation, error), uas ...string) func(dir string) ([]g1.Observation, error) {
	return func(dir string) ([]g1.Observation, error) {
		obs, err := judge(dir)
		if !formal && !exists(dir, "lab", "netem") {
			return obs, err
		}
		o := g1.Observation{Kind: strings.ToLower(id) + "-netem", Result: "holds"}
		if o.Reasons = netemChecks(dir, uas); len(o.Reasons) > 0 {
			o.Result = "void"
		}
		return append(obs, o), err
	}
}

// netemChecks is g0b.UANetemChecks; tests replace it.
var netemChecks = g0b.UANetemChecks

// judgeAlso judges r, the run of a variant in dir, for case x: its own
// run.json and verdict.json in out, with the files of dir.
func judgeAlso(r g1.VariantRun, x, dir, out string) error {
	r.CaseID, r.Observations = x, slices.Clone(r.Observations)
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	if err := r.JudgeFiles(x, dir, out, judgeOf(x, r)); err != nil {
		return err
	}
	return r.Write(out)
}

// held is the runner's observation kind, void when err, which its
// reason names after prefix: g3-setup, g3-driver (a driver that did not
// end with status 0 may have stopped before its run was whole) or
// g3-record.
func held(kind, prefix string, err error, evidence ...runjson.ID) g1.Observation {
	o := g1.Observation{Kind: kind, Result: "holds", Evidence: evidence}
	if err != nil {
		o.Result, o.Reasons = "void", []runjson.Reason{runjson.Reason("execution/" + kind + ": " + prefix + err.Error())}
	}
	return o
}

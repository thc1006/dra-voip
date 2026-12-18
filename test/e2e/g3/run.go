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
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Case is a G3 case as a Runner runs it: its driver, a script in the
// repository that leaves a run's files in the directory it is given, and
// its variants. HoldsRelay says that a run keeps a relay bound and not
// started on purpose, as StartDeadline checks.
type Case struct {
	ID         string
	Driver     string
	Variants   []Variant
	HoldsRelay bool
}

// Variant is a variant of a case and what its driver adds to the
// environment for it.
type Variant struct {
	Name string
	Env  []string
}

// Runner runs attempts of G3 cases with the drivers of the repository
// Root at commit Head. Env is added to each driver's environment. A
// canceled driver's process group gets TERM, and StopWait, 8 minutes when
// zero, to end before the driver is killed. Look, if set, runs after each
// driver and records in r what the run ran on; its error voids the run.
type Runner struct {
	Root, Head string
	Env        []string
	StopWait   time.Duration
	Look       func(ctx context.Context, r *g1.VariantRun, dir string) error
}

// Run runs attempt a of c in dir: the plan of a's variants, each one's run
// in dir/VARIANT, and the attempt's summary. An attempt that a summary
// would refuse is refused first. A variant whose run could not be written
// is named in the error, and missing in the summary.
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
	for _, v := range a.Variants {
		i := slices.IndexFunc(c.Variants, func(cv Variant) bool { return cv.Name == v })
		if err := rn.variant(ctx, c, c.Variants[i], a.Start(v, s, rn.Head), filepath.Join(dir, v)); err != nil {
			errs = append(errs, fmt.Errorf("%s variant %q: %w", c.ID, v, err))
			continue
		}
		files = append(files, filepath.Join(v, "run.json"))
	}
	sum, err := g1.WriteSummary(dir, a, files)
	return sum, errors.Join(append(errs, err)...)
}

// variant runs v of c with the driver in dir, judges what it left and
// writes r there as run.json.
func (rn *Runner) variant(ctx context.Context, c Case, v Variant, r g1.VariantRun, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	name := filepath.Join(dir, "driver.log")
	log, err := os.Create(name)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(rn.Root, c.Driver), dir)
	cmd.Dir, cmd.Stdout, cmd.Stderr = rn.Root, log, log
	cmd.Env = slices.Concat(os.Environ(), rn.Env, v.Env)
	// TERM runs a driver's own cleanup and reaches the step it runs.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = cmp.Or(rn.StopWait, 8*time.Minute)
	runErr := cmd.Run()
	if err := log.Close(); err != nil {
		return err
	}
	b, err := os.ReadFile(name)
	if err == nil {
		err = r.Save(dir, "driver-log", "harness-log", "driver.log", b)
	}
	if err != nil {
		return err
	}
	r.Observations = append(r.Observations, driven(runErr))
	if rn.Look != nil {
		r.Observations = append(r.Observations, recorded(rn.Look(ctx, &r, dir)))
	}
	if err := r.JudgeFiles(c.ID, dir, Judges[c.ID]); err != nil {
		return err
	}
	r.End = time.Now().UTC()
	return r.Write(dir)
}

// driven is the observation g3-driver: a driver that did not end with
// status 0 may have stopped before its run was whole.
func driven(err error) g1.Observation {
	o := g1.Observation{Kind: "g3-driver", Result: "holds", Evidence: []runjson.ID{"driver-log"}}
	if err != nil {
		o.Result, o.Reasons = "void", []runjson.Reason{runjson.Reason("execution/g3-driver: the driver ended: " + err.Error())}
	}
	return o
}

// recorded is the observation g3-record: what the run ran on was
// recorded.
func recorded(err error) g1.Observation {
	o := g1.Observation{Kind: "g3-record", Result: "holds"}
	if err != nil {
		o.Result, o.Reasons = "void", []runjson.Reason{runjson.Reason("execution/g3-record: " + err.Error())}
	}
	return o
}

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

// Command x04timing measures how long the steps of X04's handover take, in
// 20 runs of the variant main on the lab. Each run is a check by g3run with
// the netem of the formal runs. x04timing prints the runs' commands. With
// -execute it runs them, in the clone that holds the stage's commit, and
// reports after the last. A run that does not count ends the study without
// a report. So does an interrupt, after the run in hand, which a second
// interrupt stops. With -report it prints, as JSON, what the evidence directory
// DIR of a study says of each run, and the statistics of the intervals if
// every run has its times; else it exits 1.
//
// Usage: x04timing -evidence=DIR -stage=STAGE [-lab-state=DIR -runner=G3RUN -series=S -seed=SEED -execute]
//
//	x04timing -report=DIR
package main

import (
	"cmp"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

// runs is how many runs the timing data take.
const runs = 20

// config is a study as the flags give it. Run n, from 1, is attempt 1 of
// series+n-1 with the seed seed+n-1: a series has three attempts at most.
type config struct {
	evidence, stage, labState, runner string
	series                            int
	seed                              uint64
}

// runDir is the evidence directory of run n of the study in dir.
func runDir(dir string, n int) string { return filepath.Join(dir, fmt.Sprintf("run-%02d", n)) }

// args are the arguments of g3run for run n.
func (c config) args(n int) []string {
	return []string{"-env=lab", "-stage=" + c.stage, "-lab-state=" + c.labState, "-evidence=" + runDir(c.evidence, n),
		"-purpose=check", "-preflight", fmt.Sprintf("-series=%d", c.series+n-1), "-attempt=1", fmt.Sprintf("-seed=%d", c.seed+uint64(n-1)), "X04", "main"}
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("x04timing", flag.ContinueOnError)
	fs.SetOutput(stderr)
	home, _ := os.UserHomeDir()
	var c config
	fs.StringVar(&c.evidence, "evidence", "", "the evidence directory of the 20 runs, which must not exist")
	fs.StringVar(&c.stage, "stage", "", "the stage that g3run installs from")
	fs.StringVar(&c.labState, "lab-state", cmp.Or(os.Getenv("LAB_STATE"), filepath.Join(home, "dra-voip-lab")), "labctl's state directory")
	fs.StringVar(&c.runner, "runner", filepath.Join(home, "g3run"), "g3run, built from test/e2e/g3/cmd/run")
	fs.IntVar(&c.series, "series", 1, "the series of run 1")
	fs.Uint64Var(&c.seed, "seed", 1, "the seed of run 1")
	execute := fs.Bool("execute", false, "run the 20 runs on the lab of this host, each of which reverts it")
	report := fs.String("report", "", "the evidence directory to report on")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *report != "" && fs.NFlag() == 1 && fs.NArg() == 0 {
		if err := writeReport(stdout, *report); err != nil {
			_, _ = fmt.Fprintln(stderr, "x04timing:", err)
			return 1
		}
		return 0
	}
	if *report != "" || c.evidence == "" || c.stage == "" || c.series < 1 || c.seed < 1 || fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "usage: x04timing -evidence=DIR -stage=STAGE [-lab-state=DIR -runner=G3RUN -series=S -seed=SEED -execute]"+
			" | x04timing -report=DIR")
		return 2
	}
	for _, p := range []*string{&c.evidence, &c.stage, &c.labState, &c.runner} {
		abs, err := filepath.Abs(*p)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "x04timing:", err)
			return 1
		}
		*p = abs
	}
	if *execute {
		sigs := make(chan os.Signal, 2)
		signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
		defer signal.Stop(sigs)
		first, second := interrupts(sigs, stderr)
		err := c.execute(first, second, stderr)
		if err == nil {
			err = writeReport(stdout, c.evidence)
		}
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "x04timing:", err)
			return 1
		}
		return 0
	}
	for n := 1; n <= runs; n++ {
		if _, err := fmt.Fprintln(stdout, "X04_NETEM=1", c.runner, strings.Join(c.args(n), " ")); err != nil {
			_, _ = fmt.Fprintln(stderr, "x04timing:", err)
			return 1
		}
	}
	return 0
}

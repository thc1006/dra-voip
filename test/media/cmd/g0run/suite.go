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
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0a/cli"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/suite"
)

const suiteUsage = `usage: g0run suite new -env ENV -oracle FILE (-out-root DIR | -allow-unapproved) [-seed N] [-only LIST] [-purpose check]
       g0run suite capture -dir DIR -oracle FILE [-- VARIANT-FLAGS...]
       g0run suite analyze -dir DIR [-oracle FILE]

suite new plans a G0 baseline suite of environment ENV, g0a-podman,
g0a-docker or g0b, with oracle FILE: three rounds of every item, each in
an order shuffled by seed N, random by default. A g0b suite has every
item but M01, each item's three runs back to back, and with -purpose
check its runs are checks of the lab. It makes the suite's
directory under DIR, named by the suite ID, writes its suite.json and
prints the directory. FILE must be approved; with -allow-unapproved,
the suite goes under _output/scratch instead. With -only, the suite
runs only the items LIST names, comma-separated, each as CASE for all
its variants or as CASE/VARIANT.

suite capture runs, in order, each run of a G0a suite in DIR that is not
captured yet, as g0run variant -out-root DIR runs it with
VARIANT-FLAGS, and records its run ID in suite.json. FILE must be the
suite's oracle. A run that leaves no run directory stops the capture; a
later capture goes on from that run.

suite analyze analyzes each captured run of the suite in DIR, records
in suite.json what follows it, adds the reruns it needs for the next
capture, and lists the run's files in DIR/SHA256SUMS. labctl suite
captures the runs of a g0b suite, and suite analyze judges each with
the suite's oracle FILE and writes the judgments to its run.json. No
analyzer judges a G0a run yet, so each is recorded as not judged.

Exit status: 0 on success, 1 on an error, 2 for a usage error.`

// runVariant is g0run variant, a seam for tests.
var runVariant = cli.Run

// captureRun captures run r of a suite in dir with g0run variant.
func captureRun(oracleFile string, flags []string, stdout, stderr io.Writer) suite.Capturer {
	return func(_ context.Context, dir string, r suite.Run) (runjson.RunID, error) {
		args := []string{"variant", "-case", r.CaseID, "-variant", string(r.Variant), "-out-root", dir, "-oracle", oracleFile}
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

// analyzeRun is the analysis step of g0run suite analyze, a seam for
// tests. No analyzer judges a G0a run directory yet.
var analyzeRun suite.Analyzer = func(string) (baseline.RunResult, error) {
	why := judge.ExecutionNotJudged.Reason("no analyzer judges G0a runs yet")
	return baseline.RunResult{NotCounted: []string{why}}, nil
}

// analyzeG0b is g0b.Analyze, a seam for tests.
var analyzeG0b = g0b.Analyze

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
	// run.json's readers may hold numbers as doubles.
	seed := f.Uint64("seed", rand.Uint64N(1<<53), "")
	err := f.Parse(args[1:])
	switch {
	case err != nil:
	case f.NArg() > 0 && args[0] != "capture":
		err = fmt.Errorf("unexpected %q", f.Args())
	case args[0] != "new" && *dir == "":
		err = errors.New("no -dir")
	case args[0] == "capture" && *oracleFile == "":
		err = errors.New("no -oracle")
	case args[0] != "new":
	case *env != "g0a-podman" && *env != "g0a-docker" && *env != "g0b":
		err = fmt.Errorf("-env %q is not g0a-podman, g0a-docker or g0b", *env)
	case *purpose != "baseline" && (*purpose != "check" || *env != "g0b"):
		err = fmt.Errorf("-purpose %q is not baseline, or check of g0b", *purpose)
	case *oracleFile == "":
		err = errors.New("no -oracle")
	case *allow == (*root != ""):
		err = errors.New("want one of -out-root and -allow-unapproved")
	}
	if err != nil {
		return usage(err)
	}
	switch args[0] {
	case "analyze":
		err = analyze(*dir, *oracleFile)
	case "capture":
		err = capture(*dir, *oracleFile, f.Args(), stdout, stderr)
	default:
		items := baseline.Items(runjson.Environment(*env))
		if *env == "g0b" {
			items = slices.DeleteFunc(items, func(it baseline.Item) bool { return it.CaseID == "M01" })
		}
		if *only != "" {
			if items, err = suite.Only(items, *only); err != nil {
				return usage(err)
			}
		}
		err = newSuite(stdout, runjson.Environment(*env), runjson.Purpose(*purpose), items, *oracleFile, *root, *allow, *seed)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run suite %s: %v\n", args[0], err)
		return 1
	}
	return 0
}

func newSuite(stdout io.Writer, env runjson.Environment, purpose runjson.Purpose, items []baseline.Item, oracleFile, root string, allow bool, seed uint64) error {
	sum, approved, err := suite.OracleSHA256(oracleFile, allow)
	if err != nil {
		return err
	}
	s := suite.Suite{ID: g0a.NewRunID(), Environment: env, Purpose: purpose, Seed: seed, OracleSHA256: sum, Unapproved: !approved}
	s.Runs = suite.Plan(items, 3, seed)
	if env == "g0b" {
		s.Runs = suite.Groups(items, 3, seed)
	}
	if !approved {
		root = suite.Scratch
	}
	dir, err := suite.New(root, s)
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
	sum, _, err := suite.OracleSHA256(oracleFile, s.Unapproved)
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
	return suite.Capture(ctx, dir, captureRun(oracleFile, flags, stdout, stderr))
}

// analyze analyzes the suite in dir: a g0b suite's runs with g0b.Analyze
// and the suite's oracle, oracleFile.
func analyze(dir, oracleFile string) error {
	s, err := suite.Load(dir)
	if err != nil {
		return err
	}
	if s.Environment != "g0b" {
		return suite.Analyze(dir, analyzeRun)
	}
	if oracleFile == "" {
		return errors.New("a g0b suite needs -oracle")
	}
	p, sum, err := oracle.Load(oracleFile)
	if err != nil {
		return err
	}
	if runjson.SHA256(sum) != s.OracleSHA256 {
		return fmt.Errorf("%s has sha256 %s, but the suite's oracle has %s", oracleFile, sum, s.OracleSHA256)
	}
	return suite.Analyze(dir, func(run string) (baseline.RunResult, error) { return analyzeG0b(run, p) })
}

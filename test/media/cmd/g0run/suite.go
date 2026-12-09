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
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/suite"
)

const suiteUsage = `usage: g0run suite new -env ENV -oracle FILE (-out-root DIR | -allow-unapproved) [-seed N]
       g0run suite analyze -dir DIR

suite new plans a G0 baseline suite of environment ENV, g0a-podman or
g0a-docker, with oracle FILE: three rounds of every item, each in an
order shuffled by seed N, random by default. It makes the suite's
directory under DIR, named by the suite ID, writes its suite.json and
prints the directory. FILE must be approved; with -allow-unapproved,
the suite goes under _output/scratch instead.

suite analyze analyzes each captured run of the suite in DIR, records
in suite.json what follows it, adds the reruns it needs for the next
capture, and lists the run's files in DIR/SHA256SUMS. No analyzer
judges a run yet, so each run is recorded as not judged.

Exit status: 0 on success, 1 on an error, 2 for a usage error.`

// analyzeRun is the analysis step of g0run suite analyze, a seam for
// tests. No analyzer judges a G0a run directory yet.
var analyzeRun suite.Analyzer = func(string) (baseline.RunResult, error) {
	why := judge.ExecutionNotJudged.Reason("no analyzer judges G0a runs yet")
	return baseline.RunResult{NotCounted: []string{why}}, nil
}

func suiteMain(args []string, stdout, stderr io.Writer) int {
	usage := func(err error) int {
		_, _ = fmt.Fprintf(stderr, "g0run suite: %v\n%s\n", err, suiteUsage)
		return 2
	}
	if len(args) == 0 || args[0] != "new" && args[0] != "analyze" {
		return usage(errors.New("no new or analyze"))
	}
	f := flag.NewFlagSet("suite "+args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	env, oracleFile, root, dir := f.String("env", "", ""), f.String("oracle", "", ""), f.String("out-root", "", ""), f.String("dir", "", "")
	allow := f.Bool("allow-unapproved", false, "")
	// run.json's readers may hold numbers as doubles.
	seed := f.Uint64("seed", rand.Uint64N(1<<53), "")
	err := f.Parse(args[1:])
	switch {
	case err != nil:
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	case args[0] == "analyze" && *dir == "":
		err = errors.New("no -dir")
	case args[0] == "analyze":
	case *env != "g0a-podman" && *env != "g0a-docker":
		err = fmt.Errorf("-env %q is not g0a-podman or g0a-docker", *env)
	case *oracleFile == "":
		err = errors.New("no -oracle")
	case *allow == (*root != ""):
		err = errors.New("want one of -out-root and -allow-unapproved")
	}
	if err != nil {
		return usage(err)
	}
	if args[0] == "analyze" {
		err = suite.Analyze(*dir, analyzeRun)
	} else {
		err = newSuite(stdout, runjson.Environment(*env), *oracleFile, *root, *allow, *seed)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run suite %s: %v\n", args[0], err)
		return 1
	}
	return 0
}

func newSuite(stdout io.Writer, env runjson.Environment, oracleFile, root string, allow bool, seed uint64) error {
	sum, approved, err := suite.OracleSHA256(oracleFile, allow)
	if err != nil {
		return err
	}
	s := suite.Suite{ID: g0a.NewRunID(), Environment: env, Purpose: "baseline", Seed: seed, OracleSHA256: sum, Unapproved: !approved}
	s.Runs = suite.Plan(baseline.Items(env), 3, seed)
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

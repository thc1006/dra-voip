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

// Package cli is g0run, which runs the G0a media smoke call on rootless
// podman and measures the NG requests of a finished one. It is a package
// so that tests run the smoke as g0run does.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const usage = `usage: g0run m01 -out DIR [-duration 20s]
       g0run ng-sizes -dir DIR

m01 calls ua-b from ua-a through relay-1 for the duration, in whole seconds
from 5s to 30m, then writes the smoke checks to DIR/smoke.txt and stdout,
the first of them the run itself, and the run's record to DIR/run.json.
DIR must be missing or empty. Exit status: 0 when every check is ok, 1 when
the run or a check failed or run.json could not be written, 2 for a usage
error.

ng-sizes reads the capture of the finished G0a run in DIR and writes each NG
request Kamailio sent to a relay, with its size, to stdout as JSON. It starts
nothing. Exit status: 0 on success, 1 when the capture cannot be measured or
the output fails, 2 for a usage error.`

// runM01, analyze and evidence are seams for tests.
var runM01, analyze, evidence = g0a.RunM01, g0a.Analyze, g0a.Evidence

// Run runs g0run with args and returns its exit status.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "ng-sizes" {
		return ngSizes(args[1:], stdout, stderr)
	}
	warn := func(err error) { _, _ = fmt.Fprintf(stderr, "g0run: %v\n", err) }
	t := topology.G0a()
	c, dir, err := parse(args, t)
	if err != nil {
		warn(fmt.Errorf("%w\n%s", err, usage))
		return 2
	}
	if err := g0a.CheckMemory(); err != nil {
		warn(err)
		return 1
	}
	rt, err := containers.New()
	if err != nil {
		warn(err)
		return 1
	}
	// A signal cancels the run; RunM01 still tears it down.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runID := g0a.NewRunID()
	s, runErr := runM01(ctx, rt, g0a.DefaultTcpdump(), dir, runID, c)
	if runErr != nil {
		warn(fmt.Errorf("m01: %w", runErr))
	}
	// Only a directory this run claimed is analyzed; a failed run too, for
	// clues.
	if !g0a.Claimed(dir, runID) {
		return 1
	}
	checks := append([]g0a.Check{g0a.RunCheck(runErr, s)}, analyze(dir, t, c)...)
	r, recErr := evidence(g0a.EvidenceInput{Dir: dir, CaseID: "M01", Topology: t, Call: c, Session: s, Runtime: rt})
	var b bytes.Buffer
	_ = g0a.WriteReport(&b, checks) // a bytes.Buffer does not fail
	// smoke.txt first: a closed pipe on stdout kills g0run with SIGPIPE.
	fileErr := os.WriteFile(filepath.Join(dir, "smoke.txt"), b.Bytes(), 0o644)
	_, outErr := stdout.Write(b.Bytes())
	if recErr == nil {
		r.Smoke = g0a.SmokeChecks(checks)
		recErr = g0a.WriteRunJSON(dir, r)
	}
	if recErr != nil {
		recErr = fmt.Errorf("run.json: %w", recErr)
	}
	if err := errors.Join(fileErr, outErr, recErr); err != nil {
		warn(err)
		return 1
	}
	if slices.ContainsFunc(checks, func(c g0a.Check) bool { return c.Err != nil }) {
		return 1
	}
	// Analyze does not stop on a signal; a run interrupted after RunM01
	// returned does not pass either.
	if ctx.Err() != nil {
		warn(errors.New("interrupted"))
		return 1
	}
	return 0
}

func ngSizes(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("ng-sizes", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("dir", "", "")
	err := f.Parse(args)
	switch {
	case err != nil:
	case *dir == "":
		err = errors.New("no -dir")
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run: %v\n%s\n", err, usage)
		return 2
	}
	s, err := g0a.MeasureNGSizes(*dir, topology.G0a())
	if err == nil {
		err = json.NewEncoder(stdout).Encode(s)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run ng-sizes: %v\n", err)
		return 1
	}
	return 0
}

func parse(args []string, t topology.Topology) (g0a.Call, string, error) {
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b"}
	if len(args) == 0 || args[0] != "m01" {
		return c, "", errors.New("no m01 or ng-sizes")
	}
	f := flag.NewFlagSet("m01", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("out", "", "")
	f.DurationVar(&c.Duration, "duration", 20*time.Second, "")
	if err := f.Parse(args[1:]); err != nil {
		return c, "", err
	}
	switch {
	case *dir == "":
		return c, "", errors.New("no -out")
	case f.NArg() > 0:
		return c, "", fmt.Errorf("unexpected %q", f.Args())
	}
	if _, err := g0a.CallerArgs(t, c); err != nil {
		return c, "", err
	}
	entries, err := os.ReadDir(*dir)
	if err == nil && len(entries) > 0 {
		err = fmt.Errorf("%s is not empty", *dir)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return c, "", err
	}
	return c, *dir, nil
}

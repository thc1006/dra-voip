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
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0a/cli"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// vadRun is a seam for tests.
var vadRun = g0a.RunVAD

const vadUsage = `usage: g0run vad -out-root DIR [-duration 2m] [-talk 2s]

vad runs the call of g0run m01 with the UAs' VAD on and their play files
silent after the talk time, in a new directory named by the run ID under
DIR, printed first on stdout. It holds the run lock as m01 does, and
writes no checks and no run.json. Exit status: 0 when the run ended
without an error and its capture is whole, as send-gaps checks it, 1
otherwise, 2 for a usage error.`

func vadMain(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("vad", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("out-root", "", "")
	d := f.Duration("duration", 2*time.Minute, "")
	talk := f.Duration("talk", 2*time.Second, "")
	err := f.Parse(args)
	switch {
	case err != nil:
	case *root == "":
		err = errors.New("no -out-root")
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run vad: %v\n%s\n", err, vadUsage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	warn := func(err error) { _, _ = fmt.Fprintf(stderr, "g0run vad: %v\n", err) }
	rt, err := containers.New()
	if err != nil {
		warn(err)
		return 1
	}
	lock, err := cli.LockRuns(ctx, "vad", cli.LockWait, warn)
	if err != nil {
		warn(err)
		return 1
	}
	defer func() { _ = lock.Close() }()
	runID := lab.NewRunID()
	dir := filepath.Join(*root, runID)
	if _, err := fmt.Fprintln(stdout, dir); err != nil {
		warn(err)
		return 1
	}
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: *d}
	_, err = vadRun(ctx, rt, g0a.TcpdumpFor(rt), topology.G0a(), dir, runID, c, *talk)
	if err == nil {
		// send-gaps reads the capture later; a lossy one fails here.
		_, err = g0a.ReadBridgeCapture(dir)
	}
	if err != nil {
		warn(err)
		return 1
	}
	return 0
}

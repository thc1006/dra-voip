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

// Command labcap captures the lab's media bridge and each VM's tap on the
// lab host, as a G0b run does, for a driver that places its own calls.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/lab"
)

const usage = `usage: labcap -state LAB_STATE -out DIR

labcap starts a tcpdump on the lab's media bridge and on each VM's tap,
through the root allowlist of LAB_STATE, and writes G0b's capture files
into DIR/capture. Once every capture listens it creates DIR/capture/ready.
On SIGTERM, SIGINT or SIGHUP it stops the captures and writes their
records.
Exit status: 0 when every capture stopped and its record was written, 1
otherwise, 2 for a usage error.`

func main() { os.Exit(mainWith(labCapture)) }

// mainWith runs labcap with capt until SIGTERM, SIGINT or SIGHUP; a lost
// ssh session sends SIGHUP.
func mainWith(capt func(ctx context.Context, state, out string) error) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	return run(ctx, os.Args[1:], os.Stderr, capt)
}

// run calls capt with the flags' values. Only main passes labCapture, so
// tests never reach sudo or tcpdump.
func run(ctx context.Context, args []string, stderr io.Writer, capt func(ctx context.Context, state, out string) error) int {
	fs := flag.NewFlagSet("labcap", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	state := fs.String("state", "", "")
	out := fs.String("out", "", "")
	if fs.Parse(args) != nil || fs.NArg() > 0 || *state == "" || *out == "" {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	if err := capt(ctx, *state, *out); err != nil {
		_, _ = fmt.Fprintf(stderr, "labcap: %v\n", err)
		return 1
	}
	return 0
}

// labCapture captures the lab of the state directory state into out.
func labCapture(ctx context.Context, state, out string) error {
	e := lab.LocalExec()
	host := func(ctx context.Context, argv ...string) ([]byte, error) {
		stdout, _, err := e(ctx, argv, nil)
		return stdout, err
	}
	return capture(ctx, g0b.HostTcpdump(state), host, lab.G0b(), out)
}

// capture runs l's captures into dir/capture, marked ready by the file
// dir/capture/ready once all listen, until ctx ends.
func capture(ctx context.Context, td g0a.Tcpdump, host func(context.Context, ...string) ([]byte, error), l lab.Lab, dir string) error {
	ready := filepath.Join(dir, "capture", "ready")
	if err := os.MkdirAll(filepath.Dir(ready), 0o755); err != nil {
		return err
	}
	// A ready file left by an earlier run must not mark this one.
	if err := os.Remove(ready); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	cs, err := g0b.StartCaptures(ctx, td, host, l, dir)
	if err != nil {
		return err
	}
	err = os.WriteFile(ready, nil, 0o644)
	if err == nil {
		<-ctx.Done()
	}
	// The stop reads the bridge's statistics after ctx has ended.
	_, serr := cs.Stop(context.WithoutCancel(ctx))
	return errors.Join(err, serr)
}

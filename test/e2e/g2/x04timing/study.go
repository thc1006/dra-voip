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
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// launch runs g3run for run n until it ends and returns its receipt, still
// without the study.
func (c config) launch(ctx context.Context, n int) receipt {
	err := c.start(ctx, n)
	files, errFiles := hashes(runDir(c.evidence, n))
	rec := receipt{Files: files}
	if err := errors.Join(err, errFiles); err != nil {
		rec.Error = err.Error()
	}
	return rec
}

// start runs g3run for run n in a new directory. A canceled ctx sends it a
// TERM: past its first preflight, g3run then reverts the lab, or stops its
// last revert if it was at that.
func (c config) start(ctx context.Context, n int) error {
	dir := runDir(c.evidence, n)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(dir, "runner.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, c.runner, c.args(n)...)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, "X04_") }), "X04_NETEM=1")
	// A ^C in the terminal must not reach it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	return errors.Join(cmd.Run(), log.Close())
}

// interrupts returns a context that the first signal of sigs cancels, and
// one that the second does.
func interrupts(sigs <-chan os.Signal, stderr io.Writer) (first, second context.Context) {
	first, cancelFirst := context.WithCancel(context.Background())
	second, cancelSecond := context.WithCancel(context.Background())
	go func() {
		<-sigs
		_, _ = fmt.Fprintln(stderr, "x04timing: the study ends after this run; a second interrupt stops the run, and with it a last revert")
		cancelFirst()
		<-sigs
		cancelSecond()
	}()
	return first, second
}

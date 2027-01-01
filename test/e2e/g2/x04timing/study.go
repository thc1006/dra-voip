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
	"cmp"
	"context"
	"crypto/rand"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/labctl"
)

// Tests replace both, as they have no modules and no runner built by Go.
var (
	missingModules = g0a.MissingModules
	readBuild      = buildinfo.ReadFile
)

// identify returns the study that c would run now, without an ID. It refuses a checkout
// with changes and a runner not built from its commit; g3run -preflight
// checks the stage and the host.
func (c config) identify() (study, error) {
	s := study{Series: c.series, Seed: c.seed}
	var err error
	if s.Commit, err = g1.CleanHead("."); err != nil {
		return s, err
	}
	info, err := readBuild(c.runner)
	if err != nil {
		return s, err
	}
	for _, want := range []debug.BuildSetting{{Key: "vcs.revision", Value: s.Commit}, {Key: "vcs.modified", Value: "false"}} {
		if !slices.Contains(info.Settings, want) {
			return s, fmt.Errorf("%s was not built with %s=%s", c.runner, want.Key, want.Value)
		}
	}
	b, err := os.ReadFile(filepath.Join(c.labState, "current"))
	if err != nil {
		return s, err
	}
	s.LabBuild = strings.TrimSpace(string(b))
	if s.StageSHA256, _, err = g0a.HashFile(filepath.Join(c.stage, "SHA256SUMS")); err != nil {
		return s, err
	}
	s.RunnerSHA256, _, err = g0a.HashFile(c.runner)
	return s, err
}

// unchanged returns an error unless c would still run s.
func (c config) unchanged(s study) error {
	now, err := c.identify()
	if err != nil {
		return err
	}
	if now.ID = s.ID; now != s {
		return fmt.Errorf("the study is now %+v, not %+v", now, s)
	}
	return nil
}

// execute runs the study, and stops at the first run that does not count:
// no other run takes its place. Once stop is canceled it starts no other
// run, and once term is it stops the one in hand.
func (c config) execute(stop, term context.Context, stderr io.Writer) error {
	s, err := c.identify()
	if err != nil {
		return err
	}
	if why, err := missingModules(g0b.NetemModules...); err != nil {
		return err
	} else if why != "" {
		return errors.New(string(why))
	}
	if err := os.Mkdir(c.evidence, 0o700); err != nil {
		return err
	}
	s.ID = rand.Text()
	if err := create(filepath.Join(c.evidence, "study.json"), s); err != nil {
		return err
	}
	for n := 1; n <= runs; n++ {
		if stop.Err() != nil {
			return fmt.Errorf("interrupted before run %d", n)
		}
		_, _ = fmt.Fprintf(stderr, "run %d of %d\n", n, runs)
		rec := c.launch(term, n)
		rec.Study = s.ID
		if err := c.unchanged(s); err != nil {
			rec.Error = cmp.Or(rec.Error, err.Error())
		}
		if err := create(runDir(c.evidence, n)+".json", rec); err != nil {
			return err
		}
		if r := s.read(c.evidence, n); r.Excluded != "" {
			return fmt.Errorf("run %d: %s", n, r.Excluded)
		}
	}
	return nil
}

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

// create writes v as JSON to the file name, which must not exist.
func create(name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return labctl.CreateFile(name, append(b, '\n'))
}

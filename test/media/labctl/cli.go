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

package labctl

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
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// dirty and describe are set by make lab-tools with -ldflags -X, as
// commit is.
var dirty, describe = "unknown", "unknown"

const usage = `usage: labctl SUBCOMMAND [-state DIR] [-evidence DIR] [-uri qemu:///system] [-vm-user USER]

subcommands:
  version   print the commit labctl was built from
  up        build the lab [-base-image FILE]
  down      tear the lab down [-build ID]
  snapshot  take the base snapshot of the current build
  revert    revert the current build to its base snapshot
  job       start, status, wait or cancel a subcommand or g0run as a job
            that outlives the ssh session: labctl job start -state DIR --
            g0run lab m01 ...
  check and rebuild are not in this version.

Exit status: 0 on success, 1 on failure, 2 for a usage error.`

// flags are the options every subcommand takes.
type flags struct {
	state, evidence, uri, vmUser, build, baseImage string
}

func parseFlags(name string, args []string) (flags, error) {
	home, _ := os.UserHomeDir()
	var f flags
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&f.state, "state", filepath.Join(home, "dra-voip-lab"), "")
	fs.StringVar(&f.evidence, "evidence", filepath.Join(home, "dra-voip-evidence"), "")
	fs.StringVar(&f.uri, "uri", SystemURI, "")
	fs.StringVar(&f.vmUser, "vm-user", "dravoip", "")
	if name == "down" {
		fs.StringVar(&f.build, "build", "", "")
	}
	if name == "up" {
		fs.StringVar(&f.baseImage, "base-image", "", "")
	}
	if err := fs.Parse(args); err != nil {
		return f, err
	}
	switch {
	case fs.NArg() > 0:
		return f, fmt.Errorf("unexpected %q", fs.Args())
	case f.uri != SystemURI:
		return f, fmt.Errorf("-uri %q: only %s", f.uri, SystemURI)
	}
	// The ssh key under it must be an absolute path, as must the base
	// image.
	var err error
	if f.state, err = filepath.Abs(f.state); err == nil && f.baseImage != "" {
		f.baseImage, err = filepath.Abs(f.baseImage)
	}
	return f, err
}

// stateDir makes the state directory 0700 if it is missing and refuses
// one others may enter.
func stateDir(dir string) error {
	err := os.Mkdir(dir, 0o700)
	if err == nil || !errors.Is(err, fs.ErrExist) {
		return err
	}
	fi, err := os.Stat(dir)
	if err == nil && fi.Mode().Perm()&0o077 != 0 {
		err = fmt.Errorf("state directory %s is %v, wider than 0700", dir, fi.Mode().Perm())
	}
	return err
}

// Main runs labctl with args and returns its exit status.
func Main(args []string, stdout, stderr io.Writer) int {
	syscall.Umask(0o077)
	fail := func(code int, err error) int {
		_, _ = fmt.Fprintf(stderr, "labctl: %v\n", err)
		if code == 2 {
			_, _ = fmt.Fprintln(stderr, usage)
		}
		return code
	}
	if len(args) == 0 {
		return fail(2, errors.New("no subcommand"))
	}
	cmd, args := args[0], args[1:]
	switch cmd {
	case "version":
		c := commit
		if c == "" {
			c = "unknown"
		}
		_, _ = fmt.Fprintf(stdout, "commit %s\ndirty %s\ndescribe %s\n", c, dirty, describe)
		return 0
	case "job":
		return jobMain(args, stdout, stderr)
	case "up", "down", "snapshot", "revert":
	default:
		return fail(2, fmt.Errorf("unknown subcommand %q", cmd))
	}
	f, err := parseFlags(cmd, args)
	if err != nil {
		return fail(2, err)
	}
	if err := stateDir(f.state); err != nil {
		return fail(1, err)
	}
	lock, err := Lock(cmd, f.state)
	if err != nil {
		return fail(1, err)
	}
	defer func() { _ = lock.Close() }()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if err := run(ctx, cmd, newEnv(f, stderr), f); err != nil {
		return fail(1, err)
	}
	return 0
}

// newEnv is the lab on this host; tests replace it.
var newEnv = func(f flags, log io.Writer) Env {
	e := Env{Exec: lab.LocalExec(), Start: lab.LocalStarter(), Now: time.Now, Lab: lab.G0b(),
		StateDir: f.state, EvidenceDir: f.evidence, URI: f.uri, Log: log,
		Sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		}}
	if s, err := LoadState(f.state); err == nil && s.Current != nil {
		ssh := filepath.Join(buildDir(f.state, s.Current.StateFile.BuildID), "ssh")
		e.SSH = lab.SSH{User: f.vmUser, Key: filepath.Join(ssh, "id_ed25519"), KnownHosts: filepath.Join(ssh, "known_hosts")}
	}
	return e
}

// run runs a subcommand that changes the lab, with the lock held.
func run(ctx context.Context, cmd string, e Env, f flags) error {
	switch cmd {
	case "up":
		_, err := Up(ctx, e, UpOptions{BaseImage: f.baseImage, VMUser: f.vmUser})
		return err
	case "down":
		_, err := Down(ctx, e, DownOptions{Build: f.build})
		return err
	}
	s, err := LoadState(f.state)
	switch {
	case err != nil:
		return err
	case s.Current == nil:
		return errors.New("no current lab build")
	case cmd == "snapshot":
		return Snapshot(ctx, e, s.Current.StateFile.BuildID, lab.SnapshotName)
	}
	return Revert(ctx, e, s.Current.StateFile.BuildID, lab.SnapshotName)
}

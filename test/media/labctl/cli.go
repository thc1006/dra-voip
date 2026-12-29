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
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// dirty and describe are set by make lab-tools with -ldflags -X, as
// commit is.
var dirty, describe = "unknown", "unknown"

const usage = `usage: labctl SUBCOMMAND [-state DIR] [-evidence DIR] [-uri qemu:///system] [-vm-user USER]

subcommands:
  version   print the commit labctl was built from
  up        build the lab [-base-image FILE] [-disk-cache unsafe]
  down      tear the lab down [-build ID]
  check     run the build checks again on the current build's lab
  snapshot  take the base snapshot of the current build
  revert    revert the current build to its base snapshot
  rebuild   tear the running lab down and build it again with its base
            snapshot, -times N in a row [-base-image FILE]
            [-disk-cache unsafe] [-m01
            [-duration 20s] [-g0run FILE]]: with -m01 each cycle ends
            with g0run lab m01 on the new lab; records go to
            EVIDENCE/G0/lab-build/rebuild-<buildID>.json
  job       start, status, wait or cancel a subcommand or g0run as a job
            that outlives the ssh session: labctl job start -state DIR --
            g0run lab m01 ...
  suite     run the G0b suite in -dir DIR, made by g0run suite new, with
            its oracle -oracle FILE [-g0run FILE]: g0run lab variant runs
            each run on the current build's lab, under the netem that
            suite.json records if any, and g0run suite analyze judges
            it; the lab is reverted before each item's group,
            after a run not kept and when it is marked to revert
  worker-snapshot  take snapshot -name N of worker -vm V of the current
            build: of its disk after a shutdown, or with -memory while it
            runs
  worker-revert  revert worker -vm V to its snapshot -name N
  worker-snapshot-delete  delete snapshot -name N of worker -vm V
  etcd-snapshot  save cp's etcd as snapshot -name N
  etcd-restore  restore cp's etcd from snapshot -name N. Both take -lock-fd
            N and print the step as JSON: name, op, the times around it and
            what etcdutl says of the snapshot
  create-worker-c  make worker-c of the current build from the base image
            [-base-image FILE] and wait for its first boot
  join-worker-c  join worker-c to the cluster as node -node NAME
  remove-worker-c  remove worker-c and its files; revert does too
            The worker commands refuse cp and the UAs and print the step
            as JSON: vm, name, op, the snapshot's state and the times
            around its virsh call. They and the worker-c commands take the
            lab lock, or with -lock-fd N the one their parent holds on fd N
  ua-nat-up    put ua-a's network namespace on ua-1 behind a NAT that
            keeps its port
  ua-nat-down  remove that NAT; revert does too
            The ua-nat commands take the lab lock, or with -lock-fd N the
            one their parent holds on fd N

Exit status: 0 on success, 1 on failure, 2 for a usage error.`

// flags are the options of the subcommands.
type flags struct {
	state, evidence, uri, vmUser, build, baseImage, g0run string
	diskCache                                             string
	dir, oracle, vm, name, node                           string
	times, lockFD                                         int
	m01, memory                                           bool
	duration                                              time.Duration
}

func parseFlags(name string, args []string) (flags, error) {
	home, _ := os.UserHomeDir()
	f := flags{lockFD: -1}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&f.state, "state", filepath.Join(home, "dra-voip-lab"), "")
	fs.StringVar(&f.evidence, "evidence", filepath.Join(home, "dra-voip-evidence"), "")
	fs.StringVar(&f.uri, "uri", SystemURI, "")
	fs.StringVar(&f.vmUser, "vm-user", "dravoip", "")
	if name == "down" {
		fs.StringVar(&f.build, "build", "", "")
	}
	if name == "up" || name == "rebuild" || name == "create-worker-c" {
		fs.StringVar(&f.baseImage, "base-image", "", "")
	}
	if name == "up" || name == "rebuild" {
		fs.StringVar(&f.diskCache, "disk-cache", "", "")
	}
	if name == "rebuild" {
		fs.IntVar(&f.times, "times", 1, "")
		fs.BoolVar(&f.m01, "m01", false, "")
		fs.DurationVar(&f.duration, "duration", 20*time.Second, "")
	}
	if name == "rebuild" || name == "suite" {
		fs.StringVar(&f.g0run, "g0run", "", "")
	}
	if name == "suite" {
		fs.StringVar(&f.dir, "dir", "", "")
		fs.StringVar(&f.oracle, "oracle", "", "")
	}
	if strings.HasPrefix(name, "worker-") {
		fs.StringVar(&f.vm, "vm", "", "")
	}
	if strings.HasPrefix(name, "worker-") || strings.HasPrefix(name, "etcd-") {
		fs.StringVar(&f.name, "name", "", "")
		fs.IntVar(&f.lockFD, "lock-fd", -1, "")
	}
	if name == "worker-snapshot" {
		fs.BoolVar(&f.memory, "memory", false, "")
	}
	if strings.HasSuffix(name, "-worker-c") || strings.HasPrefix(name, "ua-nat-") {
		fs.IntVar(&f.lockFD, "lock-fd", -1, "")
	}
	if name == "join-worker-c" {
		fs.StringVar(&f.node, "node", "", "")
	}
	if err := fs.Parse(args); err != nil {
		return f, err
	}
	switch {
	case fs.NArg() > 0:
		return f, fmt.Errorf("unexpected %q", fs.Args())
	case f.uri != SystemURI:
		return f, fmt.Errorf("-uri %q: only %s", f.uri, SystemURI)
	case f.diskCache != "" && f.diskCache != lab.DiskCacheUnsafe:
		return f, fmt.Errorf("-disk-cache %q: only %s", f.diskCache, lab.DiskCacheUnsafe)
	case name == "rebuild" && f.times < 1:
		return f, fmt.Errorf("-times %d: at least 1", f.times)
	case name == "suite" && (f.dir == "" || f.oracle == ""):
		return f, errors.New("suite needs -dir and -oracle")
	case strings.HasPrefix(name, "worker-") && (f.vm == "" || f.name == ""):
		return f, fmt.Errorf("%s needs -vm and -name", name)
	case strings.HasPrefix(name, "etcd-") && f.name == "":
		return f, fmt.Errorf("%s needs -name", name)
	case name == "join-worker-c" && f.node == "":
		return f, errors.New("join-worker-c needs -node")
	}
	// The ssh key under it must be an absolute path, as must the base
	// image.
	var err error
	if f.state, err = filepath.Abs(f.state); err == nil && f.baseImage != "" {
		f.baseImage, err = filepath.Abs(f.baseImage)
	}
	if err == nil && f.g0run != "" {
		f.g0run, err = filepath.Abs(f.g0run)
	}
	if err == nil && name == "suite" {
		if f.dir, err = filepath.Abs(f.dir); err == nil {
			f.oracle, err = filepath.Abs(f.oracle)
		}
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
	case "up", "down", "check", "snapshot", "revert", "rebuild", "suite", "worker-snapshot", "worker-revert", "worker-snapshot-delete",
		"etcd-snapshot", "etcd-restore", "create-worker-c", "join-worker-c", "remove-worker-c", "ua-nat-up", "ua-nat-down":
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
	var lock *os.File
	if f.lockFD >= 0 {
		lock, err = InheritedLock(f.lockFD)
	} else {
		lock, err = Lock(cmd, f.state)
	}
	if err != nil {
		return fail(1, err)
	}
	defer func() { _ = lock.Close() }()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if err := run(ctx, cmd, newEnv(f, stderr), f, lock, stdout); err != nil {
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

// run runs a subcommand that changes or probes the lab, with lock held.
func run(ctx context.Context, cmd string, e Env, f flags, lock *os.File, stdout io.Writer) error {
	switch cmd {
	case "check":
		return CheckLab(ctx, e, stdout)
	case "up":
		_, err := Up(ctx, e, UpOptions{BaseImage: f.baseImage, VMUser: f.vmUser, DiskCache: f.diskCache})
		return err
	case "rebuild":
		o := RebuildOptions{Up: UpOptions{BaseImage: f.baseImage, VMUser: f.vmUser, DiskCache: f.diskCache, Snapshot: true}, Times: f.times,
			M01: f.m01, G0run: f.g0run, Duration: f.duration, Lock: lock}
		var err error
		if o.G0run == "" {
			o.G0run, err = besideLabctl("g0run")
		}
		if err == nil && o.M01 {
			_, err = exec.LookPath(o.G0run)
		}
		if err != nil {
			return fmt.Errorf("no g0run to run: %w", err)
		}
		_, err = Rebuild(ctx, e, o)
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
	case strings.HasPrefix(cmd, "worker-"):
		var st WorkerStep
		switch cmd {
		case "worker-snapshot":
			st, err = WorkerSnapshot(ctx, e, s.Current.StateFile.BuildID, f.vm, f.name, f.memory)
		case "worker-revert":
			st, err = WorkerRevert(ctx, e, s.Current.StateFile.BuildID, f.vm, f.name)
		default:
			st, err = DeleteWorkerSnapshot(ctx, e, s.Current.StateFile.BuildID, f.vm, f.name)
		}
		// A failed step prints its times too, when it got to virsh.
		if !st.Started.IsZero() {
			b, _ := json.Marshal(st)
			_, _ = fmt.Fprintf(stdout, "%s\n", b)
		}
		return err
	case strings.HasPrefix(cmd, "etcd-"):
		st, err := Etcd(ctx, e, s.Current.StateFile.BuildID, strings.TrimPrefix(cmd, "etcd-"), f.name)
		if !st.Started.IsZero() {
			b, _ := json.Marshal(st)
			_, _ = fmt.Fprintf(stdout, "%s\n", b)
		}
		return err
	case cmd == "create-worker-c":
		return CreateWorkerC(ctx, e, UpOptions{BaseImage: f.baseImage, VMUser: f.vmUser})
	case cmd == "join-worker-c":
		return JoinWorkerC(ctx, e, f.node)
	case cmd == "remove-worker-c":
		return RemoveWorkerC(ctx, e, s.Current.StateFile.BuildID)
	case cmd == "ua-nat-up":
		n, ua, err := nat.Behind(topology.G0b(), "ua-a", nat.Preserve)
		if err != nil {
			return err
		}
		return UANatUp(ctx, e, n, ua.IP)
	case cmd == "ua-nat-down":
		return UANatDown(ctx, e)
	case cmd == "suite":
		o := SuiteOptions{Dir: f.dir, Oracle: f.oracle, G0run: f.g0run, Lock: lock}
		if o.G0run == "" {
			o.G0run, err = besideLabctl("g0run")
		}
		if err != nil {
			return fmt.Errorf("no g0run to run: %w", err)
		}
		return RunSuite(ctx, e, s.Current.StateFile.BuildID, o)
	}
	return Revert(ctx, e, s.Current.StateFile.BuildID, lab.SnapshotName)
}

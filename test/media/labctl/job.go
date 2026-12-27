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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// JobRecord is jobs/<jobID>/job.json: what a job runs and its supervisor,
// by pid and start time in clock ticks, so that a reused pid is not
// taken for it.
type JobRecord struct {
	Schema     int       `json:"schema"`
	JobID      string    `json:"jobID"`
	Argv       []string  `json:"argv"`
	PID        int       `json:"pid"`
	StartTicks uint64    `json:"startTicks"`
	Started    time.Time `json:"started"`
	MaxSeconds int       `json:"maxSeconds"`
}

// JobDone is jobs/<jobID>/done.json, which the supervisor writes last.
// StillRunning are the processes the job gave up waiting for, such as a
// g0run that outlived its rebuild.
type JobDone struct {
	Schema       int       `json:"schema"`
	JobID        string    `json:"jobID"`
	ExitCode     int       `json:"exitCode"`
	Canceled     bool      `json:"canceled"`
	Ended        time.Time `json:"ended"`
	StillRunning []JobProc `json:"stillRunning,omitempty"`
}

// JobProc is a process by pid and start time in clock ticks.
type JobProc struct {
	PID        int    `json:"pid"`
	StartTicks uint64 `json:"startTicks"`
}

// leftRunning are the processes a subcommand of this process gave up
// waiting for; the supervisor writes them to done.json.
var leftRunning struct {
	sync.Mutex
	procs []JobProc
}

// jobMax bounds the life of a job; its supervisor cancels it then.
const jobMax = 6 * time.Hour

// The exit status of job status for a job running, canceled or unknown;
// a done job's is its own.
const (
	exitRunning  = 3
	exitCanceled = 4
	exitUnknown  = 5
)

// selfArgv starts labctl again, for the supervisor; tests replace it.
var selfArgv = func() ([]string, error) {
	exe, err := os.Executable()
	return []string{exe}, err
}

func jobDir(state, id string) string { return filepath.Join(state, "jobs", id) }

// startTicks reads the start time of pid from /proc/<pid>/stat; a
// process that has exited, a zombie included, has none.
func startTicks(pid int) (uint64, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	// The state follows the command name.
	if i := bytes.LastIndexByte(b, ')'); i >= 0 && bytes.HasPrefix(b[i+1:], []byte(" Z")) {
		return 0, fmt.Errorf("process %d has exited", pid)
	}
	return proc.StartTicks(b)
}

func jobMain(args []string, stdout, stderr io.Writer) int {
	fail := func(code int, format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "labctl job: "+format+"\n", a...)
		return code
	}
	if len(args) < 3 || args[1] != "-state" {
		return fail(2, "usage: labctl job start|supervise|status|wait|cancel -state DIR ID|-- COMMAND...")
	}
	sub, state, rest := args[0], args[2], args[3:]
	switch sub {
	case "start":
		if len(rest) < 2 || rest[0] != "--" {
			return fail(2, "usage: labctl job start -state DIR -- COMMAND...")
		}
		id, err := startJob(state, rest[1:])
		if err != nil {
			return fail(1, "%v", err)
		}
		_, _ = fmt.Fprintf(stdout, "job %s\n", id)
		return 0
	case "supervise":
		if len(rest) != 1 {
			return fail(2, "usage: labctl job supervise -state DIR ID")
		}
		return supervise(state, rest[0], stderr)
	case "status", "wait", "cancel":
		if len(rest) != 1 {
			return fail(2, "usage: labctl job %s -state DIR ID", sub)
		}
		return jobQuery(sub, state, rest[0], stdout, stderr)
	}
	return fail(2, "unknown job subcommand %q", sub)
}

// startJob starts a supervisor in a session of its own for argv, a
// labctl subcommand or g0run and its arguments, and returns the job ID.
func startJob(state string, argv []string) (string, error) {
	if argv[0] == "g0run" {
		p, err := besideLabctl("g0run")
		if err == nil {
			_, err = exec.LookPath(p)
		}
		if err != nil {
			return "", fmt.Errorf("no g0run to run: %w", err)
		}
	}
	id := lab.NewRunID()
	dir := jobDir(state, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	rec := JobRecord{Schema: 1, JobID: id, Argv: argv, Started: time.Now().UTC(), MaxSeconds: int(jobMax / time.Second)}
	self, err := selfArgv()
	if err != nil {
		return "", err
	}
	out, err := os.OpenFile(filepath.Join(dir, "out.log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer func() { _ = out.Close() }()
	cmd := exec.Command(self[0], append(self[1:], "job", "supervise", "-state", state, id)...)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := WriteFile(filepath.Join(dir, "job.json"), mustJSON(rec)); err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	rec.PID = cmd.Process.Pid
	if rec.StartTicks, err = startTicks(rec.PID); err != nil {
		return "", err
	}
	_ = cmd.Process.Release()
	return id, WriteFile(filepath.Join(dir, "job.json"), mustJSON(rec))
}

func mustJSON(v any) []byte {
	b, _ := json.MarshalIndent(v, "", "  ") // the job types always marshal
	return append(b, '\n')
}

// supervise runs job id and writes done.json. The first SIGINT or
// SIGTERM, or the job's time running out, cancels it once: g0run gets one
// SIGINT, for its own teardown; a labctl subcommand runs in this process
// and its own handler sees the signal. Later signals are not passed on.
func supervise(state, id string, stderr io.Writer) int {
	var rec JobRecord
	dir := jobDir(state, id)
	if err := readJSON(filepath.Join(dir, "job.json"), &rec); err != nil {
		_, _ = fmt.Fprintf(stderr, "labctl job: %v\n", err)
		return 1
	}
	signal.Ignore(syscall.SIGHUP)
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	c := canceler{sig: sig, timeUp: time.After(time.Duration(rec.MaxSeconds) * time.Second), stop: make(chan struct{})}
	done := JobDone{Schema: 1, JobID: id}
	if rec.Argv[0] == "g0run" {
		done.ExitCode = superviseG0run(rec.Argv[1:], c.forward)
	} else {
		self, _ := os.FindProcess(os.Getpid())
		// A signal reaches the subcommand's own handler too; only the
		// time running out needs one sent.
		c.forward(func(signaled bool) {
			if !signaled {
				_ = self.Signal(os.Interrupt)
			}
		})
		done.ExitCode = Main(rec.Argv, os.Stdout, os.Stderr)
		leftRunning.Lock()
		done.StillRunning = leftRunning.procs
		leftRunning.Unlock()
	}
	done.Canceled, done.Ended = c.end(), time.Now().UTC()
	if err := WriteFile(filepath.Join(dir, "done.json"), mustJSON(done)); err != nil {
		_, _ = fmt.Fprintf(stderr, "labctl job: %v\n", err)
		return 1
	}
	return done.ExitCode
}

// canceler notes the first cancel of a job: a signal, or its time running out.
type canceler struct {
	sig      <-chan os.Signal
	timeUp   <-chan time.Time
	stop     chan struct{}
	running  sync.WaitGroup
	canceled bool // read it after running.Wait
}

// forward waits in a goroutine for the first cancel and calls to, once.
func (c *canceler) forward(to func(signaled bool)) {
	c.running.Go(func() {
		select {
		case <-c.sig:
			c.canceled = true
			to(true)
		case <-c.timeUp:
			c.canceled = true
			to(false)
		case <-c.stop:
			// The signal that ended a subcommand may still be in sig.
			c.canceled = len(c.sig) > 0
		}
	})
}

// end stops forwarding and says whether the job was canceled.
func (c *canceler) end() bool {
	close(c.stop)
	c.running.Wait()
	return c.canceled
}

// superviseG0run runs g0run in a process group of its own, so that a
// signal to the supervisor's group never reaches it, and passes it one
// SIGINT on the first cancel.
func superviseG0run(args []string, forward func(func(bool))) int {
	p, err := besideLabctl("g0run")
	if err != nil {
		return 1
	}
	cmd := exec.Command(p, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "labctl job: %v\n", err)
		return 1
	}
	forward(func(bool) { _ = cmd.Process.Signal(os.Interrupt) })
	return exitStatus(cmd.Wait())
}

// exitStatus is the exit status of a child whose Wait returned err.
func exitStatus(err error) int {
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		// 128 plus the signal, as in a shell: -1 would exit 255, which lab.sh
		// takes for a dropped ssh.
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return exit.ExitCode()
	}
	if err != nil {
		return 1
	}
	return 0
}

// jobState reads what is known of job id: done when done.json is there
// and no process it left running still runs, running while its
// supervisor, the same process, is, unknown otherwise.
func jobState(state, id string) (JobRecord, *JobDone, string, error) {
	var rec JobRecord
	dir := jobDir(state, id)
	if err := readJSON(filepath.Join(dir, "job.json"), &rec); err != nil {
		return rec, nil, "", err
	}
	// The supervisor writes done.json before it exits, so it is read after
	// the supervisor is looked for.
	t, err := startTicks(rec.PID)
	running := err == nil && rec.PID > 0 && t == rec.StartTicks
	var d JobDone
	switch err := readJSON(filepath.Join(dir, "done.json"), &d); {
	case err == nil:
		for _, p := range d.StillRunning {
			if t, err := startTicks(p.PID); err == nil && t == p.StartTicks {
				return rec, &d, "unknown", nil
			}
		}
		return rec, &d, "done", nil
	case !errors.Is(err, fs.ErrNotExist):
		return rec, nil, "", err
	}
	if running {
		return rec, nil, "running", nil
	}
	return rec, nil, "unknown", nil
}

// jobQuery answers status, wait or cancel for job id. status prints done
// with the job's exit code, canceled, running or unknown; unknown is a
// job that left no done.json and whose supervisor is gone, or one whose
// leftover process still runs, so the lab's state must be taken as
// unfinished. wait waits for done.json, then
// prints the job's output; cancel sends the supervisor one SIGINT, only
// if it is the same process, and waits for done.json a minute longer than
// a rebuild waits for its g0run.
func jobQuery(sub, state, id string, stdout, stderr io.Writer) int {
	rec, done, st, err := jobState(state, id)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "labctl job: %v\n", err)
		return 1
	}
	if sub == "cancel" && st == "running" {
		if p, err := os.FindProcess(rec.PID); err == nil {
			if t, err := startTicks(rec.PID); err == nil && t == rec.StartTicks {
				_ = p.Signal(os.Interrupt)
			}
		}
	}
	for deadline := time.Now().Add(g0runGrace + time.Minute); sub != "status" && st == "running"; {
		if sub == "cancel" && time.Now().After(deadline) {
			_, _ = fmt.Fprintln(stdout, "still running")
			return 1
		}
		time.Sleep(jobPoll)
		if rec, done, st, err = jobState(state, id); err != nil {
			_, _ = fmt.Fprintf(stderr, "labctl job: %v\n", err)
			return 1
		}
	}
	if sub == "wait" {
		if b, err := os.ReadFile(filepath.Join(jobDir(state, id), "out.log")); err == nil {
			_, _ = stdout.Write(b)
		}
	}
	switch {
	case st == "running":
		_, _ = fmt.Fprintln(stdout, "running")
		return exitRunning
	case st == "unknown" && done != nil:
		_, _ = fmt.Fprintf(stdout, "unknown: job %s ended, but a process it started still runs and holds the lab lock: %+v\n", id, done.StillRunning)
		return exitUnknown
	case st == "unknown":
		_, _ = fmt.Fprintf(stdout, "unknown: job %s left no record of finishing; take the lab state as unfinished\n", id)
		return exitUnknown
	case done.Canceled:
		_, _ = fmt.Fprintln(stdout, "canceled")
		if sub == "cancel" {
			return 0
		}
		return exitCanceled
	}
	_, _ = fmt.Fprintf(stdout, "done %d\n", done.ExitCode)
	if sub == "cancel" {
		return 0
	}
	return done.ExitCode
}

// jobPoll spaces the reads of a job's state; a variable for tests.
var jobPoll = 2 * time.Second

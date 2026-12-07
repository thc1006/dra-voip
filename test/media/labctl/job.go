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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"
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

func mustJSON(v any) []byte {
	b, _ := json.MarshalIndent(v, "", "  ") // the job types always marshal
	return append(b, '\n')
}

// JobDone is jobs/<jobID>/done.json, which the supervisor writes last.
type JobDone struct {
	Schema   int       `json:"schema"`
	JobID    string    `json:"jobID"`
	ExitCode int       `json:"exitCode"`
	Canceled bool      `json:"canceled"`
	Ended    time.Time `json:"ended"`
}

// g0runPath is the g0run beside labctl; tests replace it.
var g0runPath = func() (string, error) {
	exe, err := os.Executable()
	return filepath.Join(filepath.Dir(exe), "g0run"), err
}

func jobDir(state, id string) string { return filepath.Join(state, "jobs", id) }

func readJSONFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	return err
}

// supervise runs job id and writes done.json. The first SIGINT or
// SIGTERM, or the job's time running out, cancels it once: g0run gets one
// SIGINT, for its own teardown; a labctl subcommand runs in this process
// and its own handler sees the signal. Later signals are not passed on.
func supervise(state, id string, stderr io.Writer) int {
	var rec JobRecord
	dir := jobDir(state, id)
	if err := readJSONFile(filepath.Join(dir, "job.json"), &rec); err != nil {
		_, _ = fmt.Fprintf(stderr, "labctl job: %v\n", err)
		return 1
	}
	signal.Ignore(syscall.SIGHUP)
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	var canceled atomic.Bool
	stop := make(chan struct{})
	timeUp := time.After(time.Duration(rec.MaxSeconds) * time.Second)
	// forward passes the first cancel on to to, once.
	forward := func(to func(signaled bool)) {
		select {
		case <-sig:
			canceled.Store(true)
			to(true)
		case <-timeUp:
			canceled.Store(true)
			to(false)
		case <-stop:
		}
	}
	done := JobDone{Schema: 1, JobID: id}
	if rec.Argv[0] == "g0run" {
		done.ExitCode = superviseG0run(rec.Argv[1:], forward)
	} else {
		self, _ := os.FindProcess(os.Getpid())
		// A signal reaches the subcommand's own handler too; only the
		// time running out needs one sent.
		go forward(func(signaled bool) {
			if !signaled {
				_ = self.Signal(os.Interrupt)
			}
		})
		done.ExitCode = Main(rec.Argv, os.Stdout, os.Stderr)
	}
	close(stop)
	done.Canceled, done.Ended = canceled.Load(), time.Now().UTC()
	if err := writeFile(filepath.Join(dir, "done.json"), mustJSON(done)); err != nil {
		_, _ = fmt.Fprintf(stderr, "labctl job: %v\n", err)
		return 1
	}
	return done.ExitCode
}

// superviseG0run runs g0run in a process group of its own, so that a
// signal to the supervisor's group never reaches it, and passes it one
// SIGINT on the first cancel.
func superviseG0run(args []string, forward func(func(bool))) int {
	p, err := g0runPath()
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
	go forward(func(bool) { _ = cmd.Process.Signal(os.Interrupt) })
	err = cmd.Wait()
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

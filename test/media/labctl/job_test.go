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
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/proc/proctest"
)

// superviseG0run writes a job of g0run lab m01 with script as g0run and
// supervises it in this process.
func superviseScript(t *testing.T, script string, maxSeconds int) (JobDone, string) {
	state := t.TempDir()
	g0run := filepath.Join(state, "g0run")
	if err := os.WriteFile(g0run, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	old := besideLabctl
	besideLabctl = func(name string) (string, error) { return filepath.Join(state, name), nil }
	t.Cleanup(func() { besideLabctl = old })
	dir := jobDir(state, "j1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := JobRecord{Schema: 1, JobID: "j1", Argv: []string{"g0run", "lab", "m01"}, MaxSeconds: maxSeconds}
	if err := WriteFile(filepath.Join(dir, "job.json"), mustJSON(rec)); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := supervise(state, "j1", &stderr)
	var d JobDone
	if err := readJSON(filepath.Join(dir, "done.json"), &d); err != nil || code != d.ExitCode {
		t.Fatalf("done.json %+v, %v; supervise %d, %s", d, err, code, stderr.String())
	}
	return d, state
}

func TestSuperviseG0run(t *testing.T) {
	// A g0run killed by a signal ends as in a shell, not as 255.
	for script, want := range map[string]int{"exit 7\n": 7, "kill -KILL $$\n": 137} {
		if d, _ := superviseScript(t, script, 60); d.ExitCode != want || d.Canceled || d.Ended.IsZero() {
			t.Errorf("g0run %q: done %+v, want exit code %d", script, d, want)
		}
	}
}

func TestSuperviseMaxSeconds(t *testing.T) {
	// The job's time runs out: g0run gets one SIGINT and ends its own way.
	start := time.Now()
	d, state := superviseScript(t, "trap 'echo int >> \"$0.ints\"; exit 130' INT\nwhile :; do sleep 0.05; done\n", 1)
	b, _ := os.ReadFile(filepath.Join(state, "g0run.ints"))
	if d.ExitCode != 130 || !d.Canceled || string(b) != "int\n" || time.Since(start) > 10*time.Second {
		t.Errorf("done %+v, SIGINTs %q", d, b)
	}
}

func TestCancelerSignalAtEnd(t *testing.T) {
	// The signal is there, but forward's goroutine may not have run yet.
	for i := range 100 {
		sig := make(chan os.Signal, 1)
		c := canceler{sig: sig, stop: make(chan struct{})}
		sig <- os.Interrupt
		c.forward(func(bool) {})
		if !c.end() {
			t.Fatalf("round %d: the signal is not a cancel", i)
		}
	}
}

// TestJobHelper is labctl for the jobs of the other job tests: the args
// after -- are its own.
func TestJobHelper(t *testing.T) {
	if os.Getenv("LABCTL_JOB_HELPER") == "" {
		t.Skip("run by the job tests")
	}
	besideLabctl = func(name string) (string, error) { return filepath.Join(os.Getenv("LABCTL_JOB_BIN"), name), nil }
	if os.Getenv("LABCTL_JOB_REBUILD") != "" {
		// os.Exit below skips the removal of TempDirs: make them in the
		// job test's own, which it removes.
		t.Setenv("GOTMPDIR", os.Getenv("LABCTL_JOB_BIN"))
		_, e := rebuildHost(t, "sha256:1111")
		useEnv(t, e)
	}
	i := 0
	for i < len(os.Args) && os.Args[i] != "--" {
		i++
	}
	os.Exit(Main(os.Args[i+1:], os.Stdout, os.Stderr))
}

// jobLab makes this test binary labctl and script the g0run beside it.
// Each g0run notes its pid and start time in g0run.pids, and what a job
// left running is killed when the test ends.
func jobLab(t *testing.T, script string) string {
	t.Setenv("LABCTL_JOB_HELPER", "1")
	home := tempHome(t)
	g0run := filepath.Join(home, "g0run")
	t.Setenv("LABCTL_JOB_BIN", home)
	note := fmt.Sprintf("(read -r s < /proc/$$/stat; set -- $s; echo $$ ${22}) >> %q\n", filepath.Join(home, "g0run.pids"))
	if err := os.WriteFile(g0run, []byte("#!/bin/sh\n"+note+script), 0o755); err != nil {
		t.Fatal(err)
	}
	oldSelf, oldBeside, oldPoll := selfArgv, besideLabctl, jobPoll
	selfArgv = func() ([]string, error) { return []string{os.Args[0], "-test.run=^TestJobHelper$", "--"}, nil }
	besideLabctl = func(name string) (string, error) { return filepath.Join(home, name), nil }
	jobPoll = 20 * time.Millisecond
	t.Cleanup(func() { selfArgv, besideLabctl, jobPoll = oldSelf, oldBeside, oldPoll })
	t.Cleanup(func() { stopJobs(t, home) })
	return filepath.Join(home, "state")
}

// groupWait is how long stopJobs waits for a killed g0run. It is far shorter
// than the sleeps of the g0runs below, so none ends by itself meanwhile.
const groupWait = 20 * time.Second

// stopJobs kills the supervisors of home's jobs that still run, then the
// process groups of home's g0runs, and waits for each to end: a g0run
// whose sh dropped the cancel's SIGINT loops on after its supervisor is
// gone. A supervisor is this test's child, so it is reaped too.
func stopJobs(t *testing.T, home string) {
	wait := func(what string, alive func() bool) {
		for i := 0; alive(); i++ {
			if i == 250 {
				t.Errorf("%s still runs 5 s after SIGKILL", what)
				return
			}
			time.Sleep(20 * time.Millisecond) //nolint:forbidigo // poll interval
		}
	}
	files, _ := filepath.Glob(filepath.Join(home, "state", "jobs", "*", "job.json"))
	for _, f := range files {
		var rec JobRecord
		if readJSON(f, &rec) != nil || rec.PID == 0 {
			continue
		}
		if ticks, err := startTicks(rec.PID); err == nil && ticks == rec.StartTicks {
			_ = syscall.Kill(rec.PID, syscall.SIGKILL)
		}
		wait(fmt.Sprintf("supervisor %d", rec.PID), func() bool {
			pid, err := syscall.Wait4(rec.PID, nil, syscall.WNOHANG, nil)
			return err == nil && pid == 0
		})
	}
	for _, g := range g0runs(home) {
		if ticks, err := startTicks(g.PID); err != nil || ticks != g.StartTicks {
			continue
		}
		// g0run leads a process group of its own.
		_ = syscall.Kill(-g.PID, syscall.SIGKILL)
		if left := proctest.WaitGroup(t, g.PID, groupWait); len(left) > 0 {
			t.Errorf("process group %d still runs %v after SIGKILL: %q", g.PID, groupWait, left)
		}
	}
}

// g0runs returns the g0runs of home by the pid and start time they noted.
func g0runs(home string) []JobProc {
	b, _ := os.ReadFile(filepath.Join(home, "g0run.pids"))
	var procs []JobProc
	for l := range strings.Lines(string(b)) {
		var p JobProc
		if _, err := fmt.Sscan(l, &p.PID, &p.StartTicks); err == nil {
			procs = append(procs, p)
		}
	}
	return procs
}

func job(t *testing.T, args ...string) (int, string) {
	var out, errb bytes.Buffer
	code := Main(append([]string{"job"}, args...), &out, &errb)
	return code, out.String() + errb.String()
}

// startG0run starts g0run lab m01 as a job and returns its ID.
func startG0run(t *testing.T, state string) string {
	code, out := job(t, "start", "-state", state, "--", "g0run", "lab", "m01", "-out", "x")
	id, ok := strings.CutPrefix(strings.TrimSpace(out), "job ")
	if code != 0 || !ok {
		t.Fatalf("start: exit %d, %q", code, out)
	}
	return id
}

// waitG0run waits for a g0run of jobLab's to note its pid and returns it.
func waitG0run(t *testing.T) int {
	t.Helper()
	for i := 0; ; i++ {
		if procs := g0runs(os.Getenv("HOME")); len(procs) > 0 {
			return procs[0].PID
		}
		if i == 500 {
			t.Fatal("g0run never started")
		}
		time.Sleep(10 * time.Millisecond) //nolint:forbidigo // poll interval
	}
}

func TestJobLeavesNoG0run(t *testing.T) {
	for _, c := range []struct{ name, script string }{
		// The cancel never reaches it, as when sh drops an early SIGINT.
		{"ignored cancel", "trap '' INT\ntouch \"$HOME/started\"\nwhile :; do sleep 0.05; done\n"},
		// exec gives it another command line.
		{"exec", "touch \"$HOME/started\"\nexec sleep 120\n"},
		// SIGTERM starts a second sleep, and killing only the leader leaves
		// the first.
		{"children", "sleep 120 &\ntrap 'sleep 120 & exit' TERM\ntouch \"$HOME/started\"\nwhile :; do sleep 0.05; done\n"},
	} {
		var rec JobRecord
		var pid int
		ok := t.Run(c.name, func(t *testing.T) {
			state := jobLab(t, c.script)
			if err := os.Mkdir(state, 0o700); err != nil {
				t.Fatal(err)
			}
			id := startG0run(t, state)
			if err := readJSON(filepath.Join(jobDir(state, id), "job.json"), &rec); err != nil {
				t.Fatal(err)
			}
			waitFile(t, state, id, filepath.Join(os.Getenv("HOME"), "started"))
			pid = waitG0run(t)
		})
		if !ok {
			continue
		}
		if ticks, err := startTicks(rec.PID); err == nil && ticks == rec.StartTicks {
			_ = syscall.Kill(rec.PID, syscall.SIGKILL)
			t.Errorf("%s: supervisor %d outlived its test", c.name, rec.PID)
		}
		// g0run leads a process group of its own.
		if left := proctest.WaitGroup(t, pid, time.Second); len(left) > 0 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			t.Errorf("%s: g0run %d or a process it started outlived its test: %q", c.name, pid, left)
		}
	}
}

// waitFile waits for the file that job id's fake g0run makes once its trap
// is set, while the job runs and for a minute at most.
func waitFile(t *testing.T, state, id, path string) {
	t.Helper()
	for start := time.Now(); ; {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if code, out := job(t, "status", "-state", state, id); code != exitRunning || time.Since(start) > time.Minute {
			log, _ := os.ReadFile(filepath.Join(jobDir(state, id), "out.log"))
			t.Fatalf("g0run never made %s; job %s%s", path, out, log)
		}
		time.Sleep(20 * time.Millisecond) //nolint:forbidigo // poll interval
	}
}

func TestJobG0runDone(t *testing.T) {
	state := jobLab(t, "echo \"g0run $*\"\nexit 1\n")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	id := startG0run(t, state)
	if code, out := job(t, "wait", "-state", state, id); code != 1 || !strings.Contains(out, "g0run lab m01 -out x") || !strings.HasSuffix(out, "done 1\n") {
		t.Errorf("wait: exit %d, %q", code, out)
	}
	if code, out := job(t, "status", "-state", state, id); code != 1 || out != "done 1\n" {
		t.Errorf("status: exit %d, %q", code, out)
	}
}

func TestJobSuperviseNeedsID(t *testing.T) {
	if code, out := job(t, "supervise", "-state", t.TempDir()); code != 2 || !strings.Contains(out, "usage") {
		t.Errorf("supervise without an ID: exit %d, %q", code, out)
	}
}

func TestJobStartNeedsG0run(t *testing.T) {
	state := jobLab(t, "")
	besideLabctl = func(name string) (string, error) { return filepath.Join(state, name), nil }
	if code, out := job(t, "start", "-state", state, "--", "g0run", "lab", "m01"); code != 1 || !strings.Contains(out, "no g0run") {
		t.Errorf("exit %d, %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(state, "jobs")); err == nil {
		t.Error("a job was left without a g0run to run")
	}
}

func TestJobKilledIsUnknown(t *testing.T) {
	state := jobLab(t, "exec sleep 120\n")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	id := startG0run(t, state)
	var rec JobRecord
	if err := readJSON(filepath.Join(jobDir(state, id), "job.json"), &rec); err != nil || rec.PID == 0 {
		t.Fatalf("%+v, %v", rec, err)
	}
	if code, out := job(t, "status", "-state", state, id); code != exitRunning || out != "running\n" {
		t.Errorf("status: exit %d, %q", code, out)
	}
	// A g0run that has not started yet would write its pid into HOME
	// after the test.
	waitG0run(t)
	if err := syscall.Kill(rec.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if code, _ := job(t, "status", "-state", state, id); code == exitUnknown {
			return
		}
		time.Sleep(50 * time.Millisecond) //nolint:forbidigo // poll interval
	}
	t.Error("a killed supervisor is not unknown")
}

func TestJobCancel(t *testing.T) {
	// g0run notes each SIGINT and takes a moment for its teardown.
	state := jobLab(t, "trap 'echo int >> \"$HOME/ints\"; sleep 0.3; exit 130' INT\ntouch \"$HOME/started\"\nwhile :; do sleep 0.05; done\n")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	id := startG0run(t, state)
	waitFile(t, state, id, filepath.Join(os.Getenv("HOME"), "started"))
	if code, out := job(t, "cancel", "-state", state, id); code != 0 || out != "canceled\n" {
		t.Errorf("cancel: exit %d, %q", code, out)
	}
	if code, out := job(t, "cancel", "-state", state, id); code != 0 || out != "canceled\n" {
		t.Errorf("a second cancel: exit %d, %q", code, out)
	}
	if code, out := job(t, "status", "-state", state, id); code != exitCanceled || out != "canceled\n" {
		t.Errorf("status: exit %d, %q", code, out)
	}
	if b, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), "ints")); err != nil || string(b) != "int\n" {
		t.Errorf("g0run got %q SIGINTs, %v; want one", b, err)
	}
}

func TestJobCancelRebuildDuringM01(t *testing.T) {
	// The job's labctl runs a rebuild on the fake lab, whose M01 is a
	// g0run that notes each SIGINT and takes a second for its teardown.
	mark := filepath.Join(t.TempDir(), "g0run")
	state := jobLab(t, "trap 'echo int >> "+mark+".ints; sleep 1; exit 130' INT\ntouch "+mark+".started\nwhile :; do sleep 0.05; done\n")
	t.Setenv("LABCTL_JOB_REBUILD", "1")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	g0run := filepath.Join(os.Getenv("LABCTL_JOB_BIN"), "g0run")
	code, out := job(t, "start", "-state", state, "--", "rebuild", "-state", state, "-times", "1", "-m01", "-g0run", g0run)
	id, ok := strings.CutPrefix(strings.TrimSpace(out), "job ")
	if code != 0 || !ok {
		t.Fatalf("start: exit %d, %q", code, out)
	}
	waitFile(t, state, id, mark+".started")
	// Two cancels during g0run's teardown: the supervisor gets both,
	// g0run only the first.
	first := make(chan string)
	go func() {
		code, out := job(t, "cancel", "-state", state, id)
		first <- strconv.Itoa(code) + " " + out
	}()
	time.Sleep(300 * time.Millisecond) //nolint:forbidigo // lets the first cancel reach the supervisor
	if code, out := job(t, "cancel", "-state", state, id); code != 0 || out != "canceled\n" {
		t.Errorf("second cancel: exit %d, %q; want 0, canceled", code, out)
	}
	if got := <-first; got != "0 canceled\n" {
		t.Errorf("first cancel: %q; want 0 canceled", got)
	}
	if b, err := os.ReadFile(mark + ".ints"); err != nil || string(b) != "int\n" {
		t.Errorf("g0run got %q SIGINTs, %v; want one", b, err)
	}
}

func TestJobDoneStillRunning(t *testing.T) {
	// A rebuild in the supervisor's process left a g0run running.
	sleep := exec.Command("sleep", "30")
	if err := sleep.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sleep.Process.Kill(); _ = sleep.Wait() })
	ticks, err := startTicks(sleep.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	orphan := JobProc{PID: sleep.Process.Pid, StartTicks: ticks}
	leftRunning.procs = []JobProc{orphan}
	t.Cleanup(func() { leftRunning.procs = nil })
	state := t.TempDir()
	dir := jobDir(state, "j1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(filepath.Join(dir, "job.json"), mustJSON(JobRecord{Schema: 1, JobID: "j1", Argv: []string{"version"}, MaxSeconds: 60})); err != nil {
		t.Fatal(err)
	}
	if code := supervise(state, "j1", io.Discard); code != 0 {
		t.Fatalf("supervise: exit %d; want 0", code)
	}
	for _, sub := range []string{"status", "wait", "cancel"} {
		code, out := job(t, sub, "-state", state, "j1")
		if code != exitUnknown || !strings.Contains(out, "still runs and holds the lab lock") || !strings.Contains(out, strconv.Itoa(orphan.PID)) {
			t.Errorf("%s: exit %d, %q; want %d, unknown, naming pid %d", sub, code, out, exitUnknown, orphan.PID)
		}
	}
	if err := sleep.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = sleep.Wait()
	if code, out := job(t, "status", "-state", state, "j1"); code != 0 || out != "done 0\n" {
		t.Errorf("status once it ended: exit %d, %q; want 0, done 0", code, out)
	}
}

// TestStartTicksChild is the process TestStartTicks reads: it runs until
// its stdin is closed.
func TestStartTicksChild(t *testing.T) {
	if os.Getenv("LABCTL_TICKS_CHILD") == "" {
		t.Skip("run by TestStartTicks")
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func TestStartTicks(t *testing.T) {
	// A command name may hold ") Z", which is not the state. This test
	// binary takes the name: a multi-call sleep refuses a name it does not know.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	odd := filepath.Join(t.TempDir(), "x) Z y")
	if err := os.Symlink(self, odd); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	running := exec.Command(odd, "-test.run=^TestStartTicksChild$")
	running.Env = append(os.Environ(), "LABCTL_TICKS_CHILD=1")
	running.Stdout, running.Stderr = &out, &out
	stdin, err := running.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	zombie := exec.Command("true")
	for _, c := range []*exec.Cmd{running, zombie} {
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = zombie.Wait() })
	ticks, err := startTicks(running.Process.Pid)
	_ = stdin.Close()
	if werr := running.Wait(); err != nil || ticks == 0 || werr != nil {
		t.Errorf("running %q: %d, %v, then %v, %q; want its start time, then exit 0", odd, ticks, err, werr, out.String())
	}
	// true has exited once its stat says so, and is not waited for yet.
	for i := 0; ; i++ {
		b, _ := os.ReadFile("/proc/" + strconv.Itoa(zombie.Process.Pid) + "/stat")
		if strings.Contains(string(b), ") Z ") {
			break
		}
		if i == 500 {
			t.Fatalf("true never exited: %q", b)
		}
		time.Sleep(10 * time.Millisecond) //nolint:forbidigo // poll interval
	}
	if ticks, err := startTicks(zombie.Process.Pid); err == nil {
		t.Errorf("zombie: %d; want an error", ticks)
	}
}

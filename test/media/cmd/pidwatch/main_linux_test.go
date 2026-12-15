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
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/pidfd"
)

// runAsync runs pidwatch with args and returns its stdout lines as they
// come and its exit status.
func runAsync(ctx context.Context, args ...string) (<-chan string, <-chan int) {
	r, w := io.Pipe()
	lines, code := make(chan string, 8), make(chan int, 1)
	go func() {
		code <- run(ctx, args, w, io.Discard)
		_ = w.Close()
	}()
	go func() {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	return lines, code
}

func next(t *testing.T, lines <-chan string) string {
	t.Helper()
	select {
	case l := <-lines:
		return l
	case <-time.After(10 * time.Second):
		t.Fatal("no output within 10s")
		return ""
	}
}

// sleeper starts sleep 30 and returns once its command line is in /proc:
// Start returns when the exec has begun, before the new program's
// arguments are there.
func sleeper(t *testing.T) *exec.Cmd {
	t.Helper()
	c := exec.Command("sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Process.Kill()
		_ = c.Wait()
	})
	cmdline := filepath.Join("/proc", strconv.Itoa(c.Process.Pid), "cmdline")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) { //nolint:forbidigo // poll interval
		if b, err := os.ReadFile(cmdline); err == nil && string(b) == "sleep\x0030\x00" {
			return c
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is not sleep 30 within 10s", cmdline)
		}
	}
}

func TestRunExited(t *testing.T) {
	c := sleeper(t)
	pid := strconv.Itoa(c.Process.Pid)
	lines, code := runAsync(t.Context(), "-pid", pid, "--", "sleep", "30")
	if l := next(t, lines); l != "watching "+pid {
		t.Fatalf("first line %q, want watching and the pid", l)
	}
	killed := pidfd.Realtime().UnixNano()
	if err := c.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(next(t, lines))
	if len(f) != 3 || f[0] != "exited" {
		t.Fatalf("got %q, want exited BEFORE AFTER", f)
	}
	before, err1 := strconv.ParseInt(f[1], 10, 64)
	after, err2 := strconv.ParseInt(f[2], 10, 64)
	if err1 != nil || err2 != nil || after < killed || before > after {
		t.Errorf("exited %d %d; want before <= after and after past the kill at %d", before, after, killed)
	}
	if c := <-code; c != 0 {
		t.Errorf("exit status %d, want 0", c)
	}
}

// TestRunPolls checks that the last two polls in the file are the ends of
// the interval pidwatch prints.
func TestRunPolls(t *testing.T) {
	c := sleeper(t)
	pid := strconv.Itoa(c.Process.Pid)
	file := filepath.Join(t.TempDir(), "polls.txt")
	lines, code := runAsync(t.Context(), "-pid", pid, "-polls", file, "--", "sleep", "30")
	next(t, lines)
	if err := c.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(next(t, lines))
	if c := <-code; c != 0 || len(f) != 3 {
		t.Fatalf("exit status %d, last line %q; want 0 and exited BEFORE AFTER", c, f)
	}
	b, err := os.ReadFile(file)
	polls := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if err != nil || len(polls) < 2 {
		t.Fatalf("polls %q, %v; want two or more", b, err)
	}
	last, before := strings.Fields(polls[len(polls)-1]), strings.Fields(polls[len(polls)-2])
	if len(last) != 3 || last[1] != f[2] || last[2] != "exited" || len(before) != 3 || before[0] != f[1] || before[2] != "running" {
		t.Errorf("last polls %q and %q; want running from %s, then exited at %s", before, last, f[1], f[2])
	}
}

func TestRunTimeout(t *testing.T) {
	c := sleeper(t)
	lines, code := runAsync(t.Context(), "-pid", strconv.Itoa(c.Process.Pid), "-timeout", "50ms", "--", "sleep", "30")
	next(t, lines)
	if f := strings.Fields(next(t, lines)); len(f) != 2 || f[0] != "running" {
		t.Errorf("got %q, want running BEFORE", f)
	}
	if c := <-code; c != 0 {
		t.Errorf("exit status %d, want 0", c)
	}
}

func TestRunUsage(t *testing.T) {
	// A live pid, so only the usage can refuse these.
	pid := strconv.Itoa(sleeper(t).Process.Pid)
	for _, args := range [][]string{nil, {"-pid", "x", "--", "sleep"}, {"-pid", "0", "--", "sleep"}, {"-pid", pid},
		{"-pid", pid, "sleep", "30"}, {"-pid", pid, "-timeout", "-1s", "--", "sleep", "30"}} {
		if c := run(t.Context(), args, io.Discard, io.Discard); c != 2 {
			t.Errorf("pidwatch %q: exit status %d, want 2", args, c)
		}
	}
	// No such process.
	if c := run(t.Context(), []string{"-pid", "2147483647", "--", "sleep"}, io.Discard, io.Discard); c != 1 {
		t.Errorf("pidwatch of a missing pid: exit status %d, want 1", c)
	}
}

func TestRunChecksCommandLine(t *testing.T) {
	pid := strconv.Itoa(sleeper(t).Process.Pid)
	var stderr strings.Builder
	if code := run(t.Context(), []string{"-pid", pid, "--", "sleep", "31"}, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), `"sleep" "30"`) {
		t.Errorf("another command line: exit status %d, stderr %q; want 1 and the command line found", code, stderr.String())
	}
	lines, code := runAsync(t.Context(), "-pid", pid, "-timeout", "50ms", "--", "sleep", "30")
	if l := next(t, lines); l != "watching "+pid {
		t.Errorf("first line %q, want watching", l)
	}
	if c := <-code; c != 0 {
		t.Errorf("the same command line: exit status %d, want 0", c)
	}
}

func TestRunChecksStartTime(t *testing.T) {
	c := sleeper(t)
	// The pid names another process by the time the pidfd is open.
	old := readStart
	t.Cleanup(func() { readStart = old })
	calls := 0
	readStart = func(pid int) (uint64, error) {
		calls++
		s, err := old(pid)
		return s + uint64(calls), err
	}
	var stderr strings.Builder
	if code := run(t.Context(), []string{"-pid", strconv.Itoa(c.Process.Pid), "-timeout", "50ms", "--", "sleep", "30"}, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), "start time") {
		t.Errorf("exit status %d, stderr %q; want 1 and the start time", code, stderr.String())
	}
}

func TestStartTime(t *testing.T) {
	// Field 22, counted after the last ")", since the name may hold one.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "42"), 0o755); err != nil {
		t.Fatal(err)
	}
	stat := "42 (a) b) S 1 42 42 0 -1 4194560 100 0 0 0 1 2 0 0 20 0 1 0 987654 10000 100\n"
	if err := os.WriteFile(filepath.Join(dir, "42", "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
	old := procRoot
	procRoot = dir
	t.Cleanup(func() { procRoot = old })
	if got, err := readStart(42); err != nil || got != 987654 {
		t.Errorf("start time = %d, %v; want 987654", got, err)
	}
}

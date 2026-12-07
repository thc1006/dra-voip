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
	"os/exec"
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

func TestRunExited(t *testing.T) {
	c := exec.Command("sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Wait() }()
	lines, code := runAsync(t.Context(), "-pid", strconv.Itoa(c.Process.Pid))
	if l := next(t, lines); l != "watching "+strconv.Itoa(c.Process.Pid) {
		_ = c.Process.Kill()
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

func TestRunTimeout(t *testing.T) {
	c := exec.Command("sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = c.Process.Kill()
		_ = c.Wait()
	}()
	lines, code := runAsync(t.Context(), "-pid", strconv.Itoa(c.Process.Pid), "-timeout", "50ms")
	next(t, lines)
	if f := strings.Fields(next(t, lines)); len(f) != 2 || f[0] != "running" {
		t.Errorf("got %q, want running BEFORE", f)
	}
	if c := <-code; c != 0 {
		t.Errorf("exit status %d, want 0", c)
	}
}

func TestRunUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"-pid", "x"}, {"-pid", "0"}, {"-pid", "1", "extra"}, {"-pid", "1", "-timeout", "-1s"}} {
		if c := run(t.Context(), args, io.Discard, io.Discard); c != 2 {
			t.Errorf("pidwatch %q: exit status %d, want 2", args, c)
		}
	}
	// No such process.
	if c := run(t.Context(), []string{"-pid", "2147483647"}, io.Discard, io.Discard); c != 1 {
		t.Errorf("pidwatch of a missing pid: exit status %d, want 1", c)
	}
}

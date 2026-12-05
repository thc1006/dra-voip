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

package lab

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestLocalExec(t *testing.T) {
	e := LocalExec()
	out, errOut, err := e(t.Context(), []string{"sh", "-c", "cat; echo err >&2; exit 3"}, []byte("in\n"))
	exit, ok := errors.AsType[*ExitError](err)
	if !ok || exit.Code != 3 || exit.Stderr != "err\n" || string(out) != "in\n" || string(errOut) != "err\n" {
		t.Errorf("got %q, %q, %v", out, errOut, err)
	}
	if out, _, err := e(t.Context(), []string{"echo", "ok"}, nil); err != nil || string(out) != "ok\n" {
		t.Errorf("echo: %q, %v", out, err)
	}
	if _, _, err := e(t.Context(), nil, nil); err == nil {
		t.Error("an empty command did not fail")
	}
}

// TestLocalExecKillsGroup cancels a shell whose child sleeps and checks that
// the child is gone too.
func TestLocalExecKillsGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, _, err := LocalExec()(ctx, []string{"sh", "-c", `sleep 30 & echo $! >"$0"; wait`, pidFile}, nil)
		done <- err
	}()
	var pid int
	for range 100 {
		if b, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(b), "\n") {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if pid == 0 {
		t.Fatal("no child pid")
	}
	for range 100 {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("child %d still runs", pid)
}

func TestLocalStarter(t *testing.T) {
	r, w := io.Pipe()
	p, err := LocalStarter()(t.Context(), []string{"sh", "-c", `trap 'exit 7' INT; echo ready; while :; do sleep 0.1; done`}, w, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := bufio.NewReader(r).ReadString('\n'); err != nil || l != "ready\n" {
		t.Fatalf("first line %q, %v", l, err)
	}
	go func() { _, _ = io.Copy(io.Discard, r) }()
	if err := p.Interrupt(); err != nil {
		t.Fatal(err)
	}
	if code, err := p.Wait(); code != 7 || err != nil {
		t.Errorf("Wait = %d, %v; want 7", code, err)
	}
	_ = w.Close()
}

func TestShellQuoteRoundTrip(t *testing.T) {
	args := []string{"--dis-codec=*", "--outbound=sip:10.77.0.10;lr", "a b", "it's", "$HOME", "", "\\", "*", "a\tb", "first\nsecond"}
	q, err := ShellQuote(args)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("/bin/sh", "-c", `printf '%s\0' `+q).Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if !slices.Equal(got, args) {
		t.Errorf("/bin/sh got %q, want %q", got, args)
	}
	if _, err := ShellQuote([]string{"a\x00b"}); err == nil {
		t.Error("an argument with NUL did not fail")
	}
}

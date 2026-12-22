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

package g0a

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

func TestWaitLog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := 0
		f := newFake(t).on("logs dravoip-x", func([]string) (string, string, error) {
			n++
			if n < 3 {
				return "", "starting\n", nil
			}
			return "", "starting\nStartup complete\n", nil
		})
		if err := WaitLog(t.Context(), f.runtime(), "dravoip-x", "Startup complete", 5*time.Second); err != nil || n != 3 {
			t.Errorf("WaitLog = %v after %d reads", err, n)
		}

		var log strings.Builder
		for i := range 30 {
			fmt.Fprintf(&log, "line %d\n", i)
		}
		// A container without a stream gets no podman logs after the wait.
		var late []time.Duration
		start := time.Now()
		f = newFake(t).on("logs dravoip-x", func([]string) (string, string, error) {
			if d := time.Since(start); d >= 500*time.Millisecond {
				late = append(late, d)
			}
			return log.String(), "", nil
		})
		err := WaitLog(t.Context(), f.runtime(), "dravoip-x", "Startup complete", 500*time.Millisecond)
		wantErr(t, err, "Startup complete", "line 10\n", "line 29")
		if len(late) > 0 {
			t.Errorf("podman logs at %v, after the 500ms wait", late)
		}
		if strings.Contains(err.Error(), "line 9\n") {
			t.Errorf("error has more than the last 20 lines:\n%v", err)
		}
	})
}

func TestWaitUA(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		grep := "exec dravoip-g0a-ua-a grep -qF >>>  /run/pjsua/stdout.log"
		alive := `exec dravoip-g0a-ua-a sh -c kill -0 "$(cat /run/pjsua/pjsua.pid)"`
		f := newFake(t).on(grep, fixed("", nil)).on(alive, fixed("", exit(1)))
		wantErr(t, WaitUA(t.Context(), f.runtime(), "dravoip-g0a-ua-a", time.Second), "pjsua is not running")

		f = newFake(t).on(grep, fixed("", nil)).on(alive, fixed("", nil))
		if err := WaitUA(t.Context(), f.runtime(), "dravoip-g0a-ua-a", time.Second); err != nil {
			t.Error(err)
		}

		// The last podman error says why, here a UA that died at startup.
		f = newFake(t).on(grep, fixed("", &containers.ExitError{Code: 125, Stderr: "container state improper"}))
		wantErr(t, WaitUA(t.Context(), f.runtime(), "dravoip-g0a-ua-a", 500*time.Millisecond), "menu prompt", "container state improper")
	})
}

func TestQuitUA(t *testing.T) {
	q := `exec dravoip-g0a-ua-a sh -c printf "q\n" > /run/pjsua/stdin`
	f := newFake(t).on(q, fixed("", errors.New("no fifo")))
	if _, err := QuitUA(t.Context(), f.runtime(), "dravoip-g0a-ua-a"); err == nil {
		t.Error("QuitUA ignored a failed q")
	}
	if len(f.calls()) != 1 {
		t.Errorf("calls %q, want only the q", f.calls())
	}

	f = newFake(t).on(q, fixed("", nil)).on("wait dravoip-g0a-ua-a", fixed("0\n", nil))
	if code, err := QuitUA(t.Context(), f.runtime(), "dravoip-g0a-ua-a"); err != nil || code != 0 {
		t.Errorf("QuitUA = %d, %v", code, err)
	}

	// A UA that does not exit: podman wait is killed and says only that.
	synctest.Test(t, func(t *testing.T) {
		quitWait = 100 * time.Millisecond
		t.Cleanup(func() { quitWait = 60 * time.Second })
		f := newFake(t).on(q, fixed("", nil)).hang("wait dravoip-g0a-ua-a")
		ok, err := within(2*time.Second, func() error {
			_, err := QuitUA(t.Context(), f.runtime(), "dravoip-g0a-ua-a")
			return err
		})
		if !ok {
			t.Fatal("QuitUA still waits")
		}
		wantErr(t, err, "dravoip-g0a-ua-a did not quit within 100ms", "signal: killed")
	})
}

func TestPollDeadline(t *testing.T) {
	// Ready only after the deadline.
	err := poll(t.Context(), 100*time.Millisecond, func(context.Context) (bool, error) {
		time.Sleep(200 * time.Millisecond) //nolint:forbidigo // slower than the poll's deadline
		return true, nil
	})
	wantErr(t, err, "not within 100ms")

	// Ready past a deadline whose timer has not run yet.
	err = poll(overdue{t.Context()}, 100*time.Millisecond, func(context.Context) (bool, error) {
		return true, nil
	})
	wantErr(t, err, "not within 100ms")
}

// overdue is a context whose deadline has passed but has not ended it, as
// on a process that gets no CPU.
type overdue struct{ context.Context }

func (overdue) Deadline() (time.Time, bool) { return time.Now().Add(-time.Second), true }

// TestStepsHang: a podman call that hangs ends with its step, and the error
// says that the step timed out, not that the run was canceled.
func TestStepsHang(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		quitWait = 200 * time.Millisecond
		t.Cleanup(func() { quitWait = 60 * time.Second })
		grep := "exec dravoip-x grep"
		for _, tc := range []struct {
			name string
			f    *fake
			step func(ctx context.Context, rt *containers.Runtime) error
			want string
		}{
			{"logs", newFake(t).hang("logs dravoip-x"), func(ctx context.Context, rt *containers.Runtime) error {
				return WaitLog(ctx, rt, "dravoip-x", "ready", 200*time.Millisecond)
			}, "not within 200ms"},
			{"grep", newFake(t).hang(grep), func(ctx context.Context, rt *containers.Runtime) error {
				return WaitUA(ctx, rt, "dravoip-x", 200*time.Millisecond)
			}, "not within 200ms"},
			{"kill -0", newFake(t).on(grep, fixed("", nil)).hang("exec dravoip-x sh -c kill"), func(ctx context.Context, rt *containers.Runtime) error {
				return WaitUA(ctx, rt, "dravoip-x", 200*time.Millisecond)
			}, "kill -0 check: not within 200ms"},
			{"q", newFake(t).hang("exec dravoip-x sh -c printf"), func(ctx context.Context, rt *containers.Runtime) error {
				_, err := QuitUA(ctx, rt, "dravoip-x")
				return err
			}, "dravoip-x did not quit within 200ms"},
		} {
			ok, err := within(2*time.Second, func() error { return tc.step(t.Context(), tc.f.runtime()) })
			if !ok || err == nil || !strings.Contains(err.Error(), tc.want) || errors.Is(err, context.Canceled) {
				t.Errorf("%s hangs: %v, returned %v; want %q", tc.name, err, ok, tc.want)
			}
			if !slices.ContainsFunc(tc.f.calls(), func(c string) bool { return strings.HasPrefix(c, "killed: ") }) {
				t.Errorf("%s: the hung call was not ended: %q", tc.name, tc.f.calls())
			}
		}

		// The run canceled while a step waits.
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(100*time.Millisecond, cancel)
		ok, err := within(2*time.Second, func() error {
			return WaitLog(ctx, newFake(t).hang("logs dravoip-x").runtime(), "dravoip-x", "ready", time.Minute)
		})
		if !ok || !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "not within") {
			t.Errorf("canceled WaitLog = %v, returned %v; want context.Canceled", err, ok)
		}
	})
}

// within runs f and reports whether it returned within d. A hung f is left
// to end with the test's context.
func within(d time.Duration, f func() error) (bool, error) {
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return true, err
	case <-time.After(d):
		return false, nil
	}
}

func TestUDPExchangeEndsWithTimeout(t *testing.T) {
	// A peer that never answers, and a stop that kills timeout alone.
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()
	port := strconv.Itoa(pc.LocalAddr().(*net.UDPAddr).Port)
	c := exec.Command("bash", "-c", udpExchange, "bash", "127.0.0.1", port, "ping")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Wait() }()
	timeout := childNamed(t, c.Process.Pid, "timeout")
	dd := childNamed(t, timeout, "dd")
	if err := syscall.Kill(timeout, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	gone(t, dd)
	if t.Failed() {
		_ = syscall.Kill(dd, syscall.SIGKILL)
	}
}

// childNamed waits for a child of pid that runs name and returns its pid.
func childNamed(t *testing.T, pid int, name string) int {
	t.Helper()
	p := strconv.Itoa(pid)
	for range 500 {
		b, _ := os.ReadFile("/proc/" + p + "/task/" + p + "/children")
		for _, f := range strings.Fields(string(b)) {
			argv, _ := os.ReadFile("/proc/" + f + "/cmdline")
			if strings.HasPrefix(string(argv), name+"\x00") {
				id, _ := strconv.Atoi(f)
				return id
			}
		}
		time.Sleep(10 * time.Millisecond) //nolint:forbidigo // poll interval
	}
	t.Fatalf("pid %d started no %s within 5 s", pid, name)
	return 0
}

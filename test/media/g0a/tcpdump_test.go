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
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// listening is tcpdump's ready line. Real tcpdump has its signal handlers set
// by then, so a fake that traps SIGINT installs its trap before it.
const listening = `echo "tcpdump: listening on fake0, link-type EN10MB (Ethernet), snapshot length 262144 bytes" >&2;`

func TestTcpdumpImmediateMode(t *testing.T) {
	args := DefaultTcpdump(&containers.Runtime{Name: "podman"}).Command("podman4").Args
	script := args[slices.Index(args, "-c")+1]
	if i := strings.Index(script, " --immediate-mode "); i < 0 || i > strings.Index(script, " -w -") {
		t.Errorf("tcpdump command %q, want --immediate-mode before -w -", script)
	}
	if !slices.Equal(args[:3], []string{"podman", "unshare", "--rootless-netns"}) {
		t.Errorf("capture command %q, want podman unshare --rootless-netns first", args)
	}
}

func TestTcpdumpInstance(t *testing.T) {
	rt := &containers.Runtime{Name: "podman"}
	runRoot := fmt.Sprintf("/run/user/%d/g0a", os.Getuid())
	if err := rt.UseInstance("/r", runRoot); err != nil {
		t.Fatal(err)
	}
	global := []string{"--root", "/r", "--runroot", runRoot}
	args := DefaultTcpdump(rt).Command("podman4").Args
	if want := slices.Concat([]string{"podman"}, global, []string{"unshare", "--rootless-netns"}); !slices.Equal(args[:len(want)], want) {
		t.Errorf("capture command %q, want it to start with %q", args, want)
	}
}

func TestDockerTcpdumpArgv(t *testing.T) {
	args := DockerTcpdump().Command("br-0123456789ab").Args
	want := []string{"sudo", "-n", "sh", "-c", `echo "pid $$" >&2; exec tcpdump -i "$1" --immediate-mode -B 16384 -s 0 -U -w -`, "sh", "br-0123456789ab"}
	if !slices.Equal(args, want) {
		t.Errorf("argv\n got %q\nwant %q", args, want)
	}
}

func TestTcpdumpFor(t *testing.T) {
	for _, tc := range []struct{ runtime, argv0 string }{{"podman", "podman"}, {"docker", "sudo"}} {
		if got := TcpdumpFor(&containers.Runtime{Name: tc.runtime}).Command("br0").Args[0]; got != tc.argv0 {
			t.Errorf("%s: tcpdump runs under %s, want %s", tc.runtime, got, tc.argv0)
		}
	}
}

// fakeSudo puts a sudo on PATH that logs its arguments and runs them, and a
// tcpdump that listens on $2 until SIGINT; with fail, sudo wants a password.
func fakeSudo(t *testing.T, fail bool) (sudo, log string) {
	t.Helper()
	bin := t.TempDir()
	sudo, log = filepath.Join(bin, "sudo"), filepath.Join(bin, "sudo.log")
	script := `#!/bin/sh
[ "$1" = -n ] || exit 2
shift
echo "$*" >> "$0.log"
exec "$@"
`
	if fail {
		script = "#!/bin/sh\necho 'sudo: a password is required' >&2\nexit 1\n"
	}
	tcpdump := `#!/bin/sh
trap 'echo "0 packets dropped by kernel" >&2; exit 0' INT
echo "tcpdump: listening on $2, link-type EN10MB (Ethernet)" >&2
while :; do sleep 0.01; done
`
	for f, b := range map[string]string{sudo: script, filepath.Join(bin, "tcpdump"): tcpdump} {
		if err := os.WriteFile(f, []byte(b), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return sudo, log
}

func TestDockerCaptureStop(t *testing.T) {
	sudo, log := fakeSudo(t, false)
	c, err := sudoTcpdump(sudo, 5*time.Second).Start(t.Context(), "br-0123456789ab", captureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	pid := c.PID()
	if res, err := c.Stop(); err != nil || !res.Signaled || !res.DropsKnown || res.ExitCode != 0 {
		t.Errorf("Stop = %+v, %v", res, err)
	}
	b, err := os.ReadFile(log)
	want := "sh -c " + tcpdumpScript + " sh br-0123456789ab\nkill -INT -- " + strconv.Itoa(pid) + "\n"
	if err != nil || string(b) != want {
		t.Errorf("sudo -n ran\n%s(%v), want\n%s", b, err, want)
	}
}

func TestDockerCaptureNoSudo(t *testing.T) {
	sudo, _ := fakeSudo(t, true)
	start := time.Now()
	c, err := sudoTcpdump(sudo, 5*time.Second).Start(t.Context(), "br-0123456789ab", captureDir(t))
	if c != nil || err == nil || !strings.Contains(err.Error(), "sudo") || time.Since(start) > 5*time.Second {
		t.Errorf("Start = %v after %v, want a sudo error at once", err, time.Since(start))
	}
}

func TestCaptureAbortStuck(t *testing.T) {
	// A wrapper that never listens and ignores SIGINT; the message must not
	// say where tcpdump runs, which differs between podman and docker.
	defer func(w time.Duration) { abortWait = w }(abortWait)
	abortWait = 100 * time.Millisecond
	pidFile := filepath.Join(t.TempDir(), "pid")
	td := fakeTcpdump(`trap '' INT; echo $$ > "$2"; exec sleep 30`, pidFile)
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, err := td.Start(ctx, "fake0", captureDir(t))
	if err == nil || !strings.Contains(err.Error(), "may still be running") || strings.Contains(err.Error(), "rootless") {
		t.Errorf("Start = %v, want a stuck wrapper that names no namespace", err)
	}
}

// fakeTcpdump runs script with sh in place of tcpdump; the bridge is $1 and
// args follow from $2, so paths never become shell text.
func fakeTcpdump(script string, args ...string) Tcpdump {
	return Tcpdump{
		Command: func(bridge string) *exec.Cmd {
			return exec.Command("sh", append([]string{"-c", script, "sh", bridge}, args...)...)
		},
		Interrupt: func(pid int) error { return syscall.Kill(pid, syscall.SIGINT) },
	}
}

func captureDir(t *testing.T) string {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "capture"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// gone fails unless pid has ended within a second. A killed orphan stays a
// zombie until the process that adopted it reaps it.
func gone(t *testing.T, pid int) {
	t.Helper()
	var state string
	for range 100 {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			return
		}
		s := string(b)
		if state = s[strings.LastIndex(s, ")")+2:][:1]; state == "Z" {
			return
		}
		time.Sleep(10 * time.Millisecond) //nolint:forbidigo // poll interval
	}
	t.Errorf("pid %d still runs, in state %s", pid, state)
}

func TestCaptureStop(t *testing.T) {
	dir := captureDir(t)
	td := fakeTcpdump(`trap 'echo "3 packets captured" >&2; echo "0 packets dropped by kernel" >&2; exit 0' INT
		echo "pid $$" >&2; printf abc;` + listening + `
		while :; do printf abc; sleep 0.01; done`)
	c, err := td.Start(t.Context(), "fake0", dir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Stop()
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || !res.DropsKnown || res.KernelDrops != 0 {
		t.Errorf("Stop = %+v", res)
	}
	b, err := os.ReadFile(filepath.Join(dir, "capture/bridge.pcap"))
	if err != nil || len(b) == 0 || !bytes.Equal(b, bytes.Repeat([]byte("abc"), len(b)/3)) {
		t.Errorf("bridge.pcap = %q, %v", b, err)
	}
	stderr, err := os.ReadFile(filepath.Join(dir, "capture/tcpdump.stderr"))
	if err != nil || !strings.Contains(string(stderr), "listening on fake0") || !strings.Contains(string(stderr), "0 packets dropped by kernel") {
		t.Errorf("tcpdump.stderr = %q, %v", stderr, err)
	}
	gone(t, c.PID())
}

// TestCaptureStopChild: as under podman unshare, the pid printed is not the
// command's, and Stop must signal the printed one.
func TestCaptureStopChild(t *testing.T) {
	td := fakeTcpdump(`sh -c "$2"; exit $?`, `trap 'echo "0 packets dropped by kernel" >&2; exit 0' INT
		echo "pid $$" >&2;`+listening+`while :; do sleep 0.01; done`)
	c, err := td.Start(t.Context(), "fake0", captureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		select {
		case <-c.Done():
		default:
			_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
		}
	})
	if c.PID() == c.cmd.Process.Pid {
		t.Fatalf("the fake printed its command's pid %d, want its child's", c.PID())
	}
	if _, err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	gone(t, c.PID())
}

func TestStartFilesNames(t *testing.T) {
	td := fakeTcpdump(`trap 'echo "0 packets dropped by kernel" >&2; exit 0' INT
		echo "pid $$" >&2; printf "$1";` + listening + `while :; do sleep 0.01; done`)
	dir := t.TempDir()
	pcap, stderr := filepath.Join(dir, "tap-lm-ua-1.pcap"), filepath.Join(dir, "tap-lm-ua-1.stderr")
	c, err := td.StartFiles(t.Context(), "lm-ua-1", pcap, stderr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(pcap); string(b) != "lm-ua-1" {
		t.Errorf("%s = %q, %v; want the interface's capture", pcap, b, err)
	}
	if b, err := os.ReadFile(stderr); !strings.Contains(string(b), "0 packets dropped by kernel") {
		t.Errorf("%s = %q, %v", stderr, b, err)
	}

	dir = captureDir(t)
	if c, err = td.Start(t.Context(), "fake0", dir); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"capture/bridge.pcap", "capture/tcpdump.stderr"} {
		if fi, err := os.Stat(filepath.Join(dir, f)); err != nil || fi.Size() == 0 {
			t.Errorf("Start did not write %s: %v", f, err)
		}
	}
}

func TestCaptureDropsUnknown(t *testing.T) {
	td := fakeTcpdump(`trap 'exit 0' INT; echo "pid $$" >&2;` + listening + `while :; do sleep 0.01; done`)
	c, err := td.Start(t.Context(), "fake0", captureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Stop()
	if err != nil || res.DropsKnown {
		t.Errorf("Stop = %+v, %v; want drops unknown", res, err)
	}
}

func TestCaptureOwnGroup(t *testing.T) {
	// A Ctrl-C goes to the terminal's foreground group, which is ours.
	td := fakeTcpdump(`trap 'exit 0' INT; echo "pid $$" >&2;` + listening + `while :; do sleep 0.01; done`)
	c, err := td.Start(t.Context(), "fake0", captureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	pgid, err := syscall.Getpgid(c.PID())
	if err != nil || pgid == syscall.Getpgrp() {
		t.Errorf("capture in process group %d (%v), the test's is %d", pgid, err, syscall.Getpgrp())
	}
	if _, err := c.Stop(); err != nil {
		t.Error(err)
	}
}

func TestCaptureSurvivor(t *testing.T) {
	// The printed pid is a child that ignores SIGINT and outlives the wrapper.
	// The pid is printed only once the child ignores SIGINT.
	ready := filepath.Join(t.TempDir(), "ready")
	td := fakeTcpdump(`(trap '' INT; : > "$2"; exec sleep 3) >/dev/null 2>&1 &
		while [ ! -e "$2" ]; do sleep 0.01; done; echo "pid $!" >&2;`+listening+`sleep 0.3`, ready)
	c, err := td.Start(t.Context(), "fake0", captureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(c.PID(), syscall.SIGKILL) })
	if _, err := c.Stop(); err == nil || !strings.Contains(err.Error(), "still exists") {
		t.Errorf("Stop error = %v, want tcpdump still exists", err)
	}
}

func TestCaptureExitedAnyway(t *testing.T) {
	// tcpdump exits on its own while the interrupt fails.
	td := fakeTcpdump(`echo "pid $$" >&2;` + listening + `sleep 0.2; echo "0 packets dropped by kernel" >&2`)
	td.Interrupt = func(int) error { return errors.New("kill: no such process") }
	c, err := td.Start(t.Context(), "fake0", captureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if res, err := c.Stop(); err != nil || !res.DropsKnown {
		t.Errorf("Stop = %+v, %v", res, err)
	}
}

func TestCaptureStopUnknownPID(t *testing.T) {
	// 0 is what a capture whose pid line never came holds; 1 is no valid one.
	for _, pid := range []int{0, 1} {
		var sent []int
		c := &Capture{pid: pid, done: make(chan struct{}), interrupt: func(p int) error { sent = append(sent, p); return nil }}
		start := time.Now()
		if _, err := c.Stop(); err == nil || len(sent) > 0 || time.Since(start) > time.Second {
			t.Errorf("pid %d: Stop = %v after signaling %v in %v; want an error at once and no signal", pid, err, sent, time.Since(start))
		}
	}
}

func TestSignalable(t *testing.T) {
	for pid, ok := range map[int]bool{0: false, -1: false, 1234: true, -1234: true} {
		if err := signalable(pid); (err == nil) != ok {
			t.Errorf("signalable(%d) = %v", pid, err)
		}
	}
	// Guarded before the command runs, and bounded in time.
	if err := killVia(time.Second, "true")(0); err == nil {
		t.Error("killVia(0) passed")
	}
	if err := killVia(time.Second, "true")(1234); err != nil {
		t.Error(err)
	}
	hung := filepath.Join(t.TempDir(), "podman")
	if err := os.WriteFile(hung, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := killVia(100*time.Millisecond, hung)(1234); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("killVia on a hung podman = %v after %v", err, time.Since(start))
	}
}

func TestKillViaOwnGroup(t *testing.T) {
	podman := filepath.Join(t.TempDir(), "podman")
	// Field 5 of /proc/<pid>/stat is the process group; the exit status 1
	// makes killVia return the output.
	if err := os.WriteFile(podman, []byte("#!/bin/sh\ncut -d\" \" -f5 /proc/$$/stat\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := killVia(5*time.Second, podman)(1234)
	if err == nil {
		t.Fatal("killVia passed")
	}
	if f := strings.Fields(err.Error()); f[len(f)-1] == strconv.Itoa(syscall.Getpgrp()) {
		t.Errorf("killVia's command runs in the caller's process group, where a terminal Ctrl-C reaches it: %v", err)
	}
}

func TestKillViaChildHoldsOutput(t *testing.T) {
	podman := filepath.Join(t.TempDir(), "podman")
	// A child that outlives the killed podman and keeps its output open. The
	// fake writes its pid, its group's since killVia gives it a group of
	// its own, so that cleanup can end the group, and marks when the child
	// runs: a run in which the kill came first proves nothing and fails.
	dir := t.TempDir()
	pgid, started := filepath.Join(dir, "pgid"), filepath.Join(dir, "started")
	script := "#!/bin/sh\necho $$ > \"$PGID_FILE\"\nsleep 30 &\n: > \"$STARTED_FILE\"\nexec sleep 30\n"
	if err := os.WriteFile(podman, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGID_FILE", pgid)
	t.Setenv("STARTED_FILE", started)
	t.Cleanup(func() {
		if b, err := os.ReadFile(pgid); err == nil {
			if id, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && id > 1 {
				_ = syscall.Kill(-id, syscall.SIGKILL)
			}
		}
	})
	const timeout = 2 * time.Second
	start := time.Now()
	err := killVia(timeout, podman)(1234)
	took := time.Since(start)
	if _, serr := os.Stat(started); serr != nil {
		t.Fatalf("the fake did not start its child within %v: %v", timeout, err)
	}
	if err == nil || took > timeout+containers.WaitDelay+2*time.Second {
		t.Errorf("killVia on a podman whose child holds its output = %v after %v", err, took)
	}
}

func TestCaptureWriteError(t *testing.T) {
	dir := captureDir(t)
	if err := os.Symlink("/dev/full", filepath.Join(dir, "capture/bridge.pcap")); err != nil {
		t.Fatal(err)
	}
	td := fakeTcpdump(`trap 'exit 0' INT; echo "pid $$" >&2;` + listening + `while :; do printf abc; sleep 0.01; done`)
	c, err := td.Start(t.Context(), "fake0", dir)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) //nolint:forbidigo // lets the fake hit the write error
	if _, err := c.Stop(); err == nil || !strings.Contains(err.Error(), "no space left on device") {
		t.Errorf("Stop error = %v, want the write error", err)
	}
}

func TestCaptureStderrWriteError(t *testing.T) {
	dir := captureDir(t)
	if err := os.Symlink("/dev/full", filepath.Join(dir, "capture/tcpdump.stderr")); err != nil {
		t.Fatal(err)
	}
	td := fakeTcpdump(`trap 'echo "0 packets dropped by kernel" >&2; exit 0' INT; echo "pid $$" >&2;` + listening + `while :; do sleep 0.01; done`)
	c, err := td.Start(t.Context(), "fake0", dir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Stop()
	if err == nil || !strings.Contains(err.Error(), "tcpdump.stderr: write") || !strings.Contains(err.Error(), "no space left on device") {
		t.Errorf("Stop error = %v, want the write error of tcpdump.stderr", err)
	}
	if !res.DropsKnown {
		t.Errorf("Stop = %+v; want the drops read from stderr all the same", res)
	}
}

// TestCaptureStderrLongLine has tcpdump print a line that ends the reading
// of its stderr, so that the drops after it are not kept.
func TestCaptureStderrLongLine(t *testing.T) {
	td := fakeTcpdump(`trap 'head -c 70000 /dev/zero >&2; echo >&2; echo "0 packets dropped by kernel" >&2; exit 0' INT
		echo "pid $$" >&2;` + listening + `while :; do sleep 0.01; done`)
	c, err := td.Start(t.Context(), "fake0", captureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Stop()
	if err == nil || !strings.Contains(err.Error(), "tcpdump.stderr: ") || !errors.Is(err, bufio.ErrTooLong) {
		t.Errorf("Stop = %+v, %v; want bufio.ErrTooLong for tcpdump.stderr", res, err)
	}
}

func TestCaptureEarlyExit(t *testing.T) {
	td := fakeTcpdump(`echo "pid $$" >&2; echo "tcpdump: $1: No such device exists" >&2; exit 1`)
	start := time.Now()
	_, err := td.Start(t.Context(), "fake0", captureDir(t))
	if err == nil || !strings.Contains(err.Error(), "tcpdump: fake0: No such device exists") {
		t.Errorf("Start error = %v", err)
	}
	// At once, not after the wait for listening.
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Start took %v", d)
	}
}

// A capture that listened and then exited has started. The rounds are there
// because select picks at random among the ready cases.
func TestCaptureExitAfterListening(t *testing.T) {
	c := &Capture{done: make(chan struct{})}
	close(c.done)
	started := make(chan error, 1)
	for range 100 {
		started <- nil
		if err := c.waitListening(t.Context(), started); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCaptureInterfaceGone(t *testing.T) {
	// Ignores SIGINT, so it is still up when Stop is called but exits on its own.
	td := fakeTcpdump(`trap '' INT; echo "pid $$" >&2;` + listening + `sleep 0.2
		echo "tcpdump: pcap_loop: The interface disappeared" >&2; exit 1`)
	c, err := td.Start(t.Context(), "fake0", captureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Stop()
	if err == nil || !strings.Contains(err.Error(), "pcap_loop: The interface disappeared") || res.ExitCode != 1 {
		t.Errorf("Stop = %+v, %v", res, err)
	}
}

// childPID returns a script that starts child in the background, as podman
// unshare runs its command in a child, and waits until child has written its
// pid; the script takes args as $2 and $3. sh ignores SIGINT in background
// jobs; env restores it, as a real child has it.
func childPID(t *testing.T, child string) (script string, args []string, pid func() int) {
	dir := t.TempDir()
	f, sh := filepath.Join(dir, "pid"), filepath.Join(dir, "child.sh")
	if err := os.WriteFile(sh, []byte("echo $$ > \"$1\"\n"+child+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	script = `env --default-signal=INT sh "$3" "$2" & while [ ! -s "$2" ]; do sleep 0.01; done; `
	return script, []string{f, sh}, func() int {
		b, err := os.ReadFile(f)
		n, err2 := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || err2 != nil {
			t.Fatal(err, err2)
		}
		return n
	}
}

func TestCaptureNoPID(t *testing.T) {
	// pid 0 would make a later kill hit Start's own process group.
	for _, first := range []string{"hello", "pid 0", "pid 1"} {
		script, args, pid := childPID(t, "exec sleep 30")
		td := fakeTcpdump(script+`echo "`+first+`" >&2;`+listening+` wait`, args...)
		start := time.Now()
		if _, err := td.Start(t.Context(), "fake0", captureDir(t)); err == nil || !strings.Contains(err.Error(), first) {
			t.Errorf("%s: Start error = %v", first, err)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s: Start took %v", first, d)
		}
		gone(t, pid())
	}
}

func TestCaptureCanceled(t *testing.T) {
	// No pid line comes, so the pid is unknown when the context ends.
	script, args, pid := childPID(t, `exec sleep 30`)
	var mu sync.Mutex
	var cmd *exec.Cmd
	var sent []int
	td := Tcpdump{
		Command: func(bridge string) *exec.Cmd {
			mu.Lock()
			defer mu.Unlock()
			cmd = exec.Command("sh", append([]string{"-c", script + "wait", "sh", bridge}, args...)...)
			return cmd
		},
		Interrupt: func(p int) error {
			mu.Lock()
			sent = append(sent, p)
			mu.Unlock()
			return syscall.Kill(p, syscall.SIGINT)
		},
	}
	// The context ends once the child has written its pid file.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for {
			if fi, err := os.Stat(args[0]); err == nil && fi.Size() > 0 {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	if c, err := td.Start(ctx, "fake0", captureDir(t)); c != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("Start = %v, %v", c, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []int{-cmd.Process.Pid}; !slices.Equal(sent, want) {
		t.Errorf("signaled %v, want only the wrapper's group %v", sent, want)
	}
	gone(t, pid())
}

// listeningTcpdump is the G0b form: the command is tcpdump itself, which
// prints no pid, and no Interrupt is given to call.
func listeningTcpdump(script string, args ...string) Tcpdump {
	td := fakeTcpdump(script, args...)
	td.Ready, td.Interrupt = ReadyListening, nil
	return td
}

// stdinTcpdump is the form of a capture on a lab VM: tcpdump stops when
// the command's stdin ends.
func stdinTcpdump(script string, args ...string) Tcpdump {
	td := fakeTcpdump(script, args...)
	td.Ready, td.Interrupt = ReadyStdin, nil
	return td
}

func TestReadyProtocols(t *testing.T) {
	stats := `trap 'echo "5 packets captured" >&2; echo "2 packets dropped by kernel" >&2; exit 0' INT;`
	loop := `while :; do printf abc; sleep 0.01; done`
	for name, td := range map[string]Tcpdump{
		// Each writes before it listens, as tcpdump writes the pcap header.
		"wrapper pid": fakeTcpdump(stats + `echo "pid $$" >&2; printf abc;` + listening + loop),
		"listening": listeningTcpdump(stats +
			`printf abc; echo "tcpdump: listening on $1, link-type EN10MB (Ethernet), snapshot length 262144 bytes" >&2;` + loop),
		// Stops at the end of its stdin, ignoring SIGINT.
		"stdin": stdinTcpdump(`trap '' INT; printf abc;` + listening +
			`cat >/dev/null; echo "5 packets captured" >&2; echo "2 packets dropped by kernel" >&2`),
	} {
		t.Run(name, func(t *testing.T) {
			dir := captureDir(t)
			c, err := td.Start(t.Context(), "lm-ua-1", dir)
			if err != nil {
				t.Fatal(err)
			}
			res, err := c.Stop()
			if err != nil || res.ExitCode != 0 || !res.DropsKnown || res.KernelDrops != 2 {
				t.Errorf("Stop = %+v, %v; want exit 0 and 2 drops", res, err)
			}
			b, err := os.ReadFile(filepath.Join(dir, "capture/bridge.pcap"))
			if err != nil || len(b) == 0 || !bytes.Equal(b, bytes.Repeat([]byte("abc"), len(b)/3)) {
				t.Errorf("bridge.pcap = %q, %v", b, err)
			}
		})
	}
}

func TestListeningIgnoresNoise(t *testing.T) {
	td := listeningTcpdump(`trap 'exit 0' INT; echo "pid 0" >&2
		echo "tcpdump: verbose output suppressed, use -v[v]... for full protocol decode" >&2;` +
		listening + `while :; do sleep 0.01; done`)
	c, err := td.Start(t.Context(), "fake0", captureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stop(); err != nil {
		t.Error(err)
	}
}

func TestExitBeforeReady(t *testing.T) {
	td := listeningTcpdump(`echo "tcpdump: $1: No such device exists" >&2; exit 1`)
	start := time.Now()
	if _, err := td.Start(t.Context(), "lm-x", captureDir(t)); err == nil || !strings.Contains(err.Error(), "tcpdump: lm-x: No such device exists") {
		t.Errorf("Start error = %v, want one with the stderr", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Start took %v", d)
	}
}

func TestTruncatedStats(t *testing.T) {
	td := listeningTcpdump(`trap 'echo "5 packets captured" >&2; exit 0' INT;` + listening + `while :; do sleep 0.01; done`)
	c, err := td.Start(t.Context(), "fake0", captureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if res, err := c.Stop(); err != nil || res.DropsKnown || res.KernelDrops != 0 {
		t.Errorf("Stop = %+v, %v; want drops unknown", res, err)
	}
}

func TestWrapperStillRequiresPID(t *testing.T) {
	td := fakeTcpdump(`trap 'exit 0' INT;` + listening + `while :; do sleep 0.01; done`)
	td.Ready = ReadyWrapperPID
	if c, err := td.Start(t.Context(), "fake0", captureDir(t)); c != nil || err == nil || !strings.Contains(err.Error(), "did not print its pid first") {
		t.Errorf("Start = %v, %v; want the missing pid refused", c, err)
	}
}

func TestListeningAbort(t *testing.T) {
	// Never listens; the abort must reach the process the capture started,
	// as there is no Interrupt to call, and be SIGINT: sudo does not pass
	// SIGKILL on, which would leave tcpdump running as root.
	dir := t.TempDir()
	pidFile, gotINT := filepath.Join(dir, "pid"), filepath.Join(dir, "int")
	td := listeningTcpdump(`echo $$ > "$2"; trap ': > "$3"; exit 0' INT; while :; do sleep 0.01; done`, pidFile, gotINT)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if c, err := td.Start(ctx, "fake0", captureDir(t)); c != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Start = %v, %v", c, err)
	}
	b, err := os.ReadFile(pidFile)
	pid, err2 := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || err2 != nil {
		t.Fatal(err, err2)
	}
	gone(t, pid)
	if _, err := os.Stat(gotINT); err != nil {
		t.Errorf("the aborted capture got no SIGINT: %v", err)
	}
}

func TestStdinAbort(t *testing.T) {
	// Never listens; the abort must close its stdin, as a signal to the
	// local ssh would not reach tcpdump on the VM.
	dir := t.TempDir()
	pidFile, gotEOF := filepath.Join(dir, "pid"), filepath.Join(dir, "eof")
	td := stdinTcpdump(`echo $$ > "$2"; trap '' INT; cat >/dev/null; : > "$3"`, pidFile, gotEOF)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if c, err := td.Start(ctx, "fake0", captureDir(t)); c != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Start = %v, %v", c, err)
	}
	b, err := os.ReadFile(pidFile)
	pid, err2 := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || err2 != nil {
		t.Fatal(err, err2)
	}
	gone(t, pid)
	if _, err := os.Stat(gotEOF); err != nil {
		t.Errorf("the aborted capture saw no end of its stdin: %v", err)
	}
}

// LastWrite is when the pcap's last bytes reached this host, by its own
// clock: here bytes the stand-in writes after its stdin ends.
func TestLastWrite(t *testing.T) {
	td := stdinTcpdump(`printf abc;` + listening + `cat >/dev/null; printf def`)
	c, err := td.Start(t.Context(), "fake0", captureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	stop := time.Now()
	if _, err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	stopped := time.Now()
	if at := c.LastWrite(); at.Before(stop) || at.After(stopped) {
		t.Errorf("LastWrite = %v, want between the stop at %v and its return at %v", at, stop, stopped)
	}
}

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
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// captureWait bounds the wait for tcpdump to listen and to exit.
const captureWait = 10 * time.Second

// Tcpdump starts and interrupts the capture. Tests replace both.
type Tcpdump struct {
	// Command must print "pid <tcpdump's pid>" as the first stderr line.
	Command   func(bridge string) *exec.Cmd
	Interrupt func(pid int) error
}

// DefaultTcpdump captures a rootless podman bridge from inside the rootless
// network namespace. tcpdump runs there as a subuid, so only a kill from
// inside the user namespace reaches it.
func DefaultTcpdump() Tcpdump {
	return Tcpdump{
		Command: func(bridge string) *exec.Cmd {
			// No -p: the bridge hands us forwarded unicast only in promiscuous mode.
			return exec.Command("podman", "unshare", "--rootless-netns", "sh", "-c",
				`echo "pid $$" >&2; exec tcpdump -i "$1" -s 0 -U -w -`, "sh", bridge)
		},
		Interrupt: func(pid int) error {
			return exec.Command("podman", "unshare", "kill", "-INT", strconv.Itoa(pid)).Run()
		},
	}
}

// Capture is a running tcpdump.
type Capture struct {
	interrupt func(int) error
	cmd       *exec.Cmd
	done      chan struct{} // closed once the command is reaped
	mu        sync.Mutex
	pid       int
	stderr    strings.Builder
}

// StopResult is how a capture ended.
type StopResult struct {
	ExitCode, KernelDrops int
	DropsKnown            bool // false when tcpdump printed no count
	Stderr                string
}

// Start captures bridge into dir/capture/bridge.pcap, which readers can follow
// as it grows, and returns once tcpdump is listening.
func (td Tcpdump) Start(ctx context.Context, bridge, dir string) (*Capture, error) {
	pcap, err := os.Create(filepath.Join(dir, "capture/bridge.pcap"))
	if err != nil {
		return nil, err
	}
	errFile, err := os.Create(filepath.Join(dir, "capture/tcpdump.stderr"))
	if err != nil {
		_ = pcap.Close()
		return nil, err
	}
	c := &Capture{interrupt: td.Interrupt, cmd: td.Command(bridge), done: make(chan struct{})}
	stdout, err1 := c.cmd.StdoutPipe()
	stderr, err2 := c.cmd.StderrPipe()
	err = errors.Join(err1, err2)
	if err == nil {
		err = c.cmd.Start()
	}
	if err != nil {
		return nil, errors.Join(err, pcap.Close(), errFile.Close())
	}

	started := make(chan error, 1)
	var wg sync.WaitGroup
	// Not tcpdump -w FILE: AppArmor keeps the host's tcpdump out of $HOME.
	// Hiding ReadFrom makes each read a plain write, with no buffering.
	wg.Go(func() { _, _ = io.Copy(struct{ io.Writer }{pcap}, stdout) })
	wg.Go(func() { c.readErr(stderr, errFile, started) })
	go func() {
		wg.Wait()
		_ = c.cmd.Wait() // the exit code is read from ProcessState
		_ = pcap.Close()
		_ = errFile.Close()
		close(c.done)
	}()

	timer := time.NewTimer(captureWait)
	defer timer.Stop()
	select {
	case err := <-started:
		return c, err
	case <-timer.C:
		return nil, fmt.Errorf("tcpdump not listening after %v; its wrapper (pid %d) is left running:\n%s",
			captureWait, c.cmd.Process.Pid, c.stderrText())
	case <-ctx.Done():
		return nil, fmt.Errorf("tcpdump not listening: %w; its wrapper (pid %d) is left running", ctx.Err(), c.cmd.Process.Pid)
	}
}

// readErr keeps stderr, takes tcpdump's pid from the first line and reports
// on started once tcpdump is listening.
func (c *Capture) readErr(r io.Reader, w io.Writer, started chan<- error) {
	sc := bufio.NewScanner(r)
	for first, reported := true, false; sc.Scan(); first = false {
		l := sc.Text()
		_, _ = fmt.Fprintln(w, l)
		c.mu.Lock()
		c.stderr.WriteString(l + "\n")
		c.mu.Unlock()
		if v, ok := strings.CutPrefix(l, "pid "); first && ok {
			if pid, err := strconv.Atoi(v); err == nil && pid > 1 {
				c.mu.Lock()
				c.pid = pid
				c.mu.Unlock()
			}
		}
		// tcpdump prints "tcpdump: listening on <interface>, ...". Without a
		// pid first, Stop would have nothing to signal, so Start waits on.
		if !reported && c.PID() > 1 && strings.Contains(l, "listening on ") {
			started <- nil
			reported = true
		}
	}
	_, _ = io.Copy(io.Discard, r)
}

func (c *Capture) stderrText() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stderr.String()
}

// PID is tcpdump's pid, as it printed it.
func (c *Capture) PID() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pid
}

var kernelDrops = regexp.MustCompile(`(?m)^(\d+) packets? dropped by kernel$`)

// Stop interrupts tcpdump and waits for it to print its counts and exit. It
// never sends SIGKILL: a tcpdump that does not
// exit is left for a person to look at.
func (c *Capture) Stop() (StopResult, error) {
	pid := c.PID()
	select {
	case <-c.done:
	default:
		if err := c.interrupt(pid); err != nil {
			return StopResult{}, fmt.Errorf("interrupt tcpdump (pid %d): %w", pid, err)
		}
	}
	select {
	case <-c.done:
	case <-time.After(captureWait):
		return StopResult{}, fmt.Errorf("tcpdump (pid %d) still running %v after SIGINT", pid, captureWait)
	}
	res := StopResult{ExitCode: c.cmd.ProcessState.ExitCode(), Stderr: c.stderrText()}
	if m := kernelDrops.FindStringSubmatch(res.Stderr); m != nil {
		res.KernelDrops, _ = strconv.Atoi(m[1])
		res.DropsKnown = true
	}
	return res, nil
}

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
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// captureWait bounds the wait for tcpdump to listen, to exit, and for each
// interrupt.
const captureWait = 10 * time.Second

// abortWait bounds how long abort waits for a capture that did not start;
// a variable for tests.
var abortWait = captureWait

// ReadyProtocol is how a capture command shows it listens and how it is
// stopped.
type ReadyProtocol int

const (
	// ReadyWrapperPID: a wrapper prints "pid <tcpdump's pid>" first, and
	// Interrupt stops that pid.
	ReadyWrapperPID ReadyProtocol = iota
	// ReadyListening: the command is tcpdump, perhaps under sudo. Its first
	// "listening on " line is ready, and SIGINT to the command stops it.
	ReadyListening
	// ReadyStdin: as ReadyListening, but the command stops tcpdump when its
	// stdin ends, as a capture's wrapper on a lab VM does: a signal to ssh
	// would not reach tcpdump there.
	ReadyStdin
)

// Tcpdump starts and interrupts the capture. Tests replace both.
type Tcpdump struct {
	// Command must print "pid <tcpdump's pid>" as the first stderr line
	// under ReadyWrapperPID.
	Command func(iface string) *exec.Cmd
	// Interrupt sends SIGINT to pid, or to process group -pid when pid is
	// negative. Only ReadyWrapperPID uses it.
	Interrupt func(pid int) error
	Ready     ReadyProtocol
}

// tcpdumpScript prints its pid and becomes tcpdump on bridge $1.
// No -p: the bridge hands us forwarded unicast only in promiscuous mode.
// --immediate-mode: otherwise packets still in the kernel's buffer block at
// SIGINT are neither written nor counted as dropped.
const tcpdumpScript = `echo "pid $$" >&2; exec tcpdump -i "$1" --immediate-mode -B 16384 -s 0 -U -w -`

// DefaultTcpdump captures a rootless podman bridge from inside the rootless
// network namespace of rt's libpod instance.
func DefaultTcpdump(rt *containers.Runtime) Tcpdump {
	return Tcpdump{
		Command: func(bridge string) *exec.Cmd {
			argv := rt.Argv("unshare", "--rootless-netns", "sh", "-c", tcpdumpScript, "sh", bridge)
			return exec.Command(argv[0], argv[1:]...)
		},
		Interrupt: interrupt,
	}
}

// interrupt sends SIGINT itself. tcpdump runs as a subuid of the user
// namespace this user owns, so the kernel lets it through; a kill run by
// podman unshare has AppArmor's podman label, which Ubuntu's tcpdump
// profile refuses.
func interrupt(pid int) error {
	if err := signalable(pid); err != nil {
		return err
	}
	return syscall.Kill(pid, syscall.SIGINT)
}

// DockerTcpdump captures a docker bridge, which is on the host, as root.
// sudo -n fails at once where it would ask for a password.
func DockerTcpdump() Tcpdump { return sudoTcpdump("sudo", captureWait) }

// TcpdumpFor is the Tcpdump for the bridges of rt: DockerTcpdump for docker,
// DefaultTcpdump for podman.
func TcpdumpFor(rt *containers.Runtime) Tcpdump {
	if rt.Name == "docker" {
		return DockerTcpdump()
	}
	return DefaultTcpdump(rt)
}

func sudoTcpdump(sudo string, timeout time.Duration) Tcpdump {
	return Tcpdump{
		Command: func(bridge string) *exec.Cmd {
			return exec.Command(sudo, "-n", "sh", "-c", tcpdumpScript, "sh", bridge)
		},
		Interrupt: killVia(timeout, sudo, "-n"),
	}
}

// killVia sends SIGINT with kill run by the command prefix names.
func killVia(timeout time.Duration, prefix ...string) func(int) error {
	return func(pid int) error {
		if err := signalable(pid); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		c := exec.CommandContext(ctx, prefix[0], slices.Concat(prefix[1:], []string{"kill", "-INT", "--", strconv.Itoa(pid)})...)
		// A group of its own, as for containers.New's podman: a second
		// terminal Ctrl-C must not kill the stop of the capture.
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		// As for containers.New's podman: a child holding the output is cut off.
		c.WaitDelay = containers.WaitDelay
		out, err := c.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, bytes.TrimSpace(out))
		}
		return nil
	}
}

// signalable refuses the pids kill(2) takes as the caller's own process group
// and as every process.
func signalable(pid int) error {
	if pid == 0 || pid == -1 {
		return fmt.Errorf("refusing to signal pid %d", pid)
	}
	return nil
}

// Capture is a running tcpdump.
type Capture struct {
	interrupt  func(int) error
	ready      ReadyProtocol
	cmd        *exec.Cmd
	stdin      io.WriteCloser // under ReadyStdin
	out        *pcapWriter
	pcapPath   string
	errPath    string
	done       chan struct{} // closed once the command is reaped
	writeErr   error         // set before done is closed, as is errFileErr
	errFileErr error
	mu         sync.Mutex
	pid        int
	stderr     strings.Builder
}

// StopResult is how a capture ended.
type StopResult struct {
	ExitCode, KernelDrops int
	DropsKnown            bool // false when tcpdump printed no count
	Signaled              bool // false when tcpdump had exited first
	Stderr                string
}

// pcapWriter writes each read straight to the file, with no buffering. After
// a failed write it keeps the error and discards the rest, so that tcpdump
// never blocks on a full pipe and still stops on SIGINT.
type pcapWriter struct {
	f    *os.File
	err  error
	mu   sync.Mutex
	last time.Time // when the last bytes came
}

func (w *pcapWriter) Write(p []byte) (int, error) {
	if w.err == nil {
		_, w.err = w.f.Write(p)
	}
	w.mu.Lock()
	w.last = time.Now()
	w.mu.Unlock()
	return len(p), nil
}

// Start captures bridge into dir/capture/bridge.pcap, with its stderr in
// dir/capture/tcpdump.stderr.
func (td Tcpdump) Start(ctx context.Context, bridge, dir string) (*Capture, error) {
	return td.StartFiles(ctx, bridge, filepath.Join(dir, "capture/bridge.pcap"), filepath.Join(dir, "capture/tcpdump.stderr"))
}

// StartFiles captures iface into pcapPath, which readers can follow as it
// grows, keeps tcpdump's stderr in stderrPath, and returns once tcpdump is
// listening. When tcpdump does not get there, StartFiles ends it again
// before it returns.
func (td Tcpdump) StartFiles(ctx context.Context, iface, pcapPath, stderrPath string) (*Capture, error) {
	pcap, err := os.Create(pcapPath)
	if err != nil {
		return nil, err
	}
	errFile, err := os.Create(stderrPath)
	if err != nil {
		_ = pcap.Close()
		return nil, err
	}
	c := &Capture{interrupt: td.Interrupt, ready: td.Ready, cmd: td.Command(iface), done: make(chan struct{}), pcapPath: pcapPath, errPath: stderrPath}
	// A group of its own: a Ctrl-C at the terminal does not reach tcpdump
	// before down stops it, and a failed start can end the wrapper's child.
	if c.cmd.SysProcAttr == nil {
		c.cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.cmd.SysProcAttr.Setpgid, c.cmd.SysProcAttr.Pgid = true, 0
	stdout, err1 := c.cmd.StdoutPipe()
	stderr, err2 := c.cmd.StderrPipe()
	var err3 error
	if c.ready == ReadyStdin {
		c.stdin, err3 = c.cmd.StdinPipe()
	}
	err = errors.Join(err1, err2, err3)
	if err == nil {
		err = c.cmd.Start()
	}
	if err != nil {
		return nil, errors.Join(err, pcap.Close(), errFile.Close())
	}

	started := make(chan error, 1)
	w := &pcapWriter{f: pcap}
	c.out = w
	var wg sync.WaitGroup
	// Not tcpdump -w FILE: tcpdump opens FILE only after dropping to its own
	// user, a subuid here, and the host's AppArmor profile denies it the
	// hidden directories under $HOME.
	wg.Go(func() { _, _ = io.Copy(w, stdout) })
	var errWrite error
	wg.Go(func() { errWrite = c.readErr(stderr, errFile, started) })
	go func() {
		wg.Wait()
		_ = c.cmd.Wait() // the exit code is read from ProcessState
		c.writeErr = errors.Join(w.err, pcap.Close())
		c.errFileErr = errors.Join(errWrite, errFile.Close())
		close(c.done)
	}()

	if err := c.waitListening(ctx, started); err != nil {
		return nil, errors.Join(err, c.abort())
	}
	return c, nil
}

// waitListening returns nil once tcpdump is listening, even if it has exited
// since. readErr reports on started.
func (c *Capture) waitListening(ctx context.Context, started <-chan error) error {
	timer := time.NewTimer(captureWait)
	defer timer.Stop()
	select {
	case err := <-started:
		return err
	case <-c.done:
		// readErr has ended, so started has its report, if there is one.
		select {
		case err := <-started:
			return err
		default:
			return fmt.Errorf("tcpdump exited before listening:\n%s", c.stderrText())
		}
	case <-timer.C:
		return fmt.Errorf("tcpdump not listening after %v:\n%s", captureWait, c.stderrText())
	case <-ctx.Done():
		return fmt.Errorf("tcpdump not listening: %w", ctx.Err())
	}
}

// abort ends a capture that did not start. Under ReadyWrapperPID it signals
// the wrapper's whole process group, since the wrapper's child, which is
// tcpdump, outlives the wrapper and its pid may not be known.
func (c *Capture) abort() error {
	select {
	case <-c.done: // a reaped wrapper's pid may be reused
		return nil
	default:
	}
	pid := c.cmd.Process.Pid
	var err error
	if c.ready == ReadyWrapperPID {
		err = c.signal(-pid)
	} else {
		err = c.stop()
	}
	select {
	case <-c.done:
		return nil
	case <-time.After(abortWait):
		return fmt.Errorf("capture command (pid %d) still running %v after SIGINT (%v); a tcpdump may still be running",
			pid, abortWait, err)
	}
}

// stop asks the command the capture started to stop tcpdump.
func (c *Capture) stop() error {
	if c.ready == ReadyStdin {
		return c.stdin.Close()
	}
	return c.cmd.Process.Signal(syscall.SIGINT)
}

func (c *Capture) signal(pid int) error {
	if err := signalable(pid); err != nil {
		return err
	}
	return c.interrupt(pid)
}

// readErr keeps stderr and reports on started whether tcpdump got to
// listening, under ReadyWrapperPID with its pid on the first line. It
// returns the first error writing to w, after which it stops writing, and
// the error that ended the reading, such as a line too long for the scanner.
func (c *Capture) readErr(r io.Reader, w io.Writer, started chan<- error) error {
	var werr error
	sc := bufio.NewScanner(r)
	for first, reported := true, false; sc.Scan(); first = false {
		l := sc.Text()
		if werr == nil {
			_, werr = fmt.Fprintln(w, l)
		}
		c.mu.Lock()
		c.stderr.WriteString(l + "\n")
		c.mu.Unlock()
		if first && c.ready == ReadyWrapperPID {
			v, ok := strings.CutPrefix(l, "pid ")
			pid, err := strconv.Atoi(v)
			if !ok || err != nil || pid <= 1 {
				started <- fmt.Errorf("tcpdump wrapper did not print its pid first: %q", l)
				reported = true
				continue
			}
			c.mu.Lock()
			c.pid = pid
			c.mu.Unlock()
		}
		// tcpdump prints "tcpdump: listening on <interface>, ...".
		if !reported && strings.Contains(l, "listening on ") {
			started <- nil
			reported = true
		}
	}
	_, _ = io.Copy(io.Discard, r)
	return errors.Join(werr, sc.Err())
}

func (c *Capture) stderrText() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stderr.String()
}

// Done is closed once tcpdump's wrapper has exited and its output is in.
func (c *Capture) Done() <-chan struct{} { return c.done }

// LastWrite is when the last bytes of the pcap reached this host, by its
// clock.
func (c *Capture) LastWrite() time.Time {
	c.out.mu.Lock()
	defer c.out.mu.Unlock()
	return c.out.last
}

// PID is tcpdump's pid, as its wrapper printed it; 0 under the other
// protocols.
func (c *Capture) PID() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pid
}

var kernelDrops = regexp.MustCompile(`(?m)^(\d+) packets? dropped by kernel$`)

// Stop interrupts tcpdump, waits for it to print its counts and exit, and
// checks that it is gone. It never sends SIGKILL: a tcpdump that does not
// exit is left for a person to look at. Under ReadyWrapperPID it signals only
// the pid the wrapper printed. Under ReadyListening it signals the command it
// started, which is gone once reaped, and under ReadyStdin it closes that
// command's stdin.
func (c *Capture) Stop() (StopResult, error) {
	var res StopResult
	var errs []error
	var err error
	if c.ready != ReadyWrapperPID {
		if res.Signaled, err = c.interruptWait(c.cmd.Process.Pid, c.stop); err != nil {
			return res, err
		}
	} else {
		pid := c.PID()
		if pid <= 1 {
			return StopResult{}, errors.New("tcpdump's pid is not known; not signaling anything")
		}
		if res.Signaled, err = c.interruptWait(pid, func() error { return c.signal(pid) }); err != nil {
			return res, err
		}
		// EPERM is a live tcpdump of another uid: root under docker, under
		// podman one outside our user namespace.
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			errs = append(errs, fmt.Errorf("tcpdump (pid %d) still exists after its wrapper exited: %v", pid, err))
		}
	}
	res.ExitCode, res.Stderr = c.cmd.ProcessState.ExitCode(), c.stderrText()
	if m := kernelDrops.FindStringSubmatch(res.Stderr); m != nil {
		res.KernelDrops, _ = strconv.Atoi(m[1])
		res.DropsKnown = true
	}
	if c.writeErr != nil {
		errs = append(errs, fmt.Errorf("writing %s: %w", c.pcapPath, c.writeErr))
	}
	if c.errFileErr != nil {
		errs = append(errs, fmt.Errorf("writing %s: %w", c.errPath, c.errFileErr))
	}
	if res.ExitCode != 0 {
		errs = append(errs, fmt.Errorf("tcpdump exited with %d:\n%s", res.ExitCode, res.Stderr))
	}
	return res, errors.Join(errs...)
}

// interruptWait calls send unless the command is reaped already, then waits
// for it to be reaped. It reports whether send was called and succeeded.
func (c *Capture) interruptWait(pid int, send func() error) (bool, error) {
	var err error
	signaled := false
	select {
	case <-c.done:
	default:
		err = send()
		signaled = err == nil
	}
	select {
	case <-c.done:
		// A failed interrupt is no error if tcpdump has exited anyway.
		return signaled, nil
	case <-time.After(captureWait):
		if err != nil {
			return signaled, fmt.Errorf("interrupt tcpdump (pid %d): %w", pid, err)
		}
		return signaled, fmt.Errorf("tcpdump (pid %d) still running %v after SIGINT", pid, captureWait)
	}
}

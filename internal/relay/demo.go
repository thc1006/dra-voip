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

package relay

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/internal/files"
)

// rtpengine is RTPengine in the relay's image; a seam for tests.
var rtpengine = "rtpengine"

// backendWait bounds how long RTPengine may take to listen on relayBackend.
const backendWait = 10 * time.Second

// stopWait is how long RTPengine has to exit after SIGTERM.
const stopWait = 5 * time.Second

// copyWait bounds the wait for RTPengine's last output once it has exited.
const copyWait = time.Second

// maxLine is where copyLines cuts a line, longer than a UDP datagram.
const maxLine = 64 << 10

// rtpengineArgs is RTPengine's fixed argv for e, after the binary. A
// decoded endpoint.json has its addresses in canonical form.
func rtpengineArgs(e files.Endpoint) []string {
	return []string{"--config-file=none", "--foreground", "--log-stderr", "--table=-1",
		"--interface=" + e.LocalIP + "!" + e.AdvertisedIP,
		fmt.Sprintf("--port-min=%d", e.MediaFirst), fmt.Sprintf("--port-max=%d", e.MediaLast),
		fmt.Sprintf("--listen-tcp-ng=127.0.0.1:%d", e.RelayBackend.Port)}
}

// DemoMedia runs RTPengine for e as a child, connects to its TCP NG
// listener and runs the gate on it, until ctx ends or a part fails. It
// stops RTPengine and closes gate before it returns. This is the demo's
// media: the relay never sent ConfirmStart, so the block stays Starting.
func DemoMedia(ctx context.Context, e files.Endpoint, gate *net.UDPConn, log *slog.Logger) error {
	defer func() { _ = gate.Close() }()
	rtp, err := startRTPengine(e)
	if err != nil {
		return err
	}
	defer rtp.stop(log)

	backend, err := dialBackend(ctx, e.RelayBackend.Port, rtp.exited)
	if errors.Is(err, errExited) {
		return fmt.Errorf("%w: %v", err, rtp.err)
	}
	if err != nil {
		return err
	}
	defer func() { _ = backend.Close() }()
	gated := make(chan error, 1)
	go func() { gated <- Gate(gate, backend, log) }()
	select {
	case <-ctx.Done():
		return nil
	case <-rtp.exited:
		return fmt.Errorf("rtpengine exited: %v", rtp.err)
	case err := <-gated:
		return err
	}
}

// child is RTPengine running as the relay's child.
type child struct {
	cmd    *exec.Cmd
	exited chan struct{} // closed once it has exited
	err    error         // how it exited, set before exited closes
	copied chan struct{} // closed once its output is copied
}

// startRTPengine starts RTPengine for e with its fixed argv, not through
// a shell. It copies RTPengine's output to os.Stderr, where the relay logs.
func startRTPengine(e files.Endpoint) (*child, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	c := &child{cmd: exec.Command(rtpengine, rtpengineArgs(e)...), exited: make(chan struct{}), copied: make(chan struct{})}
	c.cmd.Stdout, c.cmd.Stderr = w, w
	err = c.cmd.Start()
	_ = w.Close()
	if err != nil {
		_ = r.Close()
		return nil, err
	}
	go copyLines(os.Stderr, r, c.copied)
	go func() {
		c.err = c.cmd.Wait()
		close(c.exited)
	}()
	return c, nil
}

// copyLines copies r to w with one Write for each line, then closes r and
// done. It reads on after a failed Write, so that RTPengine keeps its reader.
// But when nobody reads os.Stderr, Go's SIGPIPE rule for it ends the relay on
// the Write, and RTPengine with it.
func copyLines(w io.Writer, r io.ReadCloser, done chan<- struct{}) {
	defer close(done)
	defer func() { _ = r.Close() }()
	b := bufio.NewReaderSize(r, maxLine)
	for {
		line, err := b.ReadSlice('\n')
		if len(line) > 0 {
			if err != nil {
				line = append(line, '\n')
			}
			_, _ = w.Write(line)
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return
		}
	}
}

// versionWait bounds rtpengine --version; a seam for tests.
var versionWait = 10 * time.Second

// fixedRelease is the first RTPengine release with the whole CVE-2025-53399 fix.
var fixedRelease = []int{13, 4, 1, 1}

// rtpengineRelease reads mr13.4.1.1, or 13.4.1.1 at the start of a Debian version.
var rtpengineRelease = regexp.MustCompile(`^(?:\d+:)?(?:mr)?(\d{1,9})\.(\d{1,9})\.(\d{1,9})\.(\d{1,9})`)

// CheckRTPengine refuses an RTPengine older than fixedRelease, or whose
// version names no release, unless its version is accept. It also refuses
// one whose --version does not end within versionWait.
func CheckRTPengine(ctx context.Context, accept string) error {
	ctx, cancel := context.WithTimeout(ctx, versionWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, rtpengine, "--config-file=none", "--version")
	// A child that keeps the output open must not hold the check.
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("rtpengine --version: no answer within %v", versionWait)
		}
		return fmt.Errorf("rtpengine --version: %w: %q", err, out)
	}
	line, _, _ := strings.Cut(string(out), "\n")
	version, _, _ := strings.Cut(strings.TrimSpace(strings.TrimPrefix(line, "Version:")), " ")
	if accept != "" && version == accept {
		return nil
	}
	if m := rtpengineRelease.FindStringSubmatch(version); m != nil {
		v := make([]int, len(fixedRelease))
		for i := range v {
			v[i], _ = strconv.Atoi(m[i+1]) // at most 9 digits
		}
		if slices.Compare(v, fixedRelease) >= 0 {
			return nil
		}
	}
	return fmt.Errorf("rtpengine %q: CVE-2025-53399 is fixed from mr13.4.1.1 on", version)
}

var errExited = errors.New("rtpengine exited before it listened")

// dialBackend connects to RTPengine's TCP NG listener once it listens.
func dialBackend(ctx context.Context, port int64, exited <-chan struct{}) (net.Conn, error) {
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	end := time.Now().Add(backendWait)
	for {
		c, err := net.DialTimeout("tcp4", addr, time.Second)
		if err == nil {
			return c, nil
		}
		if time.Now().After(end) {
			return nil, fmt.Errorf("rtpengine did not listen on %s: %w", addr, err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-exited:
			return nil, errExited
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// stop ends RTPengine: SIGTERM, then SIGKILL after stopWait. Its output is
// copied when stop returns, or copyWait has passed.
func (c *child) stop(log *slog.Logger) {
	if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		log.Warn("signal rtpengine", "err", err)
	}
	select {
	case <-c.exited:
	case <-time.After(stopWait):
		_ = c.cmd.Process.Kill()
		<-c.exited
	}
	// A process that RTPengine started may still hold the pipe.
	select {
	case <-c.copied:
	case <-time.After(copyWait):
	}
}

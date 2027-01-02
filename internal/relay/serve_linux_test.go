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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/internal/sockdiag"
)

const (
	confirmLine  = `{"v":2,"op":"ConfirmStart","epoch":"` + epoch + `"}` + "\n"
	readyLine    = `{"v":2,"op":"ReadyToRegister","epoch":"` + epoch + `"}` + "\n"
	drainingLine = `{"v":2,"op":"ReportDraining","epoch":"` + epoch + `"}` + "\n"
	// The seal of an empty journal, and the fake RTPengine's empty list.
	drainedLine = `{"v":2,"op":"ReportDrainComplete","epoch":"` + epoch + `","seq":1,` +
		`"digest":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855","answer":"d5:callsle6:result2:oke"}` + "\n"
	checkedLine = `msg="rtpengine passed its checks" epoch=` + epoch + "\n"
)

// authorized returns a client of protocol 2 that holds an epoch from the
// node the test plays, which wrote pushes before its OK.
func authorized(t *testing.T, pushes ...authority.Push) (*Client, *net.UnixListener, *net.UnixConn, *bufio.Reader) {
	t.Helper()
	c, l := rawNode(t, 2)
	done := call(c, authority.Request{Op: authority.OpAuthorizeStart})
	conn, r := accept(t, l)
	answer(t, conn, r, authority.OK, pushes...)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return c, l, conn, r
}

// serve runs Serve for e on c with the test binary as RTPengine, and
// returns the file of RTPengine's starts.
func serve(t *testing.T, ctx context.Context, c *Client, e files.Endpoint, log io.Writer) (string, <-chan error) {
	t.Helper()
	return serveGate(t, ctx, c, e, udp(t), newJournal(t, filepath.Join(t.TempDir(), "journal"), 1<<20), log)
}

// serveGate is serve with the gate on gate and journal j.
func serveGate(t *testing.T, ctx context.Context, c *Client, e files.Endpoint, gate *net.UDPConn, j *journal.Journal, log io.Writer) (string, <-chan error) {
	t.Helper()
	return serveGrace(t, ctx, c, e, gate, j, 0, log)
}

// readyName is the abstract ready socket of the relay that t runs.
func readyName(t *testing.T) string { return fmt.Sprintf("@ready-%d-%s", os.Getpid(), t.Name()) }

// serveGrace is serveGate for a Pod of the given grace period.
func serveGrace(t *testing.T, ctx context.Context, c *Client, e files.Endpoint, gate *net.UDPConn, j *journal.Journal, grace time.Duration, log io.Writer) (string, <-chan error) {
	t.Helper()
	// These tests check replies, not the NG deadline, which a loaded host can
	// pass: here it ends only a request that hangs, within ask's wait. The
	// restore runs after the cleanup below has waited for Serve.
	old := ngDeadline
	t.Cleanup(func() { ngDeadline = old })
	ngDeadline = 20 * time.Second
	starts := useFakeRTPengine(t)
	e.ClaimUID = claimUID
	done, ended := make(chan error, 1), make(chan struct{})
	go func() {
		done <- Serve(ctx, e, gate, j, c, epoch, grace, readyName(t), slog.New(slog.NewTextHandler(log, nil)))
		close(ended)
	}()
	// ctx ends with the test, so Serve does too, and before the journal is
	// closed: a test that fails early must not close it under Serve.
	t.Cleanup(func() {
		select {
		case <-ended:
		case <-time.After(90 * time.Second):
			t.Error("Serve still runs 90 s after the test")
		}
	})
	return starts, done
}

func newJournal(t *testing.T, path string, size int64) *journal.Journal {
	t.Helper()
	j, err := journal.Create(path, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return j
}

// takeBackend has the test listen on a new relayBackend port of e and
// answer pings there once release closes, as a process that is not
// RTPengine.
func takeBackend(t *testing.T, e *files.Endpoint, release <-chan struct{}) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	e.RelayBackend.Port = int64(l.Addr().(*net.TCPAddr).Port)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				<-release
				_ = pong(c)
				_ = c.Close()
			}()
		}
	}()
}

// squatBackend binds a socket with SO_REUSEADDR to a new relayBackend
// port of e and connects it, so that it does not listen and RTPengine
// can still listen there.
func squatBackend(t *testing.T, e *files.Endpoint) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}, Control: func(_, _ string, c syscall.RawConn) error {
		var err error
		if cerr := c.Control(func(fd uintptr) { err = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1) }); cerr != nil {
			return cerr
		}
		return err
	}}
	c, err := d.Dial("tcp4", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	e.RelayBackend.Port = int64(c.LocalAddr().(*net.TCPAddr).Port)
}

// syncBuffer is a log that Serve writes while the test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func waitStarted(t *testing.T, starts string) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); len(started(t, starts)) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("RTPengine did not start")
		}
	}
}

func TestConfirmStartBeforeRTPengine(t *testing.T) {
	// The relay's side of the ConfirmStart vectors of decision 4. A result
	// "" loses the reply with its connection.
	for _, tc := range []struct {
		name    string
		results []string
		err     string
	}{
		{"OK", []string{authority.OK}, ""},
		{"reply lost", []string{"", authority.OK}, ""},
		{"Unavailable", []string{authority.Unavailable, authority.OK}, ""},
		{"Revoked", []string{authority.Revoked}, "ConfirmStart: Revoked: why"},
		{"CallerRejected", []string{authority.CallerRejected}, "ConfirmStart: CallerRejected: why"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, l, conn, r := authorized(t)
			e := demoEndpoint(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			starts, done := serve(t, ctx, c, e, io.Discard)
			for _, result := range tc.results {
				if result != "" {
					if line := answer(t, conn, r, result); line != confirmLine {
						t.Errorf("request %q", line)
					}
					continue
				}
				if line, err := r.ReadString('\n'); line != confirmLine {
					t.Errorf("request %q, %v", line, err)
				}
				_ = conn.Close()
				conn, r = accept(t, l)
			}
			if tc.err != "" {
				if err := <-done; err == nil || err.Error() != tc.err {
					t.Errorf("Serve: %v", err)
				}
				if n := len(started(t, starts)); n != 0 {
					t.Errorf("RTPengine started %d times", n)
				}
				return
			}
			waitStarted(t, starts)
			cancel()
			if err := <-done; err != nil {
				t.Errorf("Serve: %v", err)
			}
			argv := " " + strings.Join(rtpengineArgs(e), " ") + "\n"
			if lines := started(t, starts); len(lines) != 1 || !strings.HasSuffix(lines[0], argv) {
				t.Errorf("starts %q, want one with argv %q", lines, rtpengineArgs(e))
			}
			if !gone(t, starts) {
				t.Error("RTPengine still runs")
			}
		})
	}
}

func TestDrainBeforeConfirmStart(t *testing.T) {
	for _, name := range []string{"DrainRequest", "SIGTERM"} {
		t.Run(name, func(t *testing.T) {
			var pushes []authority.Push
			if name == "DrainRequest" {
				pushes = append(pushes, drainRequest(30000))
			}
			c, _, _, r := authorized(t, pushes...)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if name == "SIGTERM" {
				cancel()
			}
			starts, done := serve(t, ctx, c, demoEndpoint(t), io.Discard)
			if err := <-done; err != nil {
				t.Errorf("Serve: %v", err)
			}
			_ = c.Close()
			if line, err := r.ReadString('\n'); err == nil {
				t.Errorf("request %q after the drain", line)
			}
			if n := len(started(t, starts)); n != 0 {
				t.Errorf("RTPengine started %d times", n)
			}
		})
	}
}

func TestDrainAfterConfirmStartIsSent(t *testing.T) {
	for _, name := range []string{"DrainRequest", "SIGTERM"} {
		t.Run(name, func(t *testing.T) {
			c, _, conn, r := authorized(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var log syncBuffer
			_, done := serve(t, ctx, c, demoEndpoint(t), &log)
			if line, err := r.ReadString('\n'); line != confirmLine {
				t.Fatalf("request %q, %v", line, err)
			}
			if name == "SIGTERM" {
				cancel()
			} else if _, err := conn.Write(authority.EncodePush(drainRequest(30000))); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Write(authority.EncodeReply(authority.Reply{V: 2, Op: authority.OpConfirmStart, Result: authority.OK})); err != nil {
				t.Fatal(err)
			}
			if name == "DrainRequest" {
				// RTPengine passed its checks, and the drain skips ReadyToRegister.
				if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
					t.Fatal(err)
				}
				for _, want := range []string{drainingLine, drainedLine} {
					if line := answer(t, conn, r, authority.OK); line != want {
						t.Errorf("request %q, want %q", line, want)
					}
				}
			}
			if err := <-done; err != nil || !strings.Contains(log.String(), "rtpengine started") {
				t.Errorf("Serve: %v, log %q", err, log.String())
			}
			if name == "DrainRequest" && !strings.Contains(log.String(), checkedLine) {
				t.Errorf("log %q, want %q", log.String(), checkedLine)
			}
			_ = c.Close()
			if line, err := r.ReadString('\n'); err == nil {
				t.Errorf("request %q after ConfirmStart", line)
			}
		})
	}
}

// The relay is ready once the node pushed Registered for its own epoch,
// also when that came before ReadyToRegister's OK, and stays ready while it
// drains.
func TestReadyOnceRegistered(t *testing.T) {
	other := authority.Push{V: 2, Push: authority.PushRegistered, Epoch: strings.Repeat("f", 32)}
	registered := authority.Push{V: 2, Push: authority.PushRegistered, Epoch: epoch}
	for name, early := range map[string]bool{"after the OK": false, "before the OK": true} {
		t.Run(name, func(t *testing.T) {
			c, _, conn, r := authorized(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			_, done := serve(t, ctx, c, demoEndpoint(t), io.Discard)
			if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			answer(t, conn, r, authority.OK)
			first := authority.Unavailable
			if !early {
				first = authority.OK
			}
			if line := answer(t, conn, r, first, other); line != readyLine {
				t.Fatalf("request %q, want ReadyToRegister", line)
			}
			// Time enough to take the other epoch's push.
			time.Sleep(100 * time.Millisecond)
			if Probe(readyName(t)) == nil {
				t.Error("ready before Registered of its epoch")
			}
			if _, err := conn.Write(authority.EncodePush(registered)); err != nil {
				t.Fatal(err)
			}
			if early {
				answer(t, conn, r, authority.Unavailable)
				answer(t, conn, r, authority.OK)
			}
			awaitReady(t)
			if _, err := conn.Write(authority.EncodePush(drainRequest(30000))); err != nil {
				t.Fatal(err)
			}
			if line := answer(t, conn, r, authority.OK); line != drainingLine || Probe(readyName(t)) != nil {
				t.Errorf("request %q, ready %v; want ReportDraining and ready", line, Probe(readyName(t)))
			}
			cancel()
			if err := <-done; err != nil {
				t.Errorf("Serve: %v", err)
			}
		})
	}
}

// A ready socket that another listener has ends the relay.
func TestReadySocketTaken(t *testing.T) {
	l, err := net.Listen("unix", readyName(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	c, _, conn, r := authorized(t)
	path := filepath.Join(t.TempDir(), "journal")
	_, done := serveGate(t, t.Context(), c, demoEndpoint(t), udp(t), newJournal(t, path, 1<<20), io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	answer(t, conn, r, authority.OK, authority.Push{V: 2, Push: authority.PushRegistered, Epoch: epoch})
	err = receive(t, done)
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("Serve: %v, want EADDRINUSE", err)
	}
	rs, rerr := journal.Records(path)
	if rerr != nil || len(rs) != 1 || rs[0].Kind != journal.Terminated || rs[0].Result != err.Error() {
		t.Errorf("journal %+v, %v; want the termination alone, for %q", rs, rerr, err)
	}
}

// awaitReady waits until the relay that t runs is ready.
func awaitReady(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); Probe(readyName(t)) != nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not ready within 10 s")
		}
	}
}

// Without a registration the relay is ready after registerWait.
func TestReadyWithoutRegistration(t *testing.T) {
	old := registerWait
	t.Cleanup(func() { registerWait = old })
	registerWait = 2 * time.Second
	c, _, conn, r := authorized(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var log strings.Builder
	_, done := serve(t, ctx, c, demoEndpoint(t), &log)
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	answer(t, conn, r, authority.OK)
	if Probe(readyName(t)) == nil {
		t.Error("ready at once")
	}
	awaitReady(t)
	cancel()
	if err := <-done; err != nil || !strings.Contains(log.String(), "ready without a registration") {
		t.Errorf("Serve: %v, log %q; want a line of the missing registration", err, log.String())
	}
}

// Only a DrainRequest for the relay's own epoch drains it; the node also
// pushes Registered, which comes right after ReadyToRegister.
func TestDrainRequestOfOtherEpoch(t *testing.T) {
	other := drainRequest(30000)
	other.Epoch = strings.Repeat("f", 32)
	registered := authority.Push{V: 2, Push: authority.PushRegistered, Epoch: epoch}
	// Before ConfirmStart.
	c, _, conn, r := authorized(t, registered, other)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, done := serve(t, ctx, c, demoEndpoint(t), io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if line := answer(t, conn, r, authority.OK); line != confirmLine {
		t.Fatalf("request %q, want ConfirmStart", line)
	}
	// After ReadyToRegister: a drain would send ReportDraining at once.
	if line := answer(t, conn, r, authority.OK, registered, other); line != readyLine {
		t.Fatalf("request %q, want ReadyToRegister", line)
	}
	if err := conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if line, err := r.ReadString('\n'); err == nil {
		t.Fatalf("request %q before this epoch's DrainRequest", line)
	}
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(authority.EncodePush(drainRequest(30000))); err != nil {
		t.Fatal(err)
	}
	if line := answer(t, conn, r, authority.OK); line != drainingLine {
		t.Errorf("request %q, want ReportDraining", line)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Serve: %v", err)
	}
}

func TestSIGTERMAfterUnavailableConfirmStart(t *testing.T) {
	c, _, conn, r := authorized(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	starts, done := serve(t, ctx, c, demoEndpoint(t), io.Discard)
	if line, err := r.ReadString('\n'); line != confirmLine {
		t.Fatalf("request %q, %v", line, err)
	}
	cancel()
	if _, err := conn.Write(authority.EncodeReply(authority.Reply{V: 2, Op: authority.OpConfirmStart, Result: authority.Unavailable})); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Errorf("Serve: %v", err)
	}
	_ = c.Close()
	if line, err := r.ReadString('\n'); err == nil {
		t.Errorf("request %q after Unavailable and SIGTERM", line)
	}
	if n := len(started(t, starts)); n != 0 {
		t.Errorf("RTPengine started %d times", n)
	}
}

// A ConfirmStart whose reply was lost may have been committed, so it is
// sent again after SIGTERM, and its OK starts RTPengine for the drain.
func TestSIGTERMAfterLostConfirmStart(t *testing.T) {
	c, l, conn, r := authorized(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	starts, done := serveGrace(t, ctx, c, demoEndpoint(t), udp(t), newJournal(t, filepath.Join(t.TempDir(), "journal"), 1<<20), time.Minute, io.Discard)
	if line, err := r.ReadString('\n'); line != confirmLine {
		t.Fatalf("request %q, %v", line, err)
	}
	cancel()
	_ = conn.Close()
	if err := l.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, r = accept(t, l)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{confirmLine, drainingLine, drainedLine} {
		if line := answer(t, conn, r, authority.OK); line != want {
			t.Fatalf("request %q, want %q", line, want)
		}
	}
	if err := receive(t, done); err != nil || len(started(t, starts)) != 1 {
		t.Errorf("Serve: %v, RTPengine started %d times; want nil and 1", err, len(started(t, starts)))
	}
}

func TestChildCheckFails(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mode  string // of the fake RTPengine
		take  bool   // another process listens on relayBackend first
		squat bool   // a socket that does not listen is bound there first
		exit  bool   // RTPengine exits before the ping is answered
		err   string
	}{
		{"cmdline", "RELAY_FAKE_REEXEC", false, false, false, "rtpengine runs"},
		{"socket not the child's", "RELAY_FAKE_NOLISTEN", true, false, false, "of relayBackend is not rtpengine's"},
		{"port taken before the start", "", true, false, true, errExited.Error()},
		{"socket beside the child's listener", "", false, true, false, "of relayBackend is not rtpengine's"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, conn, r := authorized(t)
			e := demoEndpoint(t)
			release := make(chan struct{})
			if tc.take {
				takeBackend(t, &e, release)
			}
			if tc.squat {
				squatBackend(t, &e)
			}
			if tc.mode != "" {
				t.Setenv(tc.mode, "1")
			}
			// A check that passes leaves Serve running until the timeout.
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			path := filepath.Join(t.TempDir(), "journal")
			var log syncBuffer
			starts, done := serveGate(t, ctx, c, e, udp(t), newJournal(t, path, 1<<20), &log)
			answer(t, conn, r, authority.OK)
			if tc.take {
				// The ping is answered once RTPengine has recorded its start,
				// or the failed check may stop it first. In the exit case
				// RTPengine cannot listen on the taken port and exits.
				for end := time.Now().Add(10 * time.Second); len(started(t, starts)) == 0 || tc.exit && !gone(t, starts); time.Sleep(10 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatal("RTPengine did not start or exit")
					}
				}
				close(release)
			}
			err := <-done
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("Serve: %v, want an error with %q", err, tc.err)
			}
			if !gone(t, starts) {
				t.Error("RTPengine still runs")
			}
			if strings.Contains(log.String(), checkedLine) {
				t.Errorf("log %q after a failed check", log.String())
			}
			// ConfirmStart went, so the journal says how the epoch ended. A
			// cause as long as the cmdline one is kept as its hash.
			if rs, rerr := journal.Records(path); rerr != nil || len(rs) != 1 || rs[0].Kind != journal.Terminated || rs[0].ID != epoch {
				t.Errorf("journal %+v, %v; want the termination alone", rs, rerr)
			}
			_ = c.Close()
			if line, err := r.ReadString('\n'); err == nil {
				t.Errorf("request %q after a failed check", line)
			}
		})
	}
}

func TestRequestsInOrder(t *testing.T) {
	c, l := rawNode(t, 2)
	e := demoEndpoint(t)
	starts := useFakeRTPengine(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var log syncBuffer
	var serveErr error
	done, ended := make(chan error, 1), make(chan struct{})
	defer func() {
		if !t.Failed() {
			return
		}
		cancel()
		select {
		case <-ended:
			t.Logf("Serve ended with %v; log: %s", serveErr, log.String())
		case <-time.After(90 * time.Second):
			t.Errorf("Serve still runs 90 s after the test; log: %s", log.String())
		}
	}()
	go func() {
		defer close(ended)
		got, err := Authorize(ctx, c)
		if err == nil {
			err = Serve(ctx, e, udp(t), newJournal(t, filepath.Join(t.TempDir(), "journal"), 1<<20), c, got, 0, readyName(t), slog.New(slog.NewTextHandler(&log, nil)))
		}
		serveErr = err
		done <- err
	}()
	conn, r := accept(t, l)
	// A request that never comes fails the test here, not at the package timeout.
	if err := conn.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// The first ReadyToRegister and ReportDrainComplete are answered
	// Unavailable and sent again. ReportDraining, answered Unavailable, is
	// not: with no call the barrier holds at once, and ReportDrainComplete
	// records Draining too. The node pushes the drain after ReadyToRegister,
	// and again with ReportDraining's Unavailable.
	for i, want := range []string{`{"v":2,"op":"AuthorizeStart"}` + "\n", confirmLine, readyLine, readyLine, drainingLine,
		drainedLine, drainedLine} {
		result, pushes := authority.OK, []authority.Push(nil)
		if i == 2 || i == 4 || i == 5 {
			result = authority.Unavailable
		}
		if i == 4 {
			pushes = append(pushes, drainRequest(30000))
		}
		if line := answer(t, conn, r, result, pushes...); line != want {
			t.Fatalf("request %d %q, want %q; log: %s", i, line, want, log.String())
		}
		if i == 3 {
			if _, err := conn.Write(authority.EncodePush(drainRequest(30000))); err != nil {
				t.Fatal(err)
			}
		}
	}
	// ReportDrainComplete's OK ends the relay.
	if err := receive(t, done); err != nil || len(started(t, starts)) != 1 || !gone(t, starts) {
		t.Errorf("Serve: %v, RTPengine started %d times; log: %s", err, len(started(t, starts)), log.String())
	}
	_ = c.Close()
	if line, err := r.ReadString('\n'); err == nil {
		t.Errorf("request %q after ReportDrainComplete's OK", line)
	}
}

// A SIGTERM while ReportDraining is out ends the relay without a seal,
// since no ReportDrainComplete follows.
func TestSIGTERMBeforeSeal(t *testing.T) {
	c, _, conn, r := authorized(t)
	path := filepath.Join(t.TempDir(), "journal")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, done := serveGate(t, ctx, c, demoEndpoint(t), udp(t), newJournal(t, path, 1<<20), io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	answer(t, conn, r, authority.OK, drainRequest(30000))
	if line, err := r.ReadString('\n'); line != drainingLine {
		t.Fatalf("request %q, %v; want ReportDraining", line, err)
	}
	cancel()
	if err := receive(t, done); err != nil {
		t.Errorf("Serve: %v", err)
	}
	if seal, err := journal.Sealed(path); err == nil {
		t.Errorf("journal sealed with %+v after SIGTERM", seal)
	}
}

// A node that restarts in the same boot drops the connection; the relay
// dials again, gets the node's pushes there, and serves meanwhile.
func TestReconnect(t *testing.T) {
	c, l, conn, r := authorized(t)
	g, k := udp(t), udp(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, done := serveGate(t, ctx, c, demoEndpoint(t), g, newJournal(t, filepath.Join(t.TempDir(), "journal"), 1<<20), io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	answer(t, conn, r, authority.OK)
	_ = conn.Close()
	// The gate goes on while the node is away.
	if reply := ask(t, k, g, string(encodeNG("k1", withKey(testOffer, "dra-relay-epoch", epoch)))); reply != "k1 d6:result4:ponge" {
		t.Errorf("offer while the node is away: reply %q", reply)
	}
	if err := l.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, r = accept(t, l)
	// A node pushes what is due as the relay connects.
	if _, err := conn.Write(authority.EncodePush(drainRequest(30000))); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if line := answer(t, conn, r, authority.OK); line != drainingLine {
		t.Errorf("request %q after the reconnect, want ReportDraining", line)
	}
	cancel()
	if err := receive(t, done); err != nil {
		t.Errorf("Serve: %v", err)
	}
}

// With a grace period that leaves time, SIGTERM after ConfirmStart drains
// the relay as a pushed drain request does, and RTPengine keeps running
// until ReportDrainComplete's OK.
func TestSIGTERMDrains(t *testing.T) {
	for _, when := range []string{"ConfirmStart out", "ReadyToRegister out", "Serving"} {
		t.Run(when, func(t *testing.T) {
			c, _, conn, r := authorized(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			starts, done := serveGrace(t, ctx, c, demoEndpoint(t), udp(t), newJournal(t, filepath.Join(t.TempDir(), "journal"), 1<<20), time.Minute, io.Discard)
			if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if line, err := r.ReadString('\n'); line != confirmLine {
				t.Fatalf("request %q, %v; want ConfirmStart", line, err)
			}
			if when == "ConfirmStart out" {
				cancel()
			}
			if _, err := conn.Write(authority.EncodeReply(authority.Reply{V: 2, Op: authority.OpConfirmStart, Result: authority.OK})); err != nil {
				t.Fatal(err)
			}
			next := readyLine
			if when == "ConfirmStart out" {
				next = drainingLine
			}
			line, err := r.ReadString('\n')
			if line != next {
				t.Fatalf("request %q, %v; want %q", line, err, next)
			}
			if when != "ConfirmStart out" {
				if when == "ReadyToRegister out" {
					cancel()
				}
				if _, err := conn.Write(authority.EncodeReply(authority.Reply{V: 2, Op: authority.OpReadyToRegister, Result: authority.OK})); err != nil {
					t.Fatal(err)
				}
				if when == "Serving" {
					cancel()
				}
				if line := answer(t, conn, r, authority.OK); line != drainingLine {
					t.Fatalf("request %q, want ReportDraining", line)
				}
			} else if _, err := conn.Write(authority.EncodeReply(authority.Reply{V: 2, Op: authority.OpReportDraining, Result: authority.OK})); err != nil {
				t.Fatal(err)
			}
			line, err = r.ReadString('\n')
			if line != drainedLine {
				t.Fatalf("request %q, %v; want ReportDrainComplete", line, err)
			}
			if gone(t, starts) {
				t.Error("RTPengine stopped before ReportDrainComplete's OK")
			}
			if _, err := conn.Write(authority.EncodeReply(authority.Reply{V: 2, Op: authority.OpReportDrainComplete, Result: authority.OK})); err != nil {
				t.Fatal(err)
			}
			if err := receive(t, done); err != nil || !gone(t, starts) {
				t.Errorf("Serve: %v, RTPengine gone %v; want nil and gone", err, gone(t, starts))
			}
		})
	}
}

// A grace period of rStop leaves no time to drain: SIGTERM ends the relay
// at once, with no drain report and no termination.
func TestSIGTERMWithGraceOfRStop(t *testing.T) {
	c, _, conn, r := authorized(t)
	path := filepath.Join(t.TempDir(), "journal")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	starts, done := serveGrace(t, ctx, c, demoEndpoint(t), udp(t), newJournal(t, path, 1<<20), rStop, io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	answer(t, conn, r, authority.OK)
	cancel()
	if err := receive(t, done); err != nil || !gone(t, starts) {
		t.Errorf("Serve: %v, RTPengine gone %v; want nil and gone", err, gone(t, starts))
	}
	_ = c.Close()
	if line, err := r.ReadString('\n'); err == nil {
		t.Errorf("request %q after SIGTERM", line)
	}
	if rs, err := journal.Records(path); err != nil || len(rs) != 0 {
		t.Errorf("journal %+v, %v; want no record", rs, err)
	}
}

// lateSIGTERM ends with sigterm, but runs what AfterFunc is given only once
// late ends too, as when that goroutine is slow to run.
type lateSIGTERM struct {
	context.Context // WithoutCancel, or context would skip AfterFunc below
	sigterm, late   context.Context
}

func (c lateSIGTERM) Done() <-chan struct{} { return c.sigterm.Done() }
func (c lateSIGTERM) Err() error            { return c.sigterm.Err() }

func (c lateSIGTERM) AfterFunc(f func()) func() bool {
	return context.AfterFunc(c.late, func() {
		<-c.sigterm.Done()
		f()
	})
}

// With no time to drain, SIGTERM is no drain request, also before it has
// ended the relay.
func TestSIGTERMWithoutTimeIsNoDrain(t *testing.T) {
	c, _, conn, r := authorized(t)
	path := filepath.Join(t.TempDir(), "journal")
	term, sigterm := context.WithCancel(t.Context())
	late, release := context.WithCancel(t.Context())
	defer release()
	ctx := lateSIGTERM{context.WithoutCancel(t.Context()), term, late}
	starts, done := serveGate(t, ctx, c, demoEndpoint(t), udp(t), newJournal(t, path, 1<<20), io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if line, err := r.ReadString('\n'); line != confirmLine {
		t.Fatalf("request %q, %v; want ConfirmStart", line, err)
	}
	sigterm()
	if _, err := conn.Write(authority.EncodeReply(authority.Reply{V: 2, Op: authority.OpConfirmStart, Result: authority.OK})); err != nil {
		t.Fatal(err)
	}
	if line, err := r.ReadString('\n'); line != readyLine {
		t.Errorf("request %q, %v; want ReadyToRegister", line, err)
	}
	release()
	if err := receive(t, done); err != nil || !gone(t, starts) {
		t.Errorf("Serve: %v, RTPengine gone %v; want nil and gone", err, gone(t, starts))
	}
	if rs, err := journal.Records(path); err != nil || len(rs) != 0 {
		t.Errorf("journal %+v, %v; want no record", rs, err)
	}
}

// Past the reserve point, grace less rStop after SIGTERM, a drain with no
// OK for its report ends the relay with "drain incomplete".
func TestSIGTERMReservePoint(t *testing.T) {
	c, _, conn, r := authorized(t)
	path := filepath.Join(t.TempDir(), "journal")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	starts, done := serveGrace(t, ctx, c, demoEndpoint(t), udp(t), newJournal(t, path, 1<<20), rStop+time.Second, io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	answer(t, conn, r, authority.OK)
	cancel()
	for _, want := range []string{drainingLine, drainedLine} {
		if line := answer(t, conn, r, authority.Unavailable); line != want {
			t.Fatalf("request %q, want %q", line, want)
		}
	}
	if err := receive(t, done); !errors.Is(err, errDrainIncomplete) || !gone(t, starts) {
		t.Errorf("Serve: %v, RTPengine gone %v; want drain incomplete and gone", err, gone(t, starts))
	}
	// The journal was sealed, so no termination follows the seal.
	if _, err := journal.Sealed(path); err != nil {
		t.Errorf("journal: %v; want it sealed", err)
	}
}

// A reserve point that comes before the seal, with a call still open, is
// the journal's termination.
func TestReservePointBeforeSeal(t *testing.T) {
	c, _, conn, r := authorized(t)
	g, path := udp(t), filepath.Join(t.TempDir(), "journal")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	starts, done := serveGrace(t, ctx, c, demoEndpoint(t), g, newJournal(t, path, 1<<20), rStop+time.Second, io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	answer(t, conn, r, authority.OK)
	if reply := ask(t, udp(t), g, string(encodeNG("k1", withKey(testOffer, "dra-relay-epoch", epoch)))); reply != "k1 d6:result4:ponge" {
		t.Fatalf("offer: reply %q", reply)
	}
	// The node answers each ReportDraining Unavailable.
	var wg sync.WaitGroup
	defer wg.Wait()
	defer func() { _ = conn.Close() }()
	wg.Go(func() {
		for {
			if _, err := r.ReadString('\n'); err != nil {
				return
			}
			_, _ = conn.Write(authority.EncodeReply(authority.Reply{V: 2, Op: authority.OpReportDraining, Result: authority.Unavailable}))
		}
	})
	cancel()
	if err := receive(t, done); !errors.Is(err, errDrainIncomplete) || !gone(t, starts) {
		t.Errorf("Serve: %v, RTPengine gone %v; want drain incomplete and gone", err, gone(t, starts))
	}
	if rs, err := journal.Records(path); err != nil || len(rs) == 0 || rs[len(rs)-1].Kind != journal.Terminated || rs[len(rs)-1].Result != errDrainIncomplete.Error() {
		t.Errorf("journal %+v, %v; want the drain incomplete termination last", rs, err)
	}
}

// So is a reserve point that comes while RTPengine is checked; the relay
// is not ready there.
func TestReservePointInCheck(t *testing.T) {
	t.Setenv("RELAY_FAKE_NOLISTEN", "1")
	c, _, conn, r := authorized(t)
	path := filepath.Join(t.TempDir(), "journal")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	starts, done := serveGrace(t, ctx, c, demoEndpoint(t), udp(t), newJournal(t, path, 1<<20), rStop+time.Second, io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	waitStarted(t, starts)
	if Probe(readyName(t)) == nil {
		t.Error("ready before RTPengine passed its checks")
	}
	cancel()
	if err := receive(t, done); !errors.Is(err, errDrainIncomplete) || !gone(t, starts) {
		t.Errorf("Serve: %v, RTPengine gone %v; want drain incomplete and gone", err, gone(t, starts))
	}
	if rs, err := journal.Records(path); err != nil || len(rs) != 1 || rs[0].Kind != journal.Terminated || rs[0].Result != errDrainIncomplete.Error() {
		t.Errorf("journal %+v, %v; want the drain incomplete termination alone", rs, err)
	}
}

// A relay whose ReadyToRegister or ReportDraining the node refuses ends
// with the refusal as its termination record.
func TestReportRefusedTerminates(t *testing.T) {
	for _, tc := range []struct{ line, want string }{
		{readyLine, "ReadyToRegister: BadRequest: why"},
		{drainingLine, "ReportDraining: BadRequest: why"},
	} {
		t.Run(strings.TrimSuffix(tc.want, ": BadRequest: why"), func(t *testing.T) {
			c, _, conn, r := authorized(t)
			path := filepath.Join(t.TempDir(), "journal")
			starts, done := serveGate(t, t.Context(), c, demoEndpoint(t), udp(t), newJournal(t, path, 1<<20), io.Discard)
			if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			answer(t, conn, r, authority.OK)
			if tc.line == drainingLine {
				answer(t, conn, r, authority.OK, drainRequest(30000))
			}
			if line := answer(t, conn, r, authority.BadRequest); line != tc.line {
				t.Fatalf("request %q, want %q", line, tc.line)
			}
			if err := receive(t, done); err == nil || err.Error() != tc.want || !gone(t, starts) {
				t.Errorf("Serve: %v, want %s and RTPengine gone", err, tc.want)
			}
			if rs, err := journal.Records(path); err != nil || len(rs) != 1 || rs[0].Kind != journal.Terminated || rs[0].Result != tc.want {
				t.Errorf("journal %+v, %v; want the termination for %q alone", rs, err, tc.want)
			}
		})
	}
}

func TestDrainReportRefused(t *testing.T) {
	c, _, conn, r := authorized(t)
	starts, done := serve(t, t.Context(), c, demoEndpoint(t), io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	answer(t, conn, r, authority.OK, drainRequest(30000))
	for _, want := range []string{drainingLine, drainedLine} {
		result := authority.OK
		if want == drainedLine {
			result = authority.BadRequest
		}
		if line := answer(t, conn, r, result); line != want {
			t.Fatalf("request %q, want %q", line, want)
		}
	}
	if err := receive(t, done); err == nil || err.Error() != "ReportDrainComplete: BadRequest: why" || !gone(t, starts) {
		t.Errorf("Serve: %v, want the refusal", err)
	}
}

func TestServeGates(t *testing.T) {
	c, _, conn, r := authorized(t)
	g, path := udp(t), filepath.Join(t.TempDir(), "journal")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, done := serveGate(t, ctx, c, demoEndpoint(t), g, newJournal(t, path, 1<<20), io.Discard)
	for _, want := range []string{confirmLine, readyLine} {
		if line := answer(t, conn, r, authority.OK); line != want {
			t.Fatalf("request %q, want %q", line, want)
		}
	}
	// The fake RTPengine answers pong to any request.
	offer := withKey(testOffer, "dra-relay-epoch", epoch)
	if reply := ask(t, udp(t), g, string(encodeNG("k1", offer))); reply != "k1 d6:result4:ponge" {
		t.Errorf("reply %q", reply)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Serve: %v", err)
	}
	rs, err := journal.Records(path)
	if err != nil || len(rs) != 2 || rs[0].Kind != journal.Request || rs[0].ID != "r1" || rs[1].Kind != journal.Reply {
		t.Errorf("journal %+v, %v; want the offer's request and reply", rs, err)
	}
}

// The gate closes its admission before the relay reports the drain:
// pushed by the node, or started when the journal has no room for a call.
func TestDrainClosesAdmission(t *testing.T) {
	offer := withKey(testOffer, "dra-relay-epoch", epoch)
	second := withKey(withKey(offer, "call-id", "c2"), "dra-request-id", "r2")
	for _, name := range []string{"DrainRequest", "journal full"} {
		t.Run(name, func(t *testing.T) {
			c, _, conn, r := authorized(t)
			g, k := udp(t), udp(t)
			// Room for one call and the epoch's two records.
			size := int64((recordsPerCall + 3) * journal.MaxRecord)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var log syncBuffer
			_, done := serveGate(t, ctx, c, demoEndpoint(t), g, newJournal(t, filepath.Join(t.TempDir(), "journal"), size), &log)
			for _, want := range []string{confirmLine, readyLine} {
				if line := answer(t, conn, r, authority.OK); line != want {
					t.Fatalf("request %q, want %q", line, want)
				}
			}
			if reply := ask(t, k, g, string(encodeNG("k1", offer))); reply != "k1 d6:result4:ponge" {
				t.Fatalf("first call: reply %q", reply)
			}
			want, sent := refusal("k2", "admission closed: the relay drains"), 1
			if name == "DrainRequest" {
				if _, err := conn.Write(authority.EncodePush(drainRequest(30000))); err != nil {
					t.Fatal(err)
				}
			} else {
				// The refused call took the second cookie.
				want, sent = refusal("k2", "journal: full"), 2
				third := withKey(withKey(offer, "call-id", "c3"), "dra-request-id", "r3")
				if reply := ask(t, k, g, string(encodeNG("k2", third))); reply != want {
					t.Errorf("call over the journal's room: reply %q, want %q", reply, want)
				}
				want = refusal("k2", "admission closed: the relay drains")
			}
			if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			line, err := r.ReadString('\n')
			if line != drainingLine {
				t.Fatalf("request %q, %v; want ReportDraining", line, err)
			}
			closed := regexp.MustCompile(`msg="admission closed" epoch=` + epoch + " sent=" + strconv.Itoa(sent) + ` waited=\S+ at=\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}Z\n`)
			if !closed.MatchString(log.String()) {
				t.Errorf("log without %q:\n%s", closed, log.String())
			}
			if reply := ask(t, k, g, string(encodeNG("k2", second))); reply != want {
				t.Errorf("new call once ReportDraining is sent: reply %q, want %q", reply, want)
			}
			// With the first call open, ReportDraining is sent again after Unavailable.
			if _, err := conn.Write(authority.EncodeReply(authority.Reply{V: 2, Op: authority.OpReportDraining, Result: authority.Unavailable})); err != nil {
				t.Fatal(err)
			}
			if line := answer(t, conn, r, authority.OK); line != drainingLine {
				t.Errorf("request %q after Unavailable, want ReportDraining again", line)
			}
			// The first call goes on.
			answerReq := withKey(withKey(withKey(offer, "command", "answer"), "to-tag", "t1"), "dra-request-id", "r4")
			if reply := ask(t, k, g, string(encodeNG("k3", answerReq))); reply != "k3 d6:result4:ponge" {
				t.Errorf("first call's answer: reply %q", reply)
			}
			cancel()
			if err := <-done; err != nil {
				t.Errorf("Serve: %v", err)
			}
		})
	}
}

// send sends req to gate without waiting for a reply.
func send(t *testing.T, gate *net.UDPConn, req dict) {
	t.Helper()
	if _, err := udp(t).WriteTo(encodeNG("k1", req), gate.LocalAddr()); err != nil {
		t.Fatal(err)
	}
}

func TestServeEnds(t *testing.T) {
	kill := func(t *testing.T, starts string, _ *net.UDPConn) {
		if err := syscall.Kill(startedPID(t, starts), syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
	}
	// Each cause ends the relay; RTPengine is stopped, never started again.
	for _, tc := range []struct {
		name, mode string // mode of the fake RTPengine
		ready      string // the answer to ReadyToRegister
		end        func(t *testing.T, starts string, g *net.UDPConn)
		err        string
	}{
		{"RTPengine exits", "", authority.Unavailable, kill, "rtpengine exited: signal: killed"},
		{"RTPengine exits while Serving", "", authority.OK, kill, "rtpengine exited: signal: killed"},
		{"backend lost", "RELAY_FAKE_HANGUP", authority.Unavailable, func(t *testing.T, _ string, g *net.UDPConn) {
			send(t, g, withKey(testOffer, "dra-relay-epoch", epoch))
		}, "gate: NG backend: "},
		{"gate state lost", "", authority.Unavailable, func(t *testing.T, _ string, g *net.UDPConn) {
			send(t, g, dict{{"command", "query"}, {"call-id", "c9"}, {"from-tag", "f1"},
				{"dra-proto", "2"}, {"dra-claim-uid", claimUID}, {"dra-relay-epoch", epoch}, {"dra-request-id", "q1"}})
		}, `gate: NG backend: query for call-id "c9", which this epoch never saw`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.mode != "" {
				t.Setenv(tc.mode, "1")
			}
			c, _, conn, r := authorized(t)
			g, path := udp(t), filepath.Join(t.TempDir(), "journal")
			starts, done := serveGate(t, t.Context(), c, demoEndpoint(t), g, newJournal(t, path, 1<<20), io.Discard)
			// A Serve that ended early would leave the reads below waiting.
			t.Cleanup(func() {
				select {
				case err := <-done:
					t.Logf("Serve ended: %v", err)
				default:
				}
			})
			if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			answer(t, conn, r, authority.OK)
			// Unavailable has ReadyToRegister retried until the end.
			answer(t, conn, r, tc.ready)
			tc.end(t, starts, g)
			err := receive(t, done)
			if err == nil || !strings.HasPrefix(err.Error(), tc.err) {
				t.Fatalf("Serve: %v, want an error starting %q", err, tc.err)
			}
			if lines := started(t, starts); len(lines) != 1 || !gone(t, starts) {
				t.Errorf("RTPengine started %d times, still runs: %v", len(lines), !gone(t, starts))
			}
			// The cause is the journal's termination record, its last.
			rs, rerr := journal.Records(path)
			terminated := func(r journal.Record) bool { return r.Kind == journal.Terminated }
			if rerr != nil || len(rs) == 0 || rs[len(rs)-1].Kind != journal.Terminated ||
				rs[len(rs)-1].Result != err.Error() || slices.ContainsFunc(rs[:len(rs)-1], terminated) {
				t.Errorf("journal %+v, %v; want one termination for %q, last", rs, rerr, err)
			}
		})
	}
}

// A SIGTERM that comes after another cause ended the relay, while a
// request to the node is out, leaves that cause as the termination.
func TestSIGTERMAfterAnotherCause(t *testing.T) {
	type dial struct {
		conn  net.Conn
		ended <-chan struct{} // of the dial's context
	}
	dials := make(chan dial, 2)
	c := NewClient(func(ctx context.Context) (net.Conn, error) {
		client, server := net.Pipe()
		dials <- dial{server, ctx.Done()}
		return client, nil
	}, 2)
	t.Cleanup(func() { _ = c.Close() })
	path := filepath.Join(t.TempDir(), "journal")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	starts, done := serveGate(t, ctx, c, demoEndpoint(t), udp(t), newJournal(t, path, 1<<20), io.Discard)
	d := receive(t, dials)
	answer(t, d.conn, bufio.NewReader(d.conn), authority.OK)
	// The relay dials again, with the context that RTPengine's exit ends.
	_ = d.conn.Close()
	d = receive(t, dials)
	t.Cleanup(func() { _ = d.conn.Close() })
	if err := d.conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// Until the rest is read, the relay waits in ReadyToRegister's write.
	first := make([]byte, 1)
	if _, err := io.ReadFull(d.conn, first); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(startedPID(t, starts), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	receive(t, d.ended)
	cancel()
	if rest, err := bufio.NewReader(d.conn).ReadString('\n'); string(first)+rest != readyLine {
		t.Fatalf("request %q, %v; want ReadyToRegister", string(first)+rest, err)
	}
	err := receive(t, done)
	if err == nil || err.Error() != "rtpengine exited: signal: killed" {
		t.Fatalf("Serve: %v, want RTPengine's exit", err)
	}
	if rs, rerr := journal.Records(path); rerr != nil || len(rs) != 1 || rs[0].Kind != journal.Terminated || rs[0].Result != err.Error() {
		t.Errorf("journal %+v, %v; want the termination for %q alone", rs, rerr, err)
	}
}

// RTPengine's exit in a drain that SIGTERM started is the termination.
func TestRTPengineExitsInSIGTERMDrain(t *testing.T) {
	c, _, conn, r := authorized(t)
	path := filepath.Join(t.TempDir(), "journal")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	starts, done := serveGrace(t, ctx, c, demoEndpoint(t), udp(t), newJournal(t, path, 1<<20), time.Minute, io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	answer(t, conn, r, authority.OK)
	cancel()
	if line, err := r.ReadString('\n'); line != drainingLine {
		t.Fatalf("request %q, %v; want ReportDraining", line, err)
	}
	if err := syscall.Kill(startedPID(t, starts), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	err := receive(t, done)
	if err == nil || err.Error() != "rtpengine exited: signal: killed" {
		t.Fatalf("Serve: %v, want RTPengine's exit", err)
	}
	if rs, rerr := journal.Records(path); rerr != nil || len(rs) != 1 || rs[0].Kind != journal.Terminated || rs[0].Result != err.Error() {
		t.Errorf("journal %+v, %v; want the termination for %q alone", rs, rerr, err)
	}
}

// A barrier whose exchange with RTPengine fails ends the gate: the relay
// ends with a termination record, and nothing is sealed.
func TestBarrierFailureTerminates(t *testing.T) {
	t.Setenv("RELAY_FAKE_HANGUP", "1") // the barrier's list is RTPengine's last request
	c, _, conn, r := authorized(t)
	path := filepath.Join(t.TempDir(), "journal")
	_, done := serveGate(t, t.Context(), c, demoEndpoint(t), udp(t), newJournal(t, path, 1<<20), io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	answer(t, conn, r, authority.OK, drainRequest(30000))
	if line := answer(t, conn, r, authority.OK); line != drainingLine {
		t.Fatalf("request %q, want ReportDraining", line)
	}
	err := receive(t, done)
	if err == nil || !strings.HasPrefix(err.Error(), "gate: barrier: list: ") {
		t.Fatalf("Serve: %v, want the barrier's failure", err)
	}
	if rs, rerr := journal.Records(path); rerr != nil || len(rs) != 1 || rs[0].Kind != journal.Terminated || rs[0].Result != err.Error() {
		t.Errorf("journal %+v, %v; want only the termination", rs, rerr)
	}
}

// After the seal the relay writes nothing more, whatever ends it.
func TestNoTerminationAfterSeal(t *testing.T) {
	c, _, conn, r := authorized(t)
	path := filepath.Join(t.TempDir(), "journal")
	starts, done := serveGate(t, t.Context(), c, demoEndpoint(t), udp(t), newJournal(t, path, 1<<20), io.Discard)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	answer(t, conn, r, authority.OK, drainRequest(30000))
	for _, want := range []string{drainingLine, drainedLine} {
		if line := answer(t, conn, r, authority.Unavailable); line != want {
			t.Fatalf("request %q, want %q", line, want)
		}
	}
	// The journal is sealed before ReportDrainComplete goes; RTPengine then exits.
	if err := syscall.Kill(startedPID(t, starts), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := receive(t, done); err == nil || err.Error() != "rtpengine exited: signal: killed" {
		t.Errorf("Serve: %v, want RTPengine's exit alone", err)
	}
	if seal, err := journal.Sealed(path); err != nil || seal.Seq != 1 {
		t.Errorf("journal's seal %+v, %v; want the seal alone", seal, err)
	}
}

// busyNode answers each request on one connection Unavailable, and after
// the request at drainAt, if any, pushes a DrainRequest. It counts the
// requests.
type busyNode struct {
	drainAt  int
	requests int
}

func (n *busyNode) dial(context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	go func() {
		r := bufio.NewReader(server)
		for {
			if _, err := r.ReadSlice('\n'); err != nil {
				return
			}
			n.requests++
			_, _ = server.Write(authority.EncodeReply(authority.Reply{V: 2, Op: authority.OpReadyToRegister, Result: authority.Unavailable}))
			if n.requests == n.drainAt {
				_, _ = server.Write(authority.EncodePush(drainRequest(30000)))
			}
		}
	}()
	return client, nil
}

func TestRegisterRetriesWithoutBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &busyNode{}
		c := NewClient(n.dial, 2)
		defer func() { _ = c.Close() }()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
		defer cancel()
		var log bytes.Buffer
		stop := func() bool {
			drain, _ := pushed(c, epoch)
			return drain
		}
		if _, err := untilOK(ctx, c, authority.Request{Op: authority.OpReadyToRegister, Epoch: epoch}, stop, slog.New(slog.NewTextHandler(&log, nil))); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("untilOK: %v", err)
		}
		// 0.5, 1, 2 and 4 s, then every 5 s for the rest of 10 minutes.
		if n.requests != 123 || strings.Count(log.String(), "ReadyToRegister still not answered OK") != 1 {
			t.Errorf("%d requests, log %q", n.requests, log.String())
		}
	})
}

// The pushes that wait count together, whatever comes after one, also when
// Pushes was full.
func TestPushed(t *testing.T) {
	registered := authority.Push{V: 2, Push: authority.PushRegistered, Epoch: epoch}
	c := NewClient(nil, 2)
	for _, order := range [][]authority.Push{
		{drainRequest(1), registered},
		{registered, drainRequest(1)},
		append(slices.Repeat([]authority.Push{registered}, pushQueue), drainRequest(1)), // one more than Pushes holds
	} {
		for _, p := range order {
			c.queue(p)
		}
		if drain, reg := pushed(c, epoch); !drain || !reg {
			t.Errorf("after %v: drain %t, registered %t, want both", order, drain, reg)
		}
	}
	c.queue(authority.Push{V: 2, Push: authority.PushRegistered, Epoch: "another"})
	if drain, reg := pushed(c, epoch); drain || reg {
		t.Errorf("after another epoch's Registered: drain %t, registered %t, want neither", drain, reg)
	}
}

func TestRegisterStopsOnDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &busyNode{drainAt: 3}
		c := NewClient(n.dial, 2)
		defer func() { _ = c.Close() }()
		stop := func() bool {
			drain, _ := pushed(c, epoch)
			return drain
		}
		if stopped, err := untilOK(t.Context(), c, authority.Request{Op: authority.OpReadyToRegister, Epoch: epoch}, stop, slog.New(slog.NewTextHandler(io.Discard, nil))); !stopped || err != nil || n.requests != 3 {
			t.Errorf("untilOK: %v, %v after %d requests", stopped, err, n.requests)
		}
	})
}

// Without a node, Reconnect dials again after 0.5 s, each wait twice the
// last up to 5 s.
func TestReconnectBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dials := 0
		c := NewClient(func(context.Context) (net.Conn, error) {
			dials++
			return nil, errors.New("no node")
		}, 2)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		c.Reconnect(ctx)
		// At 0, 0.5, 1.5, 3.5, 7.5, 12.5 and 17.5 s.
		if dials != 7 {
			t.Errorf("%d dials in 20 s, want 7", dials)
		}
	})
}

// After a connection, Reconnect waits 0.5 s again however long it waited
// before.
func TestReconnectWaitResets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var dials []time.Duration
		c := NewClient(func(context.Context) (net.Conn, error) {
			dials = append(dials, time.Since(start))
			if len(dials) != 4 {
				return nil, errors.New("no node")
			}
			client, server := net.Pipe()
			time.AfterFunc(time.Second, func() { _ = server.Close() })
			return client, nil
		}, 2)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		c.Reconnect(ctx)
		// Connected at 3.5 s until the node ends a second later.
		if got, want := seconds(dials), []float64{0.5, 1, 2, 1.5, 1, 2}; !slices.Equal(got, want) {
			t.Errorf("waits between dials %v s, want %v", got, want)
		}
	})
}

// Only a pong shows that RTPengine answers.
func TestPingAnswers(t *testing.T) {
	for _, c := range []struct{ reply, err string }{
		{reply: "ping d6:result4:ponge"},
		{"ping d6:result5:errore", "ping answered"},
		{"ping de", "ping answered"},
		{"ping 4:pong", "ping answered"},
		{"ping d6:res", "EOF"},
	} {
		conn, backend := net.Pipe()
		go func() {
			_, _ = backend.Read(make([]byte, 100))
			_, _ = backend.Write([]byte(c.reply))
			if c.err == "EOF" {
				_ = backend.Close()
			}
		}()
		err := ping(t.Context(), conn, slog.New(slog.DiscardHandler))
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%q: ping = %v, want %q", c.reply, err, c.err)
		}
		_ = conn.Close()
	}
}

// Only the process that listens on relayBackend's port passes, also when
// many sockets that do not collide with it share the port.
func TestHoldsBackend(t *testing.T) {
	if os.Getenv("CI") != "true" {
		for _, m := range []string{"inet_diag", "tcp_diag"} {
			if _, err := os.Stat("/sys/module/" + m); err != nil {
				t.Skipf("kernel module %s is not loaded: %v", m, err)
			}
		}
	}
	other := exec.Command("sleep", "300")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	port := l.Addr().(*net.TCPAddr).AddrPort().Port()
	check := func(name string) {
		t.Helper()
		if err := holdsBackend(t.Context(), os.Getpid(), port); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if err := holdsBackend(t.Context(), other.Process.Pid, port); err == nil || !strings.Contains(err.Error(), "is not rtpengine's") {
			t.Errorf("%s: %v for a process without the socket", name, err)
		}
	}
	check("one socket")
	for i := range 20 {
		c, err := net.Listen("tcp4", netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 78, 0, byte(i)}), port).String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
	}
	check("20 more on other addresses")
	// The answer for the port decides.
	old := sockets
	defer func() { sockets = old }()
	sockets.Ports = func(ctx context.Context, p sockdiag.Proto, bind netip.Addr, first, last uint16) (sockdiag.Dump, error) {
		d, err := sockdiag.ReadPorts(ctx, p, bind, first, last)
		d.Sockets = append(d.Sockets, sockdiag.Socket{Proto: p, Local: netip.AddrPortFrom(bind, port), Inode: 1 << 60})
		return d, err
	}
	if err := holdsBackend(t.Context(), os.Getpid(), port); err == nil || !strings.Contains(err.Error(), "is not rtpengine's") {
		t.Errorf("a socket of no process in the answer: %v", err)
	}
	// Sockets that a scan may have left out are not rtpengine's.
	sockets.Ports = func(ctx context.Context, p sockdiag.Proto, bind netip.Addr, first, last uint16) (sockdiag.Dump, error) {
		d, err := sockdiag.ReadPorts(ctx, p, bind, first, last)
		d.Complete = false
		return d, err
	}
	sockets.All = func(context.Context, sockdiag.Proto) (sockdiag.Dump, error) { return sockdiag.Dump{}, nil }
	if err := holdsBackend(t.Context(), os.Getpid(), port); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Errorf("an incomplete scan: %v", err)
	}
	sockets.All = func(context.Context, sockdiag.Proto) (sockdiag.Dump, error) { return sockdiag.Dump{}, syscall.EIO }
	if err := holdsBackend(t.Context(), os.Getpid(), port); !errors.Is(err, syscall.EIO) {
		t.Errorf("a scan that fails: %v, want EIO", err)
	}
	sockets = old
	_ = l.Close()
	if err := holdsBackend(t.Context(), os.Getpid(), port); err == nil || !strings.Contains(err.Error(), "does not listen") {
		t.Errorf("no listener: %v", err)
	}
}

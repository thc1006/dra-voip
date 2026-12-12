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
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
)

const (
	confirmLine = `{"v":2,"op":"ConfirmStart","epoch":"` + epoch + `"}` + "\n"
	readyLine   = `{"v":2,"op":"ReadyToRegister","epoch":"` + epoch + `"}` + "\n"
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
	starts := useFakeRTPengine(t)
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, e, c, epoch, slog.New(slog.NewTextHandler(log, nil))) }()
	return starts, done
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

func waitLog(t *testing.T, log *syncBuffer, want string) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !strings.Contains(log.String(), want); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %q in the log: %s", want, log.String())
		}
	}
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
				waitLog(t, &log, "drain requested before ReadyToRegister")
				cancel()
			}
			if err := <-done; err != nil || !strings.Contains(log.String(), "rtpengine started") {
				t.Errorf("Serve: %v, log %q", err, log.String())
			}
			_ = c.Close()
			if line, err := r.ReadString('\n'); err == nil {
				t.Errorf("request %q after ConfirmStart", line)
			}
		})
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

func TestChildCheckFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode string // of the fake RTPengine
		take bool   // another process listens on relayBackend first
		exit bool   // RTPengine exits before the ping is answered
		err  string
	}{
		{"cmdline", "RELAY_FAKE_REEXEC", false, false, "rtpengine runs"},
		{"socket not the child's", "RELAY_FAKE_NOLISTEN", true, false, "of relayBackend is not rtpengine's"},
		{"port taken before the start", "", true, true, errExited.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, conn, r := authorized(t)
			e := demoEndpoint(t)
			release := make(chan struct{})
			if tc.take {
				takeBackend(t, &e, release)
			}
			if tc.mode != "" {
				t.Setenv(tc.mode, "1")
			}
			// A check that passes leaves Serve running until the timeout.
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			starts, done := serve(t, ctx, c, e, io.Discard)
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
			if err := <-done; err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("Serve: %v, want an error with %q", err, tc.err)
			}
			if !gone(t, starts) {
				t.Error("RTPengine still runs")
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
	done := make(chan error, 1)
	go func() {
		got, err := Authorize(ctx, c)
		if err == nil {
			err = Serve(ctx, e, c, got, slog.New(slog.NewTextHandler(&log, nil)))
		}
		done <- err
	}()
	conn, r := accept(t, l)
	// A request that never comes fails the test here, not at the package timeout.
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// The first ReadyToRegister is answered Unavailable and sent again.
	for i, want := range []string{`{"v":2,"op":"AuthorizeStart"}` + "\n", confirmLine, readyLine, readyLine} {
		result := authority.OK
		if i == 2 {
			result = authority.Unavailable
		}
		if line := answer(t, conn, r, result); line != want {
			t.Fatalf("request %d %q, want %q; log: %s", i, line, want, log.String())
		}
	}
	cancel()
	if err := <-done; err != nil || len(started(t, starts)) != 1 {
		t.Errorf("Serve: %v, RTPengine started %d times", err, len(started(t, starts)))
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
		if err := register(ctx, c, epoch, slog.New(slog.NewTextHandler(&log, nil))); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("register: %v", err)
		}
		// 0.5, 1, 2 and 4 s, then every 5 s for the rest of 10 minutes.
		if n.requests != 123 || strings.Count(log.String(), "ReadyToRegister still not answered OK") != 1 {
			t.Errorf("%d requests, log %q", n.requests, log.String())
		}
	})
}

func TestRegisterStopsOnDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &busyNode{drainAt: 3}
		c := NewClient(n.dial, 2)
		defer func() { _ = c.Close() }()
		var log bytes.Buffer
		if err := register(t.Context(), c, epoch, slog.New(slog.NewTextHandler(&log, nil))); err != nil || n.requests != 3 {
			t.Errorf("register: %v after %d requests", err, n.requests)
		}
		if !strings.Contains(log.String(), "drain requested before ReadyToRegister") {
			t.Errorf("log %q", log.String())
		}
	})
}

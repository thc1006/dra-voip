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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/files"
)

// With RELAY_FAKE_RTPENGINE set, the test binary is RTPengine: it adds a
// line with its pid and argv to that file, listens on --listen-tcp-ng and
// answers each NG request with pong, or with RELAY_FAKE_EXIT exits once
// connected. RELAY_FAKE_REEXEC has it first run itself with one more
// argument, RELAY_FAKE_NOLISTEN has it sleep instead of listening, and
// RELAY_FAKE_HANGUP has it close the connection on the request after the
// first. Otherwise TestMain hands out the listeners reserveBackend holds,
// over the socket in RELAY_FAKE_LISTENERS.
func TestMain(m *testing.M) {
	if starts := os.Getenv("RELAY_FAKE_RTPENGINE"); starts != "" {
		fakeRTPengine(starts)
		return
	}
	dir, err := os.MkdirTemp("", "relay-listeners")
	if err != nil {
		panic(err)
	}
	l, err := net.Listen("unix", filepath.Join(dir, "sock"))
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("RELAY_FAKE_LISTENERS", l.Addr().String()); err != nil {
		panic(err)
	}
	go handOut(l)
	code := m.Run()
	_ = l.Close()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// backends are the listeners on relayBackend ports that reserveBackend
// holds until the fake RTPengine takes them, by port.
var backends = struct {
	sync.Mutex
	m map[int]*net.TCPListener
}{m: map[int]*net.TCPListener{}}

// reserveBackend returns a port on 127.0.0.1 with a listener that the
// fake RTPengine takes over, so no other process can bind it in between.
func reserveBackend(t *testing.T) uint16 {
	t.Helper()
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	backends.Lock()
	backends.m[port] = l
	backends.Unlock()
	t.Cleanup(func() {
		if l := takeReserved(port); l != nil {
			_ = l.Close()
		}
	})
	return uint16(port)
}

func takeReserved(port int) *net.TCPListener {
	backends.Lock()
	defer backends.Unlock()
	l := backends.m[port]
	delete(backends.m, port)
	return l
}

// handOut answers each port asked on l with the reserved listener's
// file, or with none.
func handOut(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = c.Close() }()
			var port int
			if _, err := fmt.Fscanln(c, &port); err != nil {
				return
			}
			tl := takeReserved(port)
			if tl == nil {
				_, _ = io.WriteString(c, "none")
				return
			}
			defer func() { _ = tl.Close() }()
			f, err := tl.File()
			if err != nil {
				return
			}
			defer func() { _ = f.Close() }()
			_, _, _ = c.(*net.UnixConn).WriteMsgUnix([]byte("ok"), syscall.UnixRights(int(f.Fd())), nil)
		}()
	}
}

// backendListener is the fake RTPengine's listener on addr: the one the
// test reserved for its port, or a new one.
func backendListener(addr string) (net.Listener, error) {
	if path := os.Getenv("RELAY_FAKE_LISTENERS"); path != "" {
		if l, ok := reserved(path, addr); ok {
			return l, nil
		}
	}
	return net.Listen("tcp4", addr)
}

func reserved(path, addr string) (net.Listener, bool) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, false
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		return nil, false
	}
	defer func() { _ = c.Close() }()
	if _, err := fmt.Fprintln(c, port); err != nil {
		return nil, false
	}
	b, oob := make([]byte, 4), make([]byte, syscall.CmsgSpace(4))
	n, oobn, _, _, err := c.(*net.UnixConn).ReadMsgUnix(b, oob)
	if err != nil || string(b[:n]) != "ok" {
		return nil, false
	}
	msgs, err := syscall.ParseSocketControlMessage(oob[:oobn])
	if err != nil || len(msgs) != 1 {
		return nil, false
	}
	fds, err := syscall.ParseUnixRights(&msgs[0])
	if err != nil || len(fds) != 1 {
		return nil, false
	}
	f := os.NewFile(uintptr(fds[0]), "relayBackend")
	defer func() { _ = f.Close() }()
	l, err := net.FileListener(f)
	return l, err == nil
}

func fakeRTPengine(starts string) {
	if os.Getenv("RELAY_FAKE_REEXEC") != "" {
		_ = os.Unsetenv("RELAY_FAKE_REEXEC")
		_ = syscall.Exec(os.Args[0], slices.Insert(os.Args, 1, "--again"), os.Environ())
		os.Exit(6)
	}
	f, err := os.OpenFile(starts, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		os.Exit(3)
	}
	_, err = fmt.Fprintln(f, os.Getpid(), strings.Join(os.Args[1:], " "))
	if errors.Join(err, f.Close()) != nil {
		os.Exit(3)
	}
	if os.Getenv("RELAY_FAKE_NOLISTEN") != "" {
		time.Sleep(time.Hour)
	}
	addr := strings.TrimPrefix(os.Args[len(os.Args)-1], "--listen-tcp-ng=")
	l, err := backendListener(addr)
	if err != nil {
		os.Exit(4)
	}
	c, err := l.Accept()
	if err != nil {
		os.Exit(5)
	}
	if os.Getenv("RELAY_FAKE_EXIT") != "" {
		os.Exit(7)
	}
	if os.Getenv("RELAY_FAKE_HANGUP") != "" {
		// The relay's check gets its answer. The next request closes the
		// connection: closed earlier, it fails the check's socket scan.
		r := bufio.NewReader(c)
		cookie, _, err := readNG(r)
		if err == nil {
			_, _ = io.WriteString(c, cookie+" d6:result4:ponge")
			_, _, _ = readNG(r)
		}
		_ = c.Close()
		time.Sleep(time.Hour)
	}
	_ = pong(c)
	os.Exit(0)
}

// pong answers each NG request on c with pong, and a list with no call,
// until c fails.
func pong(c net.Conn) error {
	r := bufio.NewReader(c)
	for {
		cookie, v, err := readNG(r)
		if err != nil {
			return err
		}
		reply := " d6:result4:ponge"
		if d, _ := v.(dict); value(d, "command") == "list" {
			reply = " d5:callsle6:result2:oke"
		}
		if _, err := io.WriteString(c, cookie+reply); err != nil {
			return err
		}
	}
}

func demoEndpoint(t *testing.T) files.Endpoint {
	return files.Endpoint{LocalIP: "127.0.0.1", AdvertisedIP: "192.0.2.7", MediaFirst: 20000, MediaLast: 20255,
		RelayBackend: files.EndpointListener{Transport: "TCP", BindIP: "127.0.0.1", Port: int64(reserveBackend(t))}}
}

func TestRTPengineArgs(t *testing.T) {
	e := demoEndpoint(t)
	e.RelayBackend.Port = 26001
	want := []string{"--config-file=none", "--foreground", "--log-stderr", "--table=-1", "--interface=127.0.0.1!192.0.2.7",
		"--port-min=20000", "--port-max=20255", "--listen-tcp-ng=127.0.0.1:26001"}
	if got := rtpengineArgs(e); !slices.Equal(got, want) {
		t.Errorf("argv %q", got)
	}
}

// useFakeRTPengine makes the test binary the test's RTPengine and
// returns the file where it records its starts.
func useFakeRTPengine(t *testing.T) string {
	t.Helper()
	old := rtpengine
	t.Cleanup(func() { rtpengine = old })
	rtpengine = os.Args[0]
	starts := filepath.Join(t.TempDir(), "starts")
	t.Setenv("RELAY_FAKE_RTPENGINE", starts)
	return starts
}

// fakeDemo runs DemoMedia with the test binary as RTPengine.
func fakeDemo(t *testing.T, ctx context.Context) (gate *net.UDPConn, starts string, done <-chan error) {
	t.Helper()
	starts = useFakeRTPengine(t)
	gate = udp(t)
	ch := make(chan error, 1)
	go func() { ch <- DemoMedia(ctx, demoEndpoint(t), gate, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	return gate, starts, ch
}

// started returns the lines of the starts of the test's RTPengine.
func started(t *testing.T, starts string) []string {
	t.Helper()
	b, err := os.ReadFile(starts)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return slices.Collect(strings.Lines(string(b)))
}

// gone reports whether the RTPengine last started has exited.
func gone(t *testing.T, starts string) bool {
	t.Helper()
	lines := started(t, starts)
	if len(lines) == 0 {
		t.Fatal("RTPengine never started")
	}
	pid, _ := strconv.Atoi(strings.Fields(lines[len(lines)-1])[0])
	return syscall.Kill(pid, 0) == syscall.ESRCH
}

func TestDemoMediaGatesToRTPengine(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	gate, starts, done := fakeDemo(t, ctx)
	if reply := ask(t, udp(t), gate, "k1 d7:command4:pinge"); reply != "k1 d6:result4:ponge" {
		t.Errorf("reply %q", reply)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("DemoMedia: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("DemoMedia did not stop")
	}
	if !gone(t, starts) {
		t.Error("RTPengine still runs")
	}
}

func TestDemoMediaEndsWithRTPengine(t *testing.T) {
	t.Setenv("RELAY_FAKE_EXIT", "1")
	_, _, done := fakeDemo(t, t.Context())
	select {
	case err := <-done:
		if err == nil || err.Error() != "rtpengine exited: exit status 7" {
			t.Errorf("DemoMedia: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("DemoMedia went on without RTPengine")
	}
}

func TestDemoMediaNeedsBackend(t *testing.T) {
	old := rtpengine
	t.Cleanup(func() { rtpengine = old })
	rtpengine = "true"
	// Nothing listens on the port: the reserved listener goes.
	e := demoEndpoint(t)
	_ = takeReserved(int(e.RelayBackend.Port)).Close()
	err := DemoMedia(t.Context(), e, udp(t), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil || !strings.Contains(err.Error(), "rtpengine exited before it listened") {
		t.Errorf("DemoMedia: %v", err)
	}
}

// TestDemoMediaBackendHeld binds relayBackend's port, as another process
// may between the test's choice of the port and RTPengine's start: the
// test's RTPengine must still get it (#3500).
func TestDemoMediaBackendHeld(t *testing.T) {
	starts := useFakeRTPengine(t)
	e := demoEndpoint(t)
	if l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", e.RelayBackend.Port)); err == nil {
		t.Cleanup(func() { _ = l.Close() })
	}
	gate := udp(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- DemoMedia(ctx, e, gate, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	if reply := ask(t, udp(t), gate, "k1 d7:command4:pinge"); reply != "k1 d6:result4:ponge" {
		t.Errorf("reply %q", reply)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("DemoMedia: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("DemoMedia did not stop")
	}
	if !gone(t, starts) {
		t.Error("RTPengine still runs")
	}
	// The test kept no copy of the listener it handed over.
	l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", e.RelayBackend.Port))
	if err != nil {
		t.Fatalf("relayBackend after RTPengine exited: %v", err)
	}
	_ = l.Close()
}

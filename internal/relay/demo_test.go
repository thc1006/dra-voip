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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/relay/relaytest"
)

// With RELAY_FAKE_RTPENGINE set, the test binary is RTPengine: it adds a
// line with its pid and argv to that file, listens on --listen-tcp-ng and
// answers each NG request with pong, or with RELAY_FAKE_EXIT exits once
// connected. With --config-file=none --version it prints RELAY_FAKE_VERSION,
// and fails without it. RELAY_FAKE_CHILD has it first start a child that
// keeps its stderr for 60 s, RELAY_FAKE_LOG has it log half a line before it
// listens and the rest once the connection ends. RELAY_FAKE_REEXEC has it
// first run itself with one more argument, RELAY_FAKE_NOLISTEN has it sleep
// instead of listening or printing its version, and RELAY_FAKE_HANGUP has it
// close the connection on the request after the first. Otherwise TestMain
// hands the listeners that demoEndpoint holds to the fake RTPengine.
func TestMain(m *testing.M) {
	if starts := os.Getenv("RELAY_FAKE_RTPENGINE"); starts != "" {
		fakeRTPengine(starts)
		return
	}
	stop, err := relaytest.Serve()
	if err != nil {
		panic(err)
	}
	code := m.Run()
	stop()
	os.Exit(code)
}

func fakeRTPengine(starts string) {
	if os.Getenv("RELAY_FAKE_CHILD") != "" {
		child := exec.Command("sleep", "60")
		child.Stderr = os.Stderr
		if child.Start() != nil {
			os.Exit(9)
		}
	}
	if os.Args[len(os.Args)-1] == "--version" {
		if os.Getenv("RELAY_FAKE_NOLISTEN") != "" {
			time.Sleep(time.Hour)
		}
		v, ok := os.LookupEnv("RELAY_FAKE_VERSION")
		if !ok || strings.Join(os.Args[1:], " ") != "--config-file=none --version" {
			os.Exit(8)
		}
		_, _ = fmt.Fprint(os.Stderr, v)
		os.Exit(0)
	}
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
	if os.Getenv("RELAY_FAKE_LOG") != "" {
		_, _ = io.WriteString(os.Stderr, "half a line, ")
	}
	addr := strings.TrimPrefix(os.Args[len(os.Args)-1], "--listen-tcp-ng=")
	l, err := relaytest.Listen(addr)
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
	if os.Getenv("RELAY_FAKE_LOG") != "" {
		_, _ = io.WriteString(os.Stderr, "the rest\n")
	}
	os.Exit(0)
}

// pong answers each NG request on c with pong, a list with no call and a
// delete with ok, until c fails.
func pong(c net.Conn) error {
	r := bufio.NewReader(c)
	for {
		cookie, v, err := readNG(r)
		if err != nil {
			return err
		}
		reply := " d6:result4:ponge"
		switch d, _ := v.(dict); value(d, "command") {
		case "list":
			reply = " d5:callsle6:result2:oke"
		case "delete":
			reply = " d6:result2:oke"
		}
		if _, err := io.WriteString(c, cookie+reply); err != nil {
			return err
		}
	}
}

func demoEndpoint(t *testing.T) files.Endpoint {
	return files.Endpoint{LocalIP: "127.0.0.1", AdvertisedIP: "192.0.2.7", MediaFirst: 20000, MediaLast: 20255,
		RelayBackend: files.EndpointListener{Transport: "TCP", BindIP: "127.0.0.1", Port: int64(relaytest.Reserve(t))}}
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

// CheckRTPengine passes mr13.4.1.1 and later and the version it accepts,
// and refuses the rest, the backports included.
func TestCheckRTPengine(t *testing.T) {
	for _, tc := range []struct {
		name, out, accept, want string
	}{
		{name: "our image", out: "Version: mr26.0.1.30 git-b72a11e868e8\n"},
		{name: "a Sipwise package", out: "Version:  13.4.1.1+0~mr13.4.1.1 git-HEAD-767a3a5\n"},
		{name: "a Debian package with an epoch", out: "Version:  1:13.4.1.2-1\n"},
		{name: "a later line", out: "Version: mr13.10.0.0\n"},
		{name: "the release before", out: "Version: mr13.4.1.0 git-7580e6a\n", want: `rtpengine "mr13.4.1.0": CVE-2025-53399 is fixed from mr13.4.1.1 on`},
		{name: "a backport", out: "Version: mr12.5.1.35\n", want: `rtpengine "mr12.5.1.35": CVE-2025-53399 is fixed from mr13.4.1.1 on`},
		{name: "a Debian package with a backport", out: "Version:  12.5.1.31-1+deb13u1\n", want: `rtpengine "12.5.1.31-1+deb13u1": CVE-2025-53399 is fixed from mr13.4.1.1 on`},
		{name: "accepted", out: "Version:  12.5.1.31-1+deb13u1\n", accept: "12.5.1.31-1+deb13u1"},
		{name: "another build", out: "Version:  12.5.1.31-1+deb13u2\n", accept: "12.5.1.31-1+deb13u1", want: `rtpengine "12.5.1.31-1+deb13u2": CVE-2025-53399 is fixed from mr13.4.1.1 on`},
		{name: "a release after other text", out: "Version: undefined-mr13.5.0.0\n", want: `rtpengine "undefined-mr13.5.0.0": CVE-2025-53399 is fixed from mr13.4.1.1 on`},
		{name: "a second line", out: "Version: mr13.4.1.0\nVersion: mr26.0.1.30\n", want: `rtpengine "mr13.4.1.0": CVE-2025-53399 is fixed from mr13.4.1.1 on`},
		{name: "no release", out: "Version:  undefined\n", want: `rtpengine "undefined": CVE-2025-53399 is fixed from mr13.4.1.1 on`},
		{name: "ten digits", out: "Version: 1000000000.0.0.0\n", want: `rtpengine "1000000000.0.0.0": CVE-2025-53399 is fixed from mr13.4.1.1 on`},
		{name: "no output", want: `rtpengine "": CVE-2025-53399 is fixed from mr13.4.1.1 on`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useFakeRTPengine(t)
			t.Setenv("RELAY_FAKE_VERSION", tc.out)
			got := ""
			if err := CheckRTPengine(t.Context(), tc.accept); err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Errorf("CheckRTPengine(%q) for %q = %q, want %q", tc.accept, tc.out, got, tc.want)
			}
		})
	}
}

// CheckRTPengine fails when rtpengine --version does.
func TestCheckRTPengineFails(t *testing.T) {
	useFakeRTPengine(t)
	want := `rtpengine --version: exit status 8: ""`
	if err := CheckRTPengine(t.Context(), ""); fmt.Sprint(err) != want {
		t.Errorf("CheckRTPengine() = %v, want %s", err, want)
	}
}

// CheckRTPengine gives up on an rtpengine --version that does not end,
// also when a child of it keeps its output open.
func TestCheckRTPengineHangs(t *testing.T) {
	useFakeRTPengine(t)
	t.Setenv("RELAY_FAKE_NOLISTEN", "1")
	old := versionWait
	t.Cleanup(func() { versionWait = old })
	versionWait = 100 * time.Millisecond
	for _, child := range []string{"", "1"} {
		t.Setenv("RELAY_FAKE_CHILD", child)
		start := time.Now()
		err := CheckRTPengine(t.Context(), "")
		// The child sleeps 60 s.
		if want, took := "rtpengine --version: no answer within 100ms", time.Since(start); fmt.Sprint(err) != want || took > 30*time.Second {
			t.Errorf("child %q: CheckRTPengine() = %v after %v, want %s within 30 s", child, err, took, want)
		}
	}
}

// CheckRTPengine refuses an rtpengine --version that ended while a child of
// it still keeps its output open.
func TestCheckRTPengineChildKeepsOutput(t *testing.T) {
	useFakeRTPengine(t)
	t.Setenv("RELAY_FAKE_CHILD", "1")
	t.Setenv("RELAY_FAKE_VERSION", "Version: mr13.4.1.1\n")
	start := time.Now()
	err := CheckRTPengine(t.Context(), "")
	// The child sleeps 60 s.
	if took := time.Since(start); !errors.Is(err, exec.ErrWaitDelay) || took > 30*time.Second {
		t.Errorf("CheckRTPengine() = %v after %v, want %v within 30 s", err, took, exec.ErrWaitDelay)
	}
}

// useFakeRTPengine makes the test binary the test's RTPengine and
// returns the file where it records its starts.
func useFakeRTPengine(t *testing.T) string {
	t.Helper()
	oldPath, oldWait := rtpengine, versionWait
	t.Cleanup(func() { rtpengine, versionWait = oldPath, oldWait })
	rtpengine = os.Args[0]
	// On a busy host the test binary can take a minute to start.
	versionWait = 5 * time.Minute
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

// startedPID returns the PID of the RTPengine last started.
func startedPID(t *testing.T, starts string) int {
	t.Helper()
	pid, err := lastPID(started(t, starts))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// lastPID returns the PID that starts the last of lines. A signal to 0 or
// less would reach the test's own process group, or every process.
func lastPID(lines []string) (int, error) {
	if len(lines) == 0 {
		return 0, errors.New("RTPengine never started")
	}
	// Without the space after it, the PID may be cut.
	last := lines[len(lines)-1]
	first, _, ok := strings.Cut(last, " ")
	pid, err := strconv.Atoi(first)
	if !ok || err != nil || pid <= 1 {
		return 0, fmt.Errorf("RTPengine's start %q has no PID", last)
	}
	return pid, nil
}

func TestLastPID(t *testing.T) {
	for _, tc := range []struct {
		lines []string
		want  int // 0 for an error
	}{
		{[]string{"41 --config-file=a\n"}, 41},
		{[]string{"41 a\n", "52 a\n"}, 52},
		{nil, 0},
		{[]string{"41 a\n", "\n"}, 0},
		{[]string{"4"}, 0},
		{[]string{"x a\n"}, 0},
		{[]string{" 41 a\n"}, 0},
		{[]string{"-41 a\n"}, 0},
		{[]string{"0 a\n"}, 0},
		{[]string{"1 a\n"}, 0},
		{[]string{"99999999999999999999 a\n"}, 0},
	} {
		if got, err := lastPID(tc.lines); got != tc.want || (err != nil) != (tc.want == 0) {
			t.Errorf("lastPID(%q) = %d, %v, want %d", tc.lines, got, err, tc.want)
		}
	}
}

// gone reports whether the RTPengine last started has exited.
func gone(t *testing.T, starts string) bool {
	t.Helper()
	return syscall.Kill(startedPID(t, starts), 0) == syscall.ESRCH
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

// A line that RTPengine writes in two parts reaches stderr whole, and so does
// one that the relay logs between them.
func TestRTPengineLogsWholeLines(t *testing.T) {
	useFakeRTPengine(t)
	t.Setenv("RELAY_FAKE_LOG", "1")
	log := filepath.Join(t.TempDir(), "stderr")
	f, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	t.Cleanup(func() {
		os.Stderr = old
		_ = f.Close()
	})
	os.Stderr = f
	e := demoEndpoint(t)
	rtp, err := startRTPengine(e)
	if err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() { rtp.stop(slog.New(slog.DiscardHandler)) })
	t.Cleanup(stop)
	conn, err := dialBackend(t.Context(), e.RelayBackend.Port, rtp.exited)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// The pong comes after the first part.
	_ = conn.SetDeadline(time.Now().Add(time.Minute))
	if _, err := io.WriteString(conn, "k1 d7:command4:pinge"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readNG(bufio.NewReader(conn)); err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintln(os.Stderr, "the relay's line")
	_ = conn.Close()
	select {
	case <-rtp.exited:
	case <-time.After(time.Minute):
		t.Fatal("RTPengine did not exit")
	}
	stop()
	select {
	case <-rtp.copied:
	default:
		t.Error("the copy did not end with RTPengine")
	}
	got, err := os.ReadFile(log)
	if want := "the relay's line\nhalf a line, the rest\n"; err != nil || string(got) != want {
		t.Errorf("stderr %q, %v, want %q", got, err, want)
	}
}

// writes keeps what each Write got, and fails them all.
type writes []string

func (w *writes) Write(b []byte) (int, error) {
	*w = append(*w, string(b))
	return 0, errors.New("write failed")
}

func TestCopyLines(t *testing.T) {
	long := strings.Repeat("x", maxLine)
	for _, tc := range []struct {
		name, in string
		want     writes
	}{
		{"nothing", "", nil},
		{"lines", "a\n\nb\n", writes{"a\n", "\n", "b\n"}},
		{"no newline at the end", "a\nb", writes{"a\n", "b\n"}},
		{"a line too long", long + "y\nb\n", writes{long + "\n", "y\n", "b\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got writes
			copyLines(&got, io.NopCloser(strings.NewReader(tc.in)), make(chan struct{}))
			if !slices.Equal(got, tc.want) {
				t.Errorf("%d writes %.80q, want %d %.80q", len(got), got, len(tc.want), tc.want)
			}
		})
	}
}

// stop returns only once RTPengine's last output is copied.
func TestStopWaitsForOutput(t *testing.T) {
	old := rtpengine
	t.Cleanup(func() { rtpengine = old })
	rtpengine = "true"
	rtp, err := startRTPengine(demoEndpoint(t))
	if err != nil {
		t.Fatal(err)
	}
	rtp.copied = make(chan struct{})
	time.AfterFunc(100*time.Millisecond, func() { close(rtp.copied) })
	rtp.stop(slog.New(slog.DiscardHandler))
	select {
	case <-rtp.copied:
	default:
		t.Error("stop returned before the output was copied")
	}
}

// RTPengine's exit shows at once, and stop returns, while a child of
// RTPengine keeps its output open.
func TestRTPengineChildKeepsOutput(t *testing.T) {
	useFakeRTPengine(t)
	t.Setenv("RELAY_FAKE_CHILD", "1")
	t.Setenv("RELAY_FAKE_EXIT", "1")
	e := demoEndpoint(t)
	start := time.Now()
	rtp, err := startRTPengine(e)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := dialBackend(t.Context(), e.RelayBackend.Port, rtp.exited)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	<-rtp.exited
	rtp.stop(slog.New(slog.DiscardHandler))
	// The child sleeps 60 s.
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("stop returned after %v, want 30 s at most", took)
	}
}

func TestDemoMediaNeedsBackend(t *testing.T) {
	old := rtpengine
	t.Cleanup(func() { rtpengine = old })
	rtpengine = "true"
	// Nothing listens on the port: the held listener goes.
	e := demoEndpoint(t)
	relaytest.Release(uint16(e.RelayBackend.Port))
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
	// The test kept no copy of the listener it handed over. A rebind of the
	// port would race other processes on the host for it.
	if listens(t, int(e.RelayBackend.Port)) {
		t.Error("the test still listens on relayBackend's port after RTPengine exited")
	}
}

// listens reports whether this process has a TCP listener on port.
func listens(t *testing.T, port int) bool {
	t.Helper()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fds {
		fd, _ := strconv.Atoi(f.Name())
		sa, err := syscall.Getsockname(fd)
		if a, ok := sa.(*syscall.SockaddrInet4); err != nil || !ok || a.Port != port {
			continue
		}
		if v, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_ACCEPTCONN); err == nil && v == 1 {
			return true
		}
	}
	return false
}

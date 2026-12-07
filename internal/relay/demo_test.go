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
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// With RELAY_FAKE_RTPENGINE set, the test binary is RTPengine: it writes
// its pid to that file, listens on --listen-tcp-ng and answers each NG
// request with pong, or with RELAY_FAKE_EXIT exits once connected.
func TestMain(m *testing.M) {
	if pidFile := os.Getenv("RELAY_FAKE_RTPENGINE"); pidFile != "" {
		fakeRTPengine(pidFile)
		return
	}
	os.Exit(m.Run())
}

func fakeRTPengine(pidFile string) {
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		os.Exit(3)
	}
	addr := strings.TrimPrefix(os.Args[len(os.Args)-1], "--listen-tcp-ng=")
	l, err := net.Listen("tcp4", addr)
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
	r := bufio.NewReader(c)
	for {
		req, err := readNG(r)
		if err != nil {
			os.Exit(0)
		}
		cookie, _, _ := strings.Cut(string(req), " ")
		_, _ = io.WriteString(c, cookie+" d6:result4:ponge")
	}
}

func freePort(t *testing.T) uint16 {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return uint16(l.Addr().(*net.TCPAddr).Port)
}

func demoBlock(t *testing.T) endpoint.Block {
	ip := netip.MustParseAddr("127.0.0.1")
	return endpoint.Block{LocalIP: ip, AdvertisedIP: netip.MustParseAddr("192.0.2.7"), MediaFirst: 20000, MediaLast: 20255,
		RelayBackend: endpoint.Listener{Transport: "TCP", BindIP: ip, Port: freePort(t)}}
}

func TestRTPengineArgs(t *testing.T) {
	b := demoBlock(t)
	b.RelayBackend.Port = 26001
	want := []string{"--config-file=none", "--foreground", "--log-stderr", "--table=-1", "--interface=127.0.0.1!192.0.2.7",
		"--port-min=20000", "--port-max=20255", "--listen-tcp-ng=127.0.0.1:26001"}
	if got := rtpengineArgs(b); !slices.Equal(got, want) {
		t.Errorf("argv %q", got)
	}
}

// fakeDemo runs DemoMedia with the test binary as RTPengine.
func fakeDemo(t *testing.T, ctx context.Context) (gate *net.UDPConn, pidFile string, done <-chan error) {
	t.Helper()
	old := rtpengine
	t.Cleanup(func() { rtpengine = old })
	rtpengine = os.Args[0]
	pidFile = filepath.Join(t.TempDir(), "pid")
	t.Setenv("RELAY_FAKE_RTPENGINE", pidFile)
	gate = udp(t)
	ch := make(chan error, 1)
	go func() { ch <- DemoMedia(ctx, demoBlock(t), gate, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	return gate, pidFile, ch
}

func gone(t *testing.T, pidFile string) bool {
	t.Helper()
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(string(b))
	return syscall.Kill(pid, 0) == syscall.ESRCH
}

func TestDemoMediaGatesToRTPengine(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	gate, pidFile, done := fakeDemo(t, ctx)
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
	if !gone(t, pidFile) {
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
	err := DemoMedia(t.Context(), demoBlock(t), udp(t), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil || !strings.Contains(err.Error(), "rtpengine exited before it listened") {
		t.Errorf("DemoMedia: %v", err)
	}
}

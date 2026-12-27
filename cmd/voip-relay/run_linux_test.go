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

package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/internal/relay"
	"github.com/thc1006/dra-voip/internal/relay/relaytest"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// With FAKE_RTPENGINE set, the test binary is RTPengine, which runs until
// it is stopped. The test listens on --listen-tcp-ng in its place, unless
// FAKE_RTPENGINE is ng: RTPengine then answers there a list with no call
// and anything else with pong. Its --version prints FAKE_RTPENGINE_VERSION,
// or mr13.4.1.1.
func TestMain(m *testing.M) {
	if os.Getenv("FAKE_RTPENGINE") != "" && os.Args[len(os.Args)-1] == "--version" {
		fmt.Fprintln(os.Stderr, "Version:", cmp.Or(os.Getenv("FAKE_RTPENGINE_VERSION"), "mr13.4.1.1"))
		os.Exit(0)
	}
	switch os.Getenv("FAKE_RTPENGINE") {
	case "ng":
		fakeNG(strings.TrimPrefix(os.Args[len(os.Args)-1], "--listen-tcp-ng="))
	case "":
		stop, err := relaytest.Serve()
		if err != nil {
			panic(err)
		}
		code := m.Run()
		stop()
		os.Exit(code)
	}
	select {}
}

// fakeNG answers the NG requests of one connection on addr. A request is
// one read: the relay sends the next only after the reply.
func fakeNG(addr string) {
	l, err := relaytest.Listen(addr)
	if err != nil {
		os.Exit(4)
	}
	c, err := l.Accept()
	if err != nil {
		os.Exit(5)
	}
	buf := make([]byte, 4096)
	for {
		n, err := c.Read(buf)
		if err != nil {
			os.Exit(0)
		}
		cookie, req, _ := strings.Cut(string(buf[:n]), " ")
		reply := " d6:result4:ponge"
		if strings.Contains(req, "7:command4:list") {
			reply = " d5:callsle6:result2:oke"
		}
		if _, err := c.Write([]byte(cookie + reply)); err != nil {
			os.Exit(0)
		}
	}
}

// node answers AuthorizeStart with reply and the other ops but RetireEpoch
// with OK, and sends each op it gets to asked, AuthorizeStart with its v
// and ReportDrainComplete with its report.
type node struct {
	reply authority.Reply
	asked chan string
}

func (n node) AuthorizeStart(_ context.Context, _ authority.Caller, v int) authority.Reply {
	n.asked <- fmt.Sprintf("AuthorizeStart v%d", v)
	return n.reply
}
func (n node) ConfirmStart(context.Context, authority.Caller, string) authority.Reply {
	n.asked <- authority.OpConfirmStart
	return authority.Reply{Result: authority.OK}
}
func (n node) ReadyToRegister(context.Context, authority.Caller, string) authority.Reply {
	n.asked <- authority.OpReadyToRegister
	return authority.Reply{Result: authority.OK}
}
func (node) RetireEpoch(context.Context, authority.Caller, string) authority.Reply {
	return authority.Reply{Result: authority.BadRequest}
}
func (n node) ReportDraining(context.Context, authority.Caller, string) authority.Reply {
	n.asked <- authority.OpReportDraining
	return authority.Reply{Result: authority.OK}
}
func (n node) ReportDrainComplete(_ context.Context, _ authority.Caller, r authority.Request) authority.Reply {
	n.asked <- fmt.Sprintf("%s %d %s %s", r.Op, r.Seq, r.Digest, r.Answer)
	return authority.Reply{Result: authority.OK}
}

// hostBlock is a block on one of the host's IPv4 addresses whose gate
// port is free.
func hostBlock(t *testing.T) endpoint.Block {
	t.Helper()
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		p, err := netip.ParsePrefix(a.String())
		if err != nil || !p.Addr().Is4() || p.Addr().IsLoopback() {
			continue
		}
		ip := p.Addr().String()
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip)})
		if err != nil {
			continue
		}
		port := int64(c.LocalAddr().(*net.UDPAddr).Port)
		_ = c.Close()
		b, err := endpoint.ParseBlock(endpoint.RawBlock{Realm: "lab", LocalIP: ip, AdvertisedIP: ip, MediaFirst: 20000, MediaLast: 20255,
			GateIngress:   endpoint.RawListener{Transport: "UDP", BindIP: ip, Port: port},
			RelayBackend:  endpoint.RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: 26001},
			KamailioSetID: 1, Authority: "dra"})
		if err == nil {
			return b
		}
	}
	if os.Getenv("CI") == "true" {
		t.Fatal("no IPv4 address for a gate")
	}
	t.Skip("no IPv4 address that a block may use")
	return endpoint.Block{}
}

// fakeNode serves reply on a config directory with endpoint.json for b,
// and returns the ops it gets and its server.
func fakeNode(t *testing.T, b endpoint.Block, reply authority.Reply) (<-chan string, *authority.Server) {
	t.Helper()
	dir := fdDir(t)
	j, err := files.EndpointJSON("4f9b2c1e-7a3d-4e5f-9b8c-1d2e3f4a5b6c", b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, files.EndpointName), j, files.EndpointMode); err != nil {
		t.Fatal(err)
	}
	asked := make(chan string, 100)
	s, err := authority.Listen(dir, node{reply, asked}, func(string, int, int) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	oldMount, oldJournal, oldReady, oldTerm := mountDir, journalDir, readySocket, terminationLog
	t.Cleanup(func() { mountDir, journalDir, readySocket, terminationLog = oldMount, oldJournal, oldReady, oldTerm })
	mountDir, journalDir = dir, t.TempDir()
	readySocket = filepath.Join(fdDir(t), "ready.sock")
	terminationLog = filepath.Join(t.TempDir(), "termination-log")
	return asked, s
}

func TestRejectionInTerminationMessage(t *testing.T) {
	fakeNode(t, hostBlock(t), authority.Reply{Result: authority.Revoked, Detail: "the claim was unprepared"})
	var stderr bytes.Buffer
	if rc := run([]string{"run"}, &stderr); rc != 1 {
		t.Errorf("exit %d, stderr %q", rc, stderr.String())
	}
	if msg, err := os.ReadFile(terminationLog); err != nil || string(msg) != "AuthorizeStart: Revoked: the claim was unprepared" {
		t.Errorf("termination message %q, %v", msg, err)
	}
}

func TestOldNodeEndsProtocol2(t *testing.T) {
	// A node without protocol 2 refuses the v, not the op.
	asked, _ := fakeNode(t, hostBlock(t), authority.Reply{Result: authority.BadRequest, Detail: "unknown v 2"})
	useFakeRTPengine(t)
	if rc := run([]string{"run", "--protocol=2"}, &bytes.Buffer{}); rc != 1 {
		t.Errorf("exit %d", rc)
	}
	if msg, err := os.ReadFile(terminationLog); err != nil || string(msg) != "AuthorizeStart: BadRequest: unknown v 2" {
		t.Errorf("termination message %q, %v", msg, err)
	}
	if n := len(asked); n != 1 || <-asked != "AuthorizeStart v2" {
		t.Errorf("%d requests, want one AuthorizeStart of v 2", n)
	}
}

func TestRunHoldsEpochUntilSIGTERM(t *testing.T) {
	b := hostBlock(t)
	asked, _ := fakeNode(t, b, authority.Reply{Result: authority.OK, Epoch: "0123456789abcdef0123456789abcdef"})
	var stderr syncBuffer
	done := startRun(t, []string{"run"}, &stderr)
	for end := time.Now().Add(10 * time.Second); relay.Probe(readySocket) != nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not ready: %s", stderr.String())
		}
	}
	// The gate is bound: a second bind of its port fails.
	if c, err := relay.BindGate(files.EndpointListener{Transport: "UDP", BindIP: b.GateIngress.BindIP.String(), Port: int64(b.GateIngress.Port)}); err == nil {
		_ = c.Close()
		t.Error("the gate's port was free")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if rc := <-done; rc != 0 || !strings.Contains(stderr.String(), "holding an epoch") {
		t.Errorf("exit %d, stderr %q", rc, stderr.String())
	}
	if _, err := os.Stat(terminationLog); err == nil {
		t.Error("termination message after SIGTERM")
	}
	// A regression guard: without --protocol the relay speaks G1's v 1,
	// sends neither ConfirmStart nor ReadyToRegister and keeps no journal.
	if n := len(asked); n != 1 || <-asked != "AuthorizeStart v1" {
		t.Errorf("%d requests, want one AuthorizeStart of v 1", n)
	}
	if _, err := os.Stat(filepath.Join(journalDir, files.JournalName)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("journal under protocol 1: %v", err)
	}
}

func TestRunNeedsEndpoint(t *testing.T) {
	fakeNode(t, hostBlock(t), authority.Reply{Result: authority.OK})
	if err := os.Chmod(filepath.Join(mountDir, files.EndpointName), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"run"}, &bytes.Buffer{}); rc != 1 {
		t.Errorf("exit %d", rc)
	}
	if msg, _ := os.ReadFile(terminationLog); !strings.Contains(string(msg), "endpoint.json has mode") {
		t.Errorf("termination message %q", msg)
	}
}

// syncBuffer is a bytes.Buffer the relay writes while the test reads it.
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

// startRun runs run with args in the background until it returns or the
// test ends. Call it after fakeNode, whose cleanup resets what run reads.
func startRun(t *testing.T, args []string, stderr *syncBuffer) <-chan int {
	done := make(chan int, 1)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		done <- run(args, stderr)
	}()
	t.Cleanup(func() {
		// c keeps a SIGTERM from ending the test binary once run returned;
		// run misses those sent before it set up its handler.
		c := make(chan os.Signal, 1)
		signal.Notify(c, syscall.SIGTERM)
		defer signal.Stop(c)
		end := time.Now().Add(10 * time.Second)
		for {
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
			<-c
			select {
			case <-ended:
				return
			case <-time.After(100 * time.Millisecond):
			}
			if time.Now().After(end) {
				t.Errorf("run still going after SIGTERM; stderr: %s", stderr.String())
				return
			}
		}
	})
	return done
}

// useFakeRTPengine puts the test binary first on PATH as rtpengine.
func useFakeRTPengine(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	if err := os.Symlink(os.Args[0], filepath.Join(bin, "rtpengine")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_RTPENGINE", "1")
}

// A relay that would run an RTPengine without the CVE fix ends before
// it asks for an epoch, and says why in its termination message.
func TestOldRTPengineInTerminationMessage(t *testing.T) {
	for _, args := range [][]string{{"run", "--protocol=2"}, {"run", "--demo-media"}} {
		t.Run(args[1], func(t *testing.T) {
			asked, _ := fakeNode(t, hostBlock(t), authority.Reply{Result: authority.OK, Epoch: "0123456789abcdef0123456789abcdef"})
			useFakeRTPengine(t)
			t.Setenv("FAKE_RTPENGINE_VERSION", "mr13.4.1.0")
			if rc := run(args, &bytes.Buffer{}); rc != 1 {
				t.Errorf("exit %d, want 1", rc)
			}
			want := `rtpengine "mr13.4.1.0": CVE-2025-53399 is fixed from mr13.4.1.1 on`
			if msg, err := os.ReadFile(terminationLog); err != nil || !strings.HasSuffix(string(msg), want) {
				t.Errorf("termination message %q, %v; want one ending in %q", msg, err, want)
			}
			if len(asked) != 0 {
				t.Errorf("the node got %s, want no request", <-asked)
			}
		})
	}
}

// An RTPengine whose version the operator accepts does not end the relay.
func TestAcceptedRTPengine(t *testing.T) {
	asked, _ := fakeNode(t, hostBlock(t), authority.Reply{Result: authority.Revoked, Detail: "the claim was unprepared"})
	useFakeRTPengine(t)
	t.Setenv("FAKE_RTPENGINE_VERSION", "mr13.4.1.0")
	if rc := run([]string{"run", "--protocol=2", "--accept-rtpengine-version=mr13.4.1.0"}, &bytes.Buffer{}); rc != 1 {
		t.Errorf("exit %d", rc)
	}
	if n := len(asked); n != 1 || <-asked != "AuthorizeStart v2" {
		t.Errorf("%d requests, want one AuthorizeStart of v 2", n)
	}
}

func TestProtocol2ConfirmsBeforeRTPengine(t *testing.T) {
	asked, _ := fakeNode(t, hostBlock(t), authority.Reply{Result: authority.OK, Epoch: "0123456789abcdef0123456789abcdef"})
	useFakeRTPengine(t)
	var stderr syncBuffer
	done := startRun(t, []string{"run", "--protocol=2"}, &stderr)
	for _, want := range []string{"AuthorizeStart v2", authority.OpConfirmStart} {
		select {
		case got := <-asked:
			if got != want {
				t.Fatalf("request %s, want %s", got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no %s; stderr: %s", want, stderr.String())
		}
	}
	// Sent, ConfirmStart is answered: RTPengine starts and stops.
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if rc := <-done; rc != 0 || !strings.Contains(stderr.String(), "rtpengine started") {
		t.Errorf("exit %d, stderr %q", rc, stderr.String())
	}
	if rs, err := journal.Records(filepath.Join(journalDir, files.JournalName)); err != nil || len(rs) != 0 {
		t.Errorf("journal %v, %v; want an empty one", rs, err)
	}
}

func TestDemoModeInTerminationMessage(t *testing.T) {
	// The test holds the relayBackend port from its pick to the relay's
	// connection, so no other process can take it.
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	b := hostBlock(t)
	b.RelayBackend.Port = uint16(l.Addr().(*net.TCPAddr).Port)
	fakeNode(t, b, authority.Reply{Result: authority.OK, Epoch: "0123456789abcdef0123456789abcdef"})
	useFakeRTPengine(t)
	var stderr syncBuffer
	done := startRun(t, []string{"run", "--demo-media"}, &stderr)
	_ = l.SetDeadline(time.Now().Add(10 * time.Second))
	c, err := l.Accept()
	if err != nil {
		t.Fatalf("no connection to relayBackend: %v; stderr: %s", err, stderr.String())
	}
	defer func() { _ = c.Close() }()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if rc := <-done; rc != 0 {
		t.Errorf("exit %d, stderr %q", rc, stderr.String())
	}
	if msg, err := os.ReadFile(terminationLog); err != nil || string(msg) != "demo media mode, without ConfirmStart" {
		t.Errorf("termination message %q, %v", msg, err)
	}
}

// A relay of protocol 2 is ready once it is registered, goes through the
// whole drain against the node socket, and its last report's OK ends it
// with 0.
func TestProtocol2Drains(t *testing.T) {
	b := hostBlock(t)
	// The fake RTPengine takes the listener held on the port, which
	// another process cannot bind meanwhile.
	b.RelayBackend.Port = relaytest.Reserve(t)
	if l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", b.RelayBackend.Port)); err == nil {
		defer func() { _ = l.Close() }()
	}
	const epoch = "0123456789abcdef0123456789abcdef"
	asked, s := fakeNode(t, b, authority.Reply{Result: authority.OK, Epoch: epoch})
	useFakeRTPengine(t)
	t.Setenv("FAKE_RTPENGINE", "ng")
	var stderr syncBuffer
	done := startRun(t, []string{"run", "--protocol=2"}, &stderr)
	// The seal of an empty journal, and RTPengine's empty list.
	report := "ReportDrainComplete 1 e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855 d5:callsle6:result2:oke"
	for _, want := range []string{"AuthorizeStart v2", authority.OpConfirmStart, authority.OpReadyToRegister, authority.OpReportDraining, report} {
		select {
		case got := <-asked:
			if got != want {
				t.Fatalf("request %q, want %q; stderr: %s", got, want, stderr.String())
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no %s; stderr: %s", want, stderr.String())
		}
		if want == authority.OpReadyToRegister {
			if relay.Probe(readySocket) == nil {
				t.Error("ready before Registered")
			}
			s.Push(os.Getpid(), authority.Push{V: 2, Push: authority.PushRegistered, Epoch: epoch})
			for end := time.Now().Add(10 * time.Second); relay.Probe(readySocket) != nil; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("not ready once registered; stderr: %s", stderr.String())
				}
			}
			s.Push(os.Getpid(), authority.Push{V: 2, Push: authority.PushDrainRequest, Epoch: epoch, DeadlineMs: 30000})
		}
	}
	select {
	case rc := <-done:
		if rc != 0 {
			t.Errorf("exit %d, stderr %q", rc, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("still running after the report's OK; stderr: %s", stderr.String())
	}
	if seal, err := journal.Sealed(filepath.Join(journalDir, files.JournalName)); err != nil || seal.Seq != 1 || seal.ID != epoch {
		t.Errorf("journal's seal %+v, %v", seal, err)
	}
	if _, err := os.Stat(terminationLog); err == nil {
		t.Error("termination message after a planned end")
	}
}

// The log shows each connection to dra-voip-node: after a restart, one
// more, and none for a dial that fails.
func TestLogsConnections(t *testing.T) {
	b := hostBlock(t)
	b.RelayBackend.Port = relaytest.Reserve(t)
	if l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", b.RelayBackend.Port)); err == nil {
		defer func() { _ = l.Close() }()
	}
	reply := authority.Reply{Result: authority.OK, Epoch: "0123456789abcdef0123456789abcdef"}
	asked, s := fakeNode(t, b, reply)
	// Closed after startRun's cleanup, whose drain reports to it.
	t.Cleanup(func() { _ = s.Close() })
	useFakeRTPengine(t)
	t.Setenv("FAKE_RTPENGINE", "ng")
	var stderr syncBuffer
	startRun(t, []string{"run", "--protocol=2"}, &stderr)
	connected := func(want int) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			got := strings.Count(stderr.String(), `msg="connected to dra-voip-node"`)
			if got == want {
				return
			}
			if got > want || time.Now().After(end) {
				t.Fatalf("%d connections logged, want %d; stderr: %s", got, want, stderr.String())
			}
		}
	}
	for op := ""; op != authority.OpReadyToRegister; {
		select {
		case op = <-asked:
		case <-time.After(10 * time.Second):
			t.Fatalf("no %s; stderr: %s", authority.OpReadyToRegister, stderr.String())
		}
	}
	connected(1)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Long enough for a dial that fails, 500 ms after the end.
	time.Sleep(time.Second)
	connected(1)
	s, err := authority.Listen(mountDir, node{reply, make(chan string, 100)}, func(string, int, int) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	connected(2)
}

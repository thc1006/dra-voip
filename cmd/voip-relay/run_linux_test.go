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
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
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
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// With FAKE_RTPENGINE set, the test binary is RTPengine, which runs until
// it is stopped. The test listens on --listen-tcp-ng in its place.
func TestMain(m *testing.M) {
	if os.Getenv("FAKE_RTPENGINE") != "" {
		select {}
	}
	os.Exit(m.Run())
}

// node answers AuthorizeStart with reply, ConfirmStart and ReadyToRegister
// with OK, and sends each op it gets to asked, AuthorizeStart with its v.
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
func (node) ReportDraining(context.Context, authority.Caller, string) authority.Reply {
	return authority.Reply{Result: authority.BadRequest}
}
func (node) ReportDrainComplete(context.Context, authority.Caller, authority.Request) authority.Reply {
	return authority.Reply{Result: authority.BadRequest}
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
// and returns the ops it gets.
func fakeNode(t *testing.T, b endpoint.Block, reply authority.Reply) <-chan string {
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
	return asked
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
	asked := fakeNode(t, hostBlock(t), authority.Reply{Result: authority.BadRequest, Detail: "unknown v 2"})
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
	asked := fakeNode(t, b, authority.Reply{Result: authority.OK, Epoch: "0123456789abcdef0123456789abcdef"})
	var stderr syncBuffer
	done := make(chan int, 1)
	go func() { done <- run([]string{"run"}, &stderr) }()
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

func TestProtocol2ConfirmsBeforeRTPengine(t *testing.T) {
	asked := fakeNode(t, hostBlock(t), authority.Reply{Result: authority.OK, Epoch: "0123456789abcdef0123456789abcdef"})
	useFakeRTPengine(t)
	var stderr syncBuffer
	done := make(chan int, 1)
	go func() { done <- run([]string{"run", "--protocol=2"}, &stderr) }()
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
	done := make(chan int, 1)
	go func() { done <- run([]string{"run", "--demo-media"}, &stderr) }()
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

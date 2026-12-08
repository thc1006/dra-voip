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
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/relay"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// With FAKE_RTPENGINE set, the test binary is RTPengine: it listens on
// --listen-tcp-ng, creates that file once connected and waits.
func TestMain(m *testing.M) {
	if connected := os.Getenv("FAKE_RTPENGINE"); connected != "" {
		l, err := net.Listen("tcp4", strings.TrimPrefix(os.Args[len(os.Args)-1], "--listen-tcp-ng="))
		if err != nil {
			os.Exit(4)
		}
		if _, err := l.Accept(); err != nil {
			os.Exit(5)
		}
		_ = os.WriteFile(connected, nil, 0o600)
		select {}
	}
	os.Exit(m.Run())
}

// node answers AuthorizeStart with reply. After an OK it gives the same
// reply to the same process and AlreadyAuthorized to another one.
type node struct {
	reply authority.Reply
	given *atomic.Int64
}

func (n node) AuthorizeStart(_ context.Context, c authority.Caller) authority.Reply {
	if n.reply.Result != authority.OK {
		return n.reply
	}
	if n.given.CompareAndSwap(0, int64(c.PID)) || n.given.Load() == int64(c.PID) {
		return n.reply
	}
	return authority.Reply{Result: authority.AlreadyAuthorized, Detail: "epoch held"}
}
func (node) ConfirmStart(context.Context, authority.Caller, string) authority.Reply {
	return authority.Reply{Result: authority.BadRequest}
}
func (node) RetireEpoch(context.Context, authority.Caller, string) authority.Reply {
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

// fakeNode serves reply on a config directory with endpoint.json for b.
func fakeNode(t *testing.T, b endpoint.Block, reply authority.Reply) {
	t.Helper()
	dir := fdDir(t)
	j, err := files.EndpointJSON("4f9b2c1e-7a3d-4e5f-9b8c-1d2e3f4a5b6c", b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, files.EndpointName), j, files.EndpointMode); err != nil {
		t.Fatal(err)
	}
	s, err := authority.Listen(dir, node{reply, new(atomic.Int64)}, func(string, int, int) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	oldMount, oldReady, oldTerm := mountDir, readySocket, terminationLog
	t.Cleanup(func() { mountDir, readySocket, terminationLog = oldMount, oldReady, oldTerm })
	mountDir = dir
	readySocket = filepath.Join(fdDir(t), "ready.sock")
	terminationLog = filepath.Join(t.TempDir(), "termination-log")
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

func TestRunHoldsEpochUntilSIGTERM(t *testing.T) {
	b := hostBlock(t)
	fakeNode(t, b, authority.Reply{Result: authority.OK, Epoch: "0123456789abcdef0123456789abcdef"})
	var stderr syncBuffer
	done := make(chan int, 1)
	go func() { done <- run([]string{"run", "--demo-authorize-twice"}, &stderr) }()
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
	if rc := <-done; rc != 0 || !strings.Contains(stderr.String(), "holding an epoch") ||
		!strings.Contains(stderr.String(), `msg="second AuthorizeStart" result=OK epoch=0123456789abcdef0123456789abcdef`) {
		t.Errorf("exit %d, stderr %q", rc, stderr.String())
	}
	if _, err := os.Stat(terminationLog); err == nil {
		t.Error("termination message after SIGTERM")
	}
}

func TestAuthorizeLogsRefusal(t *testing.T) {
	fakeNode(t, hostBlock(t), authority.Reply{Result: authority.AlreadyAuthorized, Detail: "epoch held"})
	var stderr bytes.Buffer
	if rc := run([]string{"authorize"}, &stderr); rc != 0 ||
		!strings.Contains(stderr.String(), `msg=AuthorizeStart result=AlreadyAuthorized epoch="" detail="epoch held"`) {
		t.Errorf("exit %d, stderr %q", rc, stderr.String())
	}
}

func TestAuthorizeNeedsNode(t *testing.T) {
	old := mountDir
	t.Cleanup(func() { mountDir = old })
	mountDir = t.TempDir()
	var stderr bytes.Buffer
	if rc := run([]string{"authorize"}, &stderr); rc != 1 || !strings.Contains(stderr.String(), "voip-relay authorize: dial unix") {
		t.Errorf("exit %d, stderr %q", rc, stderr.String())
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

func TestDemoModeInTerminationMessage(t *testing.T) {
	fakeNode(t, hostBlock(t), authority.Reply{Result: authority.OK, Epoch: "0123456789abcdef0123456789abcdef"})
	bin := t.TempDir()
	if err := os.Symlink(os.Args[0], filepath.Join(bin, "rtpengine")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	connected := filepath.Join(t.TempDir(), "connected")
	t.Setenv("FAKE_RTPENGINE", connected)
	var stderr syncBuffer
	done := make(chan int, 1)
	go func() { done <- run([]string{"run", "--demo-media"}, &stderr) }()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(connected); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("RTPengine not connected: %s", stderr.String())
		}
	}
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

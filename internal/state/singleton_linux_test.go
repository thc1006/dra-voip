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

package state

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// socketName is unique to the test and the process, so tests never take
// the name a real node or another test run holds.
func socketName(t *testing.T, suffix string) string {
	return fmt.Sprintf("@dra-voip-node-test-%d-%s-%s", os.Getpid(), t.Name(), suffix)
}

// bind holds name until the test ends.
func bind(t *testing.T, name string) {
	t.Helper()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
	if err != nil {
		t.Fatalf("bind %s: %v", name, err)
	}
	t.Cleanup(func() { _ = l.Close() })
}

func releaseAtEnd(t *testing.T, l *Lock) {
	t.Cleanup(func() {
		if err := l.Close(); err != nil {
			t.Error(err)
		}
	})
}

func TestLockNames(t *testing.T) {
	if SocketName != "@dra-voip-node" || LockPath != "/var/lib/dra-voip/lock" {
		t.Errorf("SocketName %q, LockPath %q", SocketName, LockPath)
	}
}

func TestSocketHeldFailsAtOnce(t *testing.T) {
	name := socketName(t, "a")
	bind(t, name)
	path := filepath.Join(t.TempDir(), "lock")

	start := time.Now()
	l, err := AcquireLock(name, path)
	elapsed := time.Since(start)
	if err == nil {
		_ = l.Close()
		t.Fatal("AcquireLock succeeded while the socket was bound")
	}
	if !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), "another dra-voip-node holds "+name) {
		t.Errorf("error %q does not say the socket is held", err)
	}
	if elapsed >= 500*time.Millisecond {
		t.Errorf("AcquireLock took %v with the socket held", elapsed)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("lock file opened before the socket was bound: %v", err)
	}
}

func TestLockHeldFailsAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	first, err := AcquireLock(socketName(t, "first"), path)
	if err != nil {
		t.Fatal(err)
	}
	releaseAtEnd(t, first)

	// Another netns would bind the same name again; a second name stands
	// in for it here.
	second := socketName(t, "second")
	start := time.Now()
	l, err := AcquireLock(second, path)
	elapsed := time.Since(start)
	if err == nil {
		_ = l.Close()
		t.Fatal("AcquireLock succeeded while the lock file was locked")
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) || !strings.Contains(err.Error(), path) {
		t.Errorf("error %q does not say %s is locked", err, path)
	}
	if elapsed >= 500*time.Millisecond {
		t.Errorf("AcquireLock took %v with the lock file locked", elapsed)
	}
	// The failed AcquireLock let go of its socket.
	bind(t, second)
}

func TestLockFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock")
	l, err := AcquireLock(socketName(t, "new"), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 || fi.Size() != 0 {
		t.Fatalf("lock file %v, error %v", fi.Mode(), err)
	}

	// An existing lock file is used as it is, and Close leaves it.
	l, err = AcquireLock(socketName(t, "again"), path)
	if err != nil {
		t.Fatalf("AcquireLock on an existing lock file: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("lock file gone after Close: %v", err)
	}

	// Anything but a regular file is refused.
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	fifo := filepath.Join(dir, "fifo")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for i, p := range []string{link, fifo, dir} {
		if l, err := AcquireLock(socketName(t, fmt.Sprint(i)), p); err == nil {
			_ = l.Close()
			t.Errorf("%s: AcquireLock succeeded", p)
		}
	}
}

func TestPathNameRefused(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "node.sock")
	if l, err := AcquireLock(sock, filepath.Join(dir, "lock")); err == nil {
		_ = l.Close()
		t.Fatal("AcquireLock took a socket path, which another mount would not see")
	}
	if _, err := os.Lstat(sock); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("socket file created: %v", err)
	}
}

// A holder of the name that is not a node, because it runs as another
// user or does not accept, does not stop the start: the lock file alone
// keeps other nodes out.
func TestSocketHeldByNoNode(t *testing.T) {
	for _, c := range []struct {
		name string
		hold func(t *testing.T, name string)
	}{
		{"other user", func(t *testing.T, name string) {
			bind(t, name)
			old := euid
			euid = func() int { return os.Geteuid() + 1 }
			t.Cleanup(func() { euid = old })
		}},
		{"not listening", func(t *testing.T, name string) {
			fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = syscall.Close(fd) })
			if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: name}); err != nil {
				t.Fatalf("bind %s: %v", name, err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			name := socketName(t, "held")
			c.hold(t, name)
			path := filepath.Join(t.TempDir(), "lock")
			l, err := AcquireLock(name, path)
			if err != nil {
				t.Fatalf("AcquireLock: %v, want the lock file alone taken", err)
			}
			releaseAtEnd(t, l)
			if l, err := AcquireLock(socketName(t, "second"), path); err == nil {
				_ = l.Close()
				t.Error("a second AcquireLock took the locked lock file")
			}
		})
	}
}

// open reports whether c has nothing to read and its peer has not
// closed it, without reading.
func open(t *testing.T, c *net.UnixConn) bool {
	t.Helper()
	rc, err := c.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var rerr error
	if err := rc.Control(func(fd uintptr) {
		_, _, rerr = syscall.Recvfrom(int(fd), make([]byte, 1), syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
	}); err != nil {
		t.Fatal(err)
	}
	return errors.Is(rerr, syscall.EAGAIN)
}

// The holder keeps maxHeld connections open until Close, which frees the
// socket and the flock before it ends them.
func TestLockHoldsConnections(t *testing.T) {
	name, path := socketName(t, "held"), filepath.Join(t.TempDir(), "lock")
	l, err := AcquireLock(name, path)
	if err != nil {
		t.Fatal(err)
	}
	var conns []*net.UnixConn
	for range maxHeld + 1 {
		c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: name, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		conns = append(conns, c)
	}
	// Accepted last, so the others were accepted before it.
	extra := conns[maxHeld]
	if err := extra.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := extra.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("connection %d past the limit: read %d, %v, want EOF", maxHeld+1, n, err)
	}
	for i, c := range conns[:maxHeld] {
		if !open(t, c) {
			t.Fatalf("connection %d ended before Close", i+1)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	c := conns[0]
	if err := c.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("connection 1 after Close: read %d, %v, want EOF", n, err)
	}
	next, err := AcquireLock(name, path)
	if err != nil {
		t.Fatalf("AcquireLock at the end of a held connection: %v", err)
	}
	releaseAtEnd(t, next)
}

// A node that reads a held connection until its end must find the flock
// and the socket name free then.
func TestLockCloseEndsConnectionsLast(t *testing.T) {
	name, path := socketName(t, "last"), filepath.Join(t.TempDir(), "lock")
	l, err := AcquireLock(name, path)
	if err != nil {
		t.Fatal(err)
	}
	orig := closeHeld
	t.Cleanup(func() { closeHeld = orig })
	called := false
	closeHeld = func(conns []*net.UnixConn) {
		closeHeld, called = orig, true
		next, err := AcquireLock(name, path)
		if err != nil {
			t.Errorf("AcquireLock as the held connections end: %v", err)
		} else {
			_ = next.Close()
		}
		orig(conns)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Error("Close did not end the held connections")
	}
}

// A connection made while Close runs ends too, and the lock is free after.
func TestLockCloseWhileDialing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	for i := range 20 {
		name := socketName(t, fmt.Sprint(i))
		l, err := AcquireLock(name, path)
		if err != nil {
			t.Fatal(err)
		}
		conns := make(chan *net.UnixConn, 1000)
		dialed := make(chan struct{})
		go func() {
			defer close(conns)
			for n := 0; ; n++ {
				c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: name, Net: "unix"})
				if err != nil {
					return
				}
				conns <- c
				if n == 2 {
					close(dialed)
				}
			}
		}()
		<-dialed
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		for c := range conns {
			if err := c.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("round %d: a connection made during Close read %v, want its end", i, err)
			}
			_ = c.Close()
		}
		next, err := AcquireLock(name, path)
		if err != nil {
			t.Fatalf("round %d: AcquireLock after Close: %v", i, err)
		}
		_ = next.Close()
	}
}

// A node's check of the holder, which ends at once, does not keep a slot:
// after maxHeld of them the holder still keeps the next connection.
func TestLockKeepsConnectionAfterChecks(t *testing.T) {
	name, path := socketName(t, "held"), filepath.Join(t.TempDir(), "lock")
	l, err := AcquireLock(name, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	for range maxHeld {
		if _, _, err := peer(name); err != nil {
			t.Fatal(err)
		}
	}
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: name, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the connection after %d checks read %v, want it kept until Close", maxHeld, err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("the connection after Close read %v, want EOF", err)
	}
}

// A node that tries the lock while its holder closes it takes the socket
// as well, never the flock alone.
func TestLockRacingClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	for i := range 500 {
		name := socketName(t, fmt.Sprint(i))
		l, err := AcquireLock(name, path)
		if err != nil {
			t.Fatal(err)
		}
		tried, got := make(chan struct{}), make(chan *Lock)
		go func() {
			for n := 0; ; n++ {
				w, err := AcquireLock(name, path)
				if err == nil {
					got <- w
					return
				}
				if n == 0 {
					close(tried)
				}
			}
		}()
		<-tried
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		w := <-got
		bound := w.sock != nil
		_ = w.Close()
		if !bound {
			t.Fatalf("round %d: the lock was taken without the socket", i)
		}
	}
}

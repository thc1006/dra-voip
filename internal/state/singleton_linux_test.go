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
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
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

// fakeHolder holds name and the flock on path as a node would; each
// connection it accepts goes to accepted, kept open unless closeAtOnce,
// as releases before connections were kept did.
type fakeHolder struct {
	sock     *net.UnixListener
	file     *os.File
	accepted chan time.Time
	stopped  chan struct{} // closed when the accept loop returns
	conns    []net.Conn
}

func holdLock(t *testing.T, name, path string, closeAtOnce bool) *fakeHolder {
	t.Helper()
	sock, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	f, err := LockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h := &fakeHolder{sock: sock, file: f, accepted: make(chan time.Time, 100), stopped: make(chan struct{})}
	go func() {
		defer close(h.stopped)
		for {
			c, err := sock.Accept()
			if err != nil {
				return
			}
			h.conns = append(h.conns, c)
			if closeAtOnce {
				_ = c.Close()
			}
			h.accepted <- time.Now()
		}
	}()
	t.Cleanup(h.release)
	return h
}

// release frees the flock, then the socket, then ends the connections.
func (h *fakeHolder) release() {
	_ = h.file.Close()
	_ = h.sock.Close()
	<-h.stopped
	for _, c := range h.conns {
		_ = c.Close()
	}
}

type waitResult struct {
	l   *Lock
	err error
}

// waitLock runs WaitLock in the background and returns its result
// channel and the channel of the errors it gave to waiting.
func waitLock(ctx context.Context, name, path string, retry time.Duration) (chan waitResult, chan error) {
	done, waits := make(chan waitResult, 1), make(chan error, 10)
	go func() {
		l, err := WaitLock(ctx, name, path, retry, func(err error) { waits <- err })
		done <- waitResult{l, err}
	}()
	return done, waits
}

// firstWait returns the first error WaitLock gave to waiting.
func firstWait(t *testing.T, waits chan error) error {
	t.Helper()
	select {
	case err := <-waits:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("WaitLock did not wait within 5 s")
	}
	return nil
}

func result(t *testing.T, done chan waitResult, d time.Duration) waitResult {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(d):
		t.Fatalf("WaitLock did not return within %v", d)
	}
	return waitResult{}
}

// The end of the held connection, not the retry interval, wakes the waiter.
func TestWaitLockWakesAtEnd(t *testing.T) {
	name, path := socketName(t, "held"), filepath.Join(t.TempDir(), "lock")
	h := holdLock(t, name, path, false)
	done, waits := waitLock(t.Context(), name, path, time.Hour)
	select {
	case <-h.accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("WaitLock did not connect to the holder")
	}
	if err := firstWait(t, waits); !errors.Is(err, syscall.EADDRINUSE) {
		t.Errorf("waiting got %v, want the held socket", err)
	}
	h.release()
	r := result(t, done, 5*time.Second)
	if r.err != nil {
		t.Fatalf("WaitLock after the holder ended: %v", r.err)
	}
	releaseAtEnd(t, r.l)
	if len(waits) != 0 {
		t.Errorf("waiting called %d more times", len(waits))
	}
}

// A holder that closes connections at once is tried again every retry,
// not in a loop.
func TestWaitLockRetriesHolderThatCloses(t *testing.T) {
	name, path := socketName(t, "held"), filepath.Join(t.TempDir(), "lock")
	h := holdLock(t, name, path, true)
	const retry = 50 * time.Millisecond
	done, _ := waitLock(t.Context(), name, path, retry)
	// A round connects at most four times: three checks of the holder by
	// AcquireLock and the wait.
	const n = 10
	var first, last time.Time
	for i := range n {
		select {
		case at := <-h.accepted:
			if i == 0 {
				first = at
			}
			last = at
		case <-time.After(5 * time.Second):
			t.Fatalf("connection %d to the holder: none within 5 s", i+1)
		}
	}
	if d := last.Sub(first); d < 2*retry {
		t.Errorf("%d connections within %v, want %v or more", n, d, 2*retry)
	}
	h.release()
	r := result(t, done, 5*time.Second)
	if r.err != nil {
		t.Fatalf("WaitLock after the holder ended: %v", r.err)
	}
	releaseAtEnd(t, r.l)
}

// The wait ends with ctx, and its error names the holder.
func TestWaitLockEndsWithContext(t *testing.T) {
	name, path := socketName(t, "held"), filepath.Join(t.TempDir(), "lock")
	first, err := AcquireLock(name, path)
	if err != nil {
		t.Fatal(err)
	}
	releaseAtEnd(t, first)
	const uid = "0b6c2a51-7e3f-4d0a-9c1e-5f2d8a4b6e7c"
	orig := readCgroup
	t.Cleanup(func() { readCgroup = orig })
	readCgroup = func(pid int) (string, error) {
		if pid != os.Getpid() {
			return "", fs.ErrNotExist
		}
		return "0::/kubepods.slice/kubepods-pod" + strings.ReplaceAll(uid, "-", "_") + ".slice/cri-containerd-1.scope\n", nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	done, _ := waitLock(ctx, name, path, time.Hour)
	r := result(t, done, 5*time.Second)
	if r.err == nil {
		_ = r.l.Close()
		t.Fatal("WaitLock took a held lock")
	}
	holder := fmt.Sprintf("pid %d, Pod %s", os.Getpid(), uid)
	if !errors.Is(r.err, context.DeadlineExceeded) || !errors.Is(r.err, syscall.EADDRINUSE) || !strings.Contains(r.err.Error(), holder) {
		t.Errorf("WaitLock = %v, want the deadline and the holder, %s", r.err, holder)
	}
}

// A free lock or any other error returns at once, without waiting.
func TestWaitLockFree(t *testing.T) {
	dir := t.TempDir()
	done, waits := waitLock(t.Context(), socketName(t, "free"), filepath.Join(dir, "lock"), time.Hour)
	r := result(t, done, 5*time.Second)
	if r.err != nil {
		t.Fatal(r.err)
	}
	releaseAtEnd(t, r.l)
	done, waits2 := waitLock(t.Context(), socketName(t, "dir"), dir, time.Hour)
	if r := result(t, done, 5*time.Second); r.err == nil {
		_ = r.l.Close()
		t.Error("WaitLock took a directory as its lock file")
	}
	if len(waits)+len(waits2) != 0 {
		t.Errorf("waiting called %d times", len(waits)+len(waits2))
	}
}

// A flock held without the socket, as by a node in another network
// namespace, is waited for too.
func TestWaitLockFlockOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	f, err := LockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	done, waits := waitLock(t.Context(), socketName(t, "free"), path, 50*time.Millisecond)
	if err := firstWait(t, waits); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Errorf("waiting got %v, want the held flock", err)
	}
	_ = f.Close()
	r := result(t, done, 5*time.Second)
	if r.err != nil {
		t.Fatalf("WaitLock after the flock was released: %v", r.err)
	}
	releaseAtEnd(t, r.l)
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

// A socket held by a process that is not a node is not waited on: the
// end of the flock alone frees the lock.
func TestWaitLockForeignSocket(t *testing.T) {
	name, path := socketName(t, "held"), filepath.Join(t.TempDir(), "lock")
	bind(t, name)
	old := euid
	euid = func() int { return os.Geteuid() + 1 }
	t.Cleanup(func() { euid = old })
	f, err := LockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done, waits := waitLock(ctx, name, path, 50*time.Millisecond)
	if err := firstWait(t, waits); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Errorf("waiting got %v, want the held flock", err)
	}
	_ = f.Close()
	r := result(t, done, 5*time.Second)
	if r.err != nil {
		t.Fatalf("WaitLock after the flock was released: %v", r.err)
	}
	releaseAtEnd(t, r.l)
}

// A holder in another process that closes the lock frees it at the end
// of the held connection; one that is killed, within the retry interval
// at most, since the kernel closes its files in no set order.
func TestWaitLockHolderProcess(t *testing.T) {
	for _, c := range []struct {
		kill  bool
		retry time.Duration
	}{{false, time.Hour}, {true, 100 * time.Millisecond}} {
		t.Run(fmt.Sprint("killed=", c.kill), func(t *testing.T) {
			name, path := socketName(t, "held"), filepath.Join(t.TempDir(), "lock")
			cmd := exec.Command(os.Args[0], "-test.run=^TestWaitLockHolderChild$")
			cmd.Env = append(os.Environ(), "DRAVOIP_HOLDER_CHILD="+name+"\n"+path)
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
			b := make([]byte, 5)
			if _, err := io.ReadFull(out, b); err != nil || string(b) != "held\n" {
				t.Fatalf("the child said %q, %v; want held", b, err)
			}
			done, waits := waitLock(t.Context(), name, path, c.retry)
			if err := firstWait(t, waits); !errors.Is(err, syscall.EADDRINUSE) {
				t.Errorf("waiting got %v, want the held socket", err)
			}
			if c.kill {
				err = cmd.Process.Kill()
			} else {
				err = stdin.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			r := result(t, done, min(c.retry, time.Second)+2*time.Second)
			if r.err != nil {
				t.Fatal(r.err)
			}
			releaseAtEnd(t, r.l)
		})
	}
}

// TestWaitLockHolderChild holds the lock for TestWaitLockHolderProcess
// until its stdin ends.
func TestWaitLockHolderChild(t *testing.T) {
	name, path, ok := strings.Cut(os.Getenv("DRAVOIP_HOLDER_CHILD"), "\n")
	if !ok {
		t.Skip("run by TestWaitLockHolderProcess")
	}
	l, err := AcquireLock(name, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stdout.WriteString("held\n"); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	if err := l.Close(); err != nil {
		t.Fatal(err)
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

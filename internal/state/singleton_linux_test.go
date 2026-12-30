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
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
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

// A socket a node holds fails at once, naming the holder's PID and Pod.
func TestSocketHeldFailsAtOnce(t *testing.T) {
	name := socketName(t, "a")
	bind(t, name)
	path := filepath.Join(t.TempDir(), "lock")
	const uid = "0b6c2a51-7e3f-4d0a-9c1e-5f2d8a4b6e7c"
	orig := readCgroup
	t.Cleanup(func() { readCgroup = orig })
	readCgroup = func(pid int) (string, error) {
		if pid != os.Getpid() {
			return "", fs.ErrNotExist
		}
		return "0::/kubepods.slice/kubepods-pod" + strings.ReplaceAll(uid, "-", "_") + ".slice/cri-containerd-1.scope\n", nil
	}

	start := time.Now()
	l, err := AcquireLock(name, path)
	elapsed := time.Since(start)
	if err == nil {
		_ = l.Close()
		t.Fatal("AcquireLock succeeded while the socket was bound")
	}
	holder := fmt.Sprintf("pid %d, Pod %s", os.Getpid(), uid)
	if !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), "another dra-voip-node holds "+name) || !strings.Contains(err.Error(), holder) {
		t.Errorf("error %q does not say the socket is held, by %s", err, holder)
	}
	if elapsed >= 500*time.Millisecond {
		t.Errorf("AcquireLock took %v with the socket held", elapsed)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("lock file opened before the socket was bound: %v", err)
	}
}

// fullQueue binds name to a listener with a backlog of one that does not
// accept, fills its queue, and returns the listener's fd.
func fullQueue(t *testing.T, name string) int {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	// An abstract name starts with a NUL byte.
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: "\x00" + name[1:]}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Listen(fd, 1); err != nil {
		t.Fatal(err)
	}
	for {
		c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: name, Net: "unix"})
		if errors.Is(err, syscall.EAGAIN) {
			return fd
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
	}
}

// A holder whose queue stays full is not taken for a process that is not
// a node: the start fails after queueWait, without the flock. The clock is
// synctest's, so the wait does not depend on the host's load.
func TestSocketQueueFullFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		name := socketName(t, "full")
		fullQueue(t, name)
		path := filepath.Join(t.TempDir(), "lock")
		start := time.Now()
		l, err := AcquireLock(name, path)
		if err == nil {
			_ = l.Close()
			t.Fatal("AcquireLock took the flock while the socket's holder was unknown")
		}
		if !errors.Is(err, syscall.EAGAIN) || !strings.Contains(err.Error(), "holder unknown") {
			t.Errorf("error %q, want EAGAIN and the holder unknown", err)
		}
		if waited := time.Since(start); waited < queueWait || waited > queueWait+queueStep {
			t.Errorf("AcquireLock failed after %v, want %v to %v", waited, queueWait, queueWait+queueStep)
		}
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("lock file opened while the socket's holder was unknown: %v", err)
		}
	})
}

// A full queue whose listener is not found in /proc fails the start too.
// The child binds the name and does not listen.
func TestSocketQueueFullNoListener(t *testing.T) {
	name := socketName(t, "bound")
	boundChild(t, name)
	orig := dialUnix
	t.Cleanup(func() { dialUnix = orig })
	dialUnix = func(string, *net.UnixAddr, *net.UnixAddr) (*net.UnixConn, error) { return nil, syscall.EAGAIN }
	synctest.Test(t, func(t *testing.T) {
		l, err := AcquireLock(name, filepath.Join(t.TempDir(), "lock"))
		if err == nil {
			_ = l.Close()
		}
		if !errors.Is(err, syscall.EAGAIN) || !strings.Contains(err.Error(), "holder unknown") {
			t.Errorf("AcquireLock: %v, want EAGAIN and the holder unknown", err)
		}
	})
}

// A queue that drains within the wait shows the holder: here this
// process, as a node. The holder drains it 200 ms after AcquireLock's
// first dial, so only a dial after a wait can name it.
func TestSocketQueueDrains(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		name := socketName(t, "drains")
		var drained sync.WaitGroup
		drainLater(t, fullQueue(t, name), &drained)
		start := time.Now()
		l, err := AcquireLock(name, filepath.Join(t.TempDir(), "lock"))
		waited := time.Since(start)
		drained.Wait()
		if err == nil {
			_ = l.Close()
			t.Fatal("AcquireLock took a socket this process holds")
		}
		if !strings.Contains(err.Error(), "another dra-voip-node holds "+name) || waited < 200*time.Millisecond {
			t.Errorf("error %q after %v, want the holder named a node after the drain at 200ms", err, waited)
		}
	})
}

// drainLater accepts and closes the connections queued on the listener
// fd 200 ms from now, in a goroutine of drained.
func drainLater(t *testing.T, fd int, drained *sync.WaitGroup) {
	t.Helper()
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	drained.Go(func() {
		time.Sleep(200 * time.Millisecond) //nolint:forbidigo // synctest's clock: the holder accepts after the first dial
		for {
			c, _, err := syscall.Accept(fd)
			if err != nil {
				return
			}
			_ = syscall.Close(c)
		}
	})
}

// A holder that binds the name between the refused check and the second
// bind gets the same wait for its full queue. Here the first listener
// closes before the first dial, and this process binds the name with a
// full queue right after it, draining it 200 ms later.
func TestSocketRebindQueueDrains(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		name := socketName(t, "rebind")
		first, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = first.Close() })
		var drained sync.WaitGroup
		dials := 0
		orig := dialUnix
		t.Cleanup(func() { dialUnix = orig })
		dialUnix = func(network string, laddr, raddr *net.UnixAddr) (*net.UnixConn, error) {
			dials++
			if dials > 1 {
				return orig(network, laddr, raddr)
			}
			_ = first.Close()
			c, err := orig(network, laddr, raddr)
			drainLater(t, fullQueue(t, name), &drained)
			return c, err
		}
		start := time.Now()
		l, err := AcquireLock(name, filepath.Join(t.TempDir(), "lock"))
		waited := time.Since(start)
		drained.Wait()
		if err == nil {
			_ = l.Close()
			t.Fatal("AcquireLock took a socket this process holds")
		}
		if !strings.Contains(err.Error(), "another dra-voip-node holds "+name) || waited < 200*time.Millisecond {
			t.Errorf("error %q after %v, want the holder named a node after the drain at 200ms", err, waited)
		}
	})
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

// boundChild starts a process that binds name and does not listen, and
// returns its PID and a function that has it listen. It ends with the test.
func boundChild(t *testing.T, name string) (pid int, listen func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestBoundChild$")
	cmd.Env = append(os.Environ(), "DRAVOIP_LOCK_CHILD="+name)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		_ = cmd.Wait()
	})
	out := bufio.NewReader(stdout)
	wait := func(want string) {
		if got, err := out.ReadString('\n'); err != nil || got != want {
			t.Errorf("the child wrote %q, %v; want %q", got, err, want)
		}
	}
	wait("bound\n")
	return cmd.Process.Pid, func() {
		if _, err := io.WriteString(in, "listen\n"); err != nil {
			t.Error(err)
		}
		wait("listening\n")
	}
}

func TestBoundChild(t *testing.T) {
	name := os.Getenv("DRAVOIP_LOCK_CHILD")
	if name == "" {
		t.Skip("run by boundChild")
	}
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: name}); err != nil {
		t.Fatalf("bind %s: %v", name, err)
	}
	_, _ = os.Stdout.WriteString("bound\n")
	in := bufio.NewReader(os.Stdin)
	if _, err := in.ReadString('\n'); err != nil {
		return
	}
	if err := syscall.Listen(fd, 1); err != nil {
		t.Fatal(err)
	}
	_, _ = os.Stdout.WriteString("listening\n")
	_, _ = in.ReadString('\n')
}

// The holder answers after the third dial: the start fails and names it.
func TestSocketAnswersLater(t *testing.T) {
	name := socketName(t, "later")
	pid, listen := boundChild(t, name)
	synctest.Test(t, func(t *testing.T) {
		dials := 0
		orig := dialUnix
		t.Cleanup(func() { dialUnix = orig })
		dialUnix = func(network string, laddr, raddr *net.UnixAddr) (*net.UnixConn, error) {
			c, err := orig(network, laddr, raddr)
			if dials++; dials == 3 {
				listen()
			}
			return c, err
		}
		l, err := AcquireLock(name, filepath.Join(t.TempDir(), "lock"))
		if err == nil {
			_ = l.Close()
			t.Fatal("AcquireLock took a socket another process holds")
		}
		if want := fmt.Sprintf("another dra-voip-node holds %s in this network namespace, pid %d", name, pid); !strings.Contains(err.Error(), want) {
			t.Errorf("error %q, want %q", err, want)
		}
	})
}

// A name that becomes free is bound, also after a queue that stayed full.
func TestSocketFreedIsBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		name := socketName(t, "freed")
		first, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = first.Close() })
		start := time.Now()
		orig := dialUnix
		t.Cleanup(func() { dialUnix = orig })
		dialUnix = func(network string, laddr, raddr *net.UnixAddr) (*net.UnixConn, error) {
			if time.Since(start) <= queueWait {
				return nil, syscall.EAGAIN
			}
			_ = first.Close()
			return orig(network, laddr, raddr)
		}
		l, err := AcquireLock(name, filepath.Join(t.TempDir(), "lock"))
		if err != nil {
			t.Fatal(err)
		}
		releaseAtEnd(t, l)
		if l.sock == nil {
			t.Error("the lock was taken without the socket")
		}
	})
}

// beOtherUser has AcquireLock take itself for another user than this
// process's until the test ends.
func beOtherUser(t *testing.T) {
	old := euid
	euid = func() int { return os.Geteuid() + 1 }
	t.Cleanup(func() { euid = old })
}

// The lock file decides when the holder is another user's process or,
// after queueWait, when it never answers. The log has its PID and user,
// or the error.
func TestSocketHeldByNoNode(t *testing.T) {
	for _, c := range []struct {
		name   string
		hold   func(t *testing.T, name string)
		wait   time.Duration
		holder string
	}{
		{"other user", func(t *testing.T, name string) {
			bind(t, name)
			beOtherUser(t)
		}, 0, fmt.Sprintf("pid %d, uid %d", os.Getpid(), os.Geteuid())},
		{"other user, full queue", func(t *testing.T, name string) {
			fullQueue(t, name)
			beOtherUser(t)
		}, queueWait, fmt.Sprintf("pid %d, uid %d", os.Getpid(), os.Geteuid())},
		{"never listens", func(t *testing.T, name string) { boundChild(t, name) }, queueWait, "connection refused"},
	} {
		t.Run(c.name, func(t *testing.T) {
			name := socketName(t, "held")
			c.hold(t, name)
			var warned bytes.Buffer
			defer func(l *slog.Logger, w io.Writer, flags int) {
				slog.SetDefault(l)
				log.SetOutput(w)
				log.SetFlags(flags)
			}(slog.Default(), log.Writer(), log.Flags())
			slog.SetDefault(slog.New(slog.NewTextHandler(&warned, nil)))
			synctest.Test(t, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "lock")
				start := time.Now()
				l, err := AcquireLock(name, path)
				if err != nil {
					t.Fatalf("AcquireLock: %v, want the lock file alone taken", err)
				}
				releaseAtEnd(t, l)
				if waited := time.Since(start); waited < c.wait || waited > c.wait+queueStep {
					t.Errorf("AcquireLock took %v, want %v to %v", waited, c.wait, c.wait+queueStep)
				}
				if l, err := AcquireLock(socketName(t, "second"), path); err == nil {
					_ = l.Close()
					t.Error("a second AcquireLock took the locked lock file")
				}
			})
			if w := warned.String(); strings.Count(w, "level=WARN") != 1 || !strings.Contains(w, c.holder) {
				t.Errorf("log %q, want one warning with %q", w, c.holder)
			}
		})
	}
}

// The holder closes each connection at once, and still holds the lock.
func TestLockClosesConnections(t *testing.T) {
	name, path := socketName(t, "closes"), filepath.Join(t.TempDir(), "lock")
	l, err := AcquireLock(name, path)
	if err != nil {
		t.Fatal(err)
	}
	releaseAtEnd(t, l)
	for i := range 3 {
		c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: name, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if n, err := c.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("connection %d: read %d, %v, want EOF at once", i+1, n, err)
		}
		_ = c.Close()
	}
	if next, err := AcquireLock(name, filepath.Join(t.TempDir(), "lock")); err == nil {
		_ = next.Close()
		t.Error("AcquireLock took a socket the holder still binds")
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

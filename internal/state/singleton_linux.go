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
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/internal/proc"
)

// maxHeld bounds the connections a Lock keeps; anyone may connect.
const maxHeld = 8

// readCgroup is a variable for tests.
var readCgroup = proc.ReadCgroup

// Lock holds the node's single-instance locks: an exclusive flock on the
// lock file and, unless a process that is not a node holds it, a bound
// abstract socket.
type Lock struct {
	sock    *net.UnixListener // nil if not bound
	file    *os.File
	holding sync.WaitGroup
	conns   []*net.UnixConn // accepted on sock, closed last by Close
}

// AcquireLock binds the abstract socket name, then takes the flock on the
// lock file at path, creating the file if needed. Either fails at once if
// another node holds it. The socket excludes only nodes in the same network
// namespace, so the caller must run in the host's. Any process there may
// bind the name: a holder that does not accept on it as this user is not
// a node, and the flock alone decides.
func AcquireLock(name, path string) (*Lock, error) {
	if !strings.HasPrefix(name, "@") {
		return nil, fmt.Errorf("single-instance socket %q is not an abstract name", name)
	}
	addr := &net.UnixAddr{Name: name, Net: "unix"}
	sock, err := net.ListenUnix("unix", addr)
	var pid, uid int
	var perr error
	if errors.Is(err, syscall.EADDRINUSE) {
		pid, uid, perr = peer(name)
		// A node that closes its listener refuses the check, then frees the name.
		if errors.Is(perr, syscall.ECONNREFUSED) {
			if sock, err = net.ListenUnix("unix", addr); errors.Is(err, syscall.EADDRINUSE) {
				pid, uid, perr = peer(name)
			}
		}
	}
	switch {
	case errors.Is(err, syscall.EADDRINUSE):
		if perr == nil && uid == euid() {
			who := fmt.Sprintf("pid %d", pid)
			if cg, cerr := readCgroup(pid); cerr == nil {
				if uids := proc.PodUIDsInCgroup(cg); len(uids) == 1 {
					who += ", Pod " + uids[0]
				}
			}
			return nil, fmt.Errorf("another dra-voip-node holds %s in this network namespace, %s: %w", name, who, err)
		}
		holder := fmt.Sprintf("pid %d, uid %d", pid, uid)
		if perr != nil {
			holder = perr.Error()
		}
		slog.Warn("a process that is not a dra-voip-node holds the single-instance socket; only the lock file keeps other nodes out",
			"socket", name, "holder", holder)
	case err != nil:
		return nil, fmt.Errorf("bind %s: %w", name, err)
	}
	f, err := LockFile(path)
	if err != nil {
		if sock != nil {
			_ = sock.Close()
		}
		return nil, err
	}
	l := &Lock{sock: sock, file: f}
	if sock != nil {
		l.holding.Go(l.hold)
	}
	return l, nil
}

// WaitLock is AcquireLock that waits while another process holds the
// lock, until ctx ends. While a node holds the socket, it reads a
// connection to it until the node ends it, then tries again. Any other
// failed try waits retry first. waiting gets the first try's error.
func WaitLock(ctx context.Context, name, path string, retry time.Duration, waiting func(error)) (*Lock, error) {
	l, err := AcquireLock(name, path)
	if !held(err) {
		return l, err
	}
	waiting(err)
	for {
		if errors.Is(err, syscall.EADDRINUSE) {
			untilEnd(ctx, name)
			if ctx.Err() == nil {
				if l, err = AcquireLock(name, path); !held(err) {
					return l, err
				}
			}
		}
		t := time.NewTimer(retry)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, fmt.Errorf("%w: %w", context.Cause(ctx), err)
		case <-t.C:
		}
		if l, err = AcquireLock(name, path); !held(err) {
			return l, err
		}
	}
}

// untilEnd reads a connection to the socket bound to name until its
// holder ends it or ctx ends.
func untilEnd(ctx context.Context, name string) {
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: name, Net: "unix"})
	if err != nil {
		return
	}
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	_, _ = io.Copy(io.Discard, c)
	_ = c.Close()
}

// held reports whether err is AcquireLock's for a lock another holds.
func held(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE) || errors.Is(err, syscall.EWOULDBLOCK)
}

// peer connects to the socket bound to name and returns the PID and user
// its holder had when it listened.
func peer(name string) (pid, uid int, err error) {
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: name, Net: "unix"})
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = c.Close() }()
	rc, err := c.SyscallConn()
	if err != nil {
		return 0, 0, err
	}
	var cred *syscall.Ucred
	var cerr error
	err = rc.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	})
	if err = cmp.Or(err, cerr); err != nil {
		return 0, 0, err
	}
	return int(cred.Pid), int(cred.Uid), nil
}

// hold accepts connections until l's socket closes and keeps up to
// maxHeld open, so that a node waiting for the lock reads until Close.
// When full it drops those whose peer has gone, or else the new one.
func (l *Lock) hold() {
	for {
		c, err := l.sock.AcceptUnix()
		if err != nil {
			return
		}
		if len(l.conns) == maxHeld {
			l.conns = slices.DeleteFunc(l.conns, ended)
		}
		if len(l.conns) == maxHeld {
			_ = c.Close()
			continue
		}
		l.conns = append(l.conns, c)
	}
}

// ended closes c and reports true when its peer has closed it without
// sending data, as a node's check of the holder does at once.
func ended(c *net.UnixConn) bool {
	rc, err := c.SyscallConn()
	if err != nil {
		return false
	}
	var n int
	var rerr error
	if err := rc.Control(func(fd uintptr) {
		n, _, rerr = syscall.Recvfrom(int(fd), make([]byte, 1), syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
	}); err != nil || n != 0 || rerr != nil {
		return false
	}
	_ = c.Close()
	return true
}

// LockFile takes an exclusive flock on the regular file at path, creating
// it if needed, and fails at once if another process holds it. The lock
// lasts until the file is closed; the file stays.
func LockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("lock file %s is not a regular file", path)
	}
	if err == nil {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err != nil {
			err = fmt.Errorf("another process holds the flock on %s: %w", path, err)
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// Close releases the flock, then the socket, then ends the connections
// it holds, so that a node that reads one until its end finds both free.
// The lock file stays.
func (l *Lock) Close() error {
	err := l.file.Close()
	if l.sock != nil {
		err = errors.Join(err, l.sock.Close())
		l.holding.Wait()
	}
	closeHeld(l.conns)
	return err
}

// closeHeld ends the connections a Lock holds; a variable for tests.
var closeHeld = func(conns []*net.UnixConn) {
	for _, c := range conns {
		_ = c.Close()
	}
}

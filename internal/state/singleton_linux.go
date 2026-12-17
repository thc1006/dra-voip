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
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
)

// maxHeld bounds the connections a Lock keeps; anyone may connect.
const maxHeld = 8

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
	sock, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
	switch {
	case errors.Is(err, syscall.EADDRINUSE):
		pid, uid, perr := peer(name)
		if perr == nil && uid == euid() {
			return nil, fmt.Errorf("another dra-voip-node holds %s in this network namespace, pid %d: %w", name, pid, err)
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

// hold accepts connections until l's socket closes and keeps the first
// maxHeld open, so that a node waiting for the lock reads until Close.
// It closes the others, so that they never fill the backlog.
func (l *Lock) hold() {
	for {
		c, err := l.sock.AcceptUnix()
		if err != nil {
			return
		}
		if len(l.conns) == maxHeld {
			_ = c.Close()
			continue
		}
		l.conns = append(l.conns, c)
	}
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
	for _, c := range l.conns {
		_ = c.Close()
	}
	return err
}

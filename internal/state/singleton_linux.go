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
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/internal/proc"
)

// readCgroup and dialUnix are variables for tests.
var (
	readCgroup = proc.ReadCgroup
	dialUnix   = net.DialUnix
)

// Lock holds the node's single-instance locks: an exclusive flock on the
// lock file and, unless a process that is not a node holds it, a bound
// abstract socket.
type Lock struct {
	sock    *net.UnixListener // nil if not bound
	file    *os.File
	holding sync.WaitGroup
}

// AcquireLock binds the abstract socket name, then takes the flock on the
// lock file at path, creating the file if needed. Either fails if another
// node holds it. The socket excludes only nodes in the same network
// namespace, so the caller must run in the host's. Any process there may
// bind the name: a holder that does not answer as this user is not a
// node, and the flock alone decides. One that refuses the connection is
// asked again for up to queueWait first. One whose queue stays full for
// queueWait fails the start instead, unless /proc shows that only other
// users' processes listen on the name.
func AcquireLock(name, path string) (*Lock, error) {
	if !strings.HasPrefix(name, "@") {
		return nil, fmt.Errorf("single-instance socket %q is not an abstract name", name)
	}
	addr := &net.UnixAddr{Name: name, Net: "unix"}
	var sock *net.UnixListener
	var pid, uid int
	var err, perr error
	var deadline time.Time // queueWait after the first refusal
	// Ask a holder that refuses again, at once and then until the deadline.
	for {
		sock, err = net.ListenUnix("unix", addr)
		if !errors.Is(err, syscall.EADDRINUSE) {
			break
		}
		pid, uid, perr = peerWait(name)
		if !errors.Is(perr, syscall.ECONNREFUSED) {
			break
		}
		if deadline.IsZero() {
			deadline = time.Now().Add(queueWait)
			continue
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(queueStep)
	}
	if errors.Is(err, syscall.EADDRINUSE) && errors.Is(perr, syscall.EAGAIN) {
		if h, ok := otherListener(name); ok {
			pid, uid, perr = h.PID, h.UID, nil
		}
	}
	switch {
	// A queue that stays full may be a node's under a flood of connections:
	// the flock alone would let a node on another lock file start too.
	case errors.Is(err, syscall.EADDRINUSE) && errors.Is(perr, syscall.EAGAIN):
		return nil, fmt.Errorf("another process holds %s and its queue stays full, holder unknown: %w", name, perr)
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

// queueWait and queueStep bound how long AcquireLock dials again a holder
// that refuses the connection or whose queue is full.
const (
	queueWait = time.Second
	queueStep = 50 * time.Millisecond
)

// peerWait is peer, dialed again every queueStep for up to queueWait
// while the holder's queue is full.
func peerWait(name string) (pid, uid int, err error) {
	for deadline := time.Now().Add(queueWait); ; time.Sleep(queueStep) {
		pid, uid, err = peer(name)
		if !errors.Is(err, syscall.EAGAIN) || time.Now().After(deadline) {
			return pid, uid, err
		}
	}
}

// peer connects to the socket bound to name and returns the PID and user
// its holder had when it listened.
func peer(name string) (pid, uid int, err error) {
	c, err := dialUnix("unix", nil, &net.UnixAddr{Name: name, Net: "unix"})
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

// otherListener returns a process that listens on the socket name, if
// there is one and none of them runs as this user.
func otherListener(name string) (proc.Holder, bool) {
	hs, err := proc.UnixListeners(name)
	if err != nil || len(hs) == 0 || slices.ContainsFunc(hs, func(h proc.Holder) bool { return h.UID == euid() }) {
		return proc.Holder{}, false
	}
	return hs[0], true
}

// hold accepts each connection to l's socket and closes it, until the
// socket closes, so that the backlog never fills and another node's peer
// check gets the holder's credentials.
func (l *Lock) hold() {
	for {
		c, err := l.sock.AcceptUnix()
		if err != nil {
			return
		}
		_ = c.Close()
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

// Close releases the flock, then the socket. The lock file stays.
func (l *Lock) Close() error {
	err := l.file.Close()
	if l.sock != nil {
		err = errors.Join(err, l.sock.Close())
		l.holding.Wait()
	}
	return err
}

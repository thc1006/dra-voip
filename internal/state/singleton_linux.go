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
	"net"
	"os"
	"strings"
	"syscall"
)

// Lock holds the node's single-instance locks: a bound abstract socket and
// an exclusive flock on the lock file.
type Lock struct {
	sock *net.UnixListener
	file *os.File
}

// AcquireLock binds the abstract socket name, then takes the flock on the
// lock file at path, creating the file if needed. Either fails at once if
// held. The socket excludes only nodes in the same network namespace, so
// the caller must run in the host's.
func AcquireLock(name, path string) (*Lock, error) {
	if !strings.HasPrefix(name, "@") {
		return nil, fmt.Errorf("single-instance socket %q is not an abstract name", name)
	}
	sock, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
	if errors.Is(err, syscall.EADDRINUSE) {
		return nil, fmt.Errorf("another dra-voip-node holds %s in this network namespace: %w", name, err)
	}
	if err != nil {
		return nil, fmt.Errorf("bind %s: %w", name, err)
	}
	f, err := lockFile(path)
	if err != nil {
		_ = sock.Close()
		return nil, err
	}
	return &Lock{sock: sock, file: f}, nil
}

func lockFile(path string) (*os.File, error) {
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
	return errors.Join(l.file.Close(), l.sock.Close())
}

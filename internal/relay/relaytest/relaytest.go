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

// Package relaytest holds a test's listener on a port until the child
// process that serves the port takes it, so that no other process can
// bind the port in between, as one could after the test closed it
// (#3500).
package relaytest

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
)

// socketEnv names the Unix socket that hands out the held listeners.
const socketEnv = "RELAYTEST_LISTENERS"

var held = struct {
	sync.Mutex
	m map[int]*net.TCPListener
}{m: map[int]*net.TCPListener{}}

// Serve hands the held listeners to the test process's children over a
// Unix socket, which it names in the environment, until stop is called.
// TestMain calls it before the tests run.
func Serve() (stop func(), err error) {
	dir, err := os.MkdirTemp("", "relaytest")
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("unix", filepath.Join(dir, "sock"))
	if err == nil {
		err = os.Setenv(socketEnv, l.Addr().String())
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	go handOut(l)
	return func() {
		_ = l.Close()
		_ = os.RemoveAll(dir)
	}, nil
}

// Reserve returns a port on 127.0.0.1 with a listener held for a child
// until it takes the listener or t ends.
func Reserve(t testing.TB) uint16 {
	t.Helper()
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	held.Lock()
	held.m[port] = l
	held.Unlock()
	t.Cleanup(func() { Release(uint16(port)) })
	return uint16(port)
}

// Release closes the listener held for port, so that nothing listens
// there.
func Release(port uint16) {
	if l := take(int(port)); l != nil {
		_ = l.Close()
	}
}

func take(port int) *net.TCPListener {
	held.Lock()
	defer held.Unlock()
	l := held.m[port]
	delete(held.m, port)
	return l
}

// handOut answers each port asked on l with its held listener's file,
// or with none, and closes the test's copy.
func handOut(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = c.Close() }()
			var port int
			if _, err := fmt.Fscanln(c, &port); err != nil {
				return
			}
			tl := take(port)
			if tl == nil {
				_, _ = io.WriteString(c, "none")
				return
			}
			defer func() { _ = tl.Close() }()
			f, err := tl.File()
			if err != nil {
				return
			}
			defer func() { _ = f.Close() }()
			_, _, _ = c.(*net.UnixConn).WriteMsgUnix([]byte("ok"), syscall.UnixRights(int(f.Fd())), nil)
		}()
	}
}

// Listen returns, in a child of a test process that called Serve, the
// listener held for addr's port, or else a new one on addr.
func Listen(addr string) (net.Listener, error) {
	if path := os.Getenv(socketEnv); path != "" {
		if l, ok := heldFor(path, addr); ok {
			return l, nil
		}
	}
	return net.Listen("tcp4", addr)
}

func heldFor(path, addr string) (net.Listener, bool) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, false
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		return nil, false
	}
	defer func() { _ = c.Close() }()
	if _, err := fmt.Fprintln(c, port); err != nil {
		return nil, false
	}
	b, oob := make([]byte, 4), make([]byte, syscall.CmsgSpace(4))
	n, oobn, _, _, err := c.(*net.UnixConn).ReadMsgUnix(b, oob)
	if err != nil || string(b[:n]) != "ok" {
		return nil, false
	}
	msgs, err := syscall.ParseSocketControlMessage(oob[:oobn])
	if err != nil || len(msgs) != 1 {
		return nil, false
	}
	fds, err := syscall.ParseUnixRights(&msgs[0])
	if err != nil || len(fds) != 1 {
		return nil, false
	}
	f := os.NewFile(uintptr(fds[0]), "held listener")
	defer func() { _ = f.Close() }()
	l, err := net.FileListener(f)
	return l, err == nil
}

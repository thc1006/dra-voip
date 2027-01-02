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

package proc

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"
)

// Only a socket that listens on the name counts, not one that is
// connected to it.
func TestUnixListeners(t *testing.T) {
	name := fmt.Sprintf("@dra-voip-proc-test-%d", os.Getpid())
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: name, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	s, err := l.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	want := []Holder{{os.Getpid(), os.Geteuid()}}
	if got, err := UnixListeners(name); err != nil || !slices.Equal(got, want) {
		t.Errorf("UnixListeners(%q) = %v, %v, want %v", name, got, err, want)
	}
	if got, err := UnixListeners(name + "-other"); err != nil || len(got) != 0 {
		t.Errorf("UnixListeners of a free name = %v, %v, want none", got, err)
	}
	// The accepted connection keeps the name.
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := UnixListeners(name); err != nil || len(got) != 0 {
		t.Errorf("UnixListeners(%q) after its listener closed = %v, %v, want none", name, got, err)
	}
}

// A socket that no process holds, here in flight between two others, fails
// also next to one whose holder is found.
func TestSocketHoldersUnread(t *testing.T) {
	socket := func() (*os.File, uint64) {
		t.Helper()
		fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		f := os.NewFile(uintptr(fd), "socket")
		t.Cleanup(func() { _ = f.Close() })
		fi, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		return f, fi.Sys().(*syscall.Stat_t).Ino
	}
	holder, held := socket()
	sent, unread := socket()
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range pair {
		t.Cleanup(func() { _ = syscall.Close(fd) })
	}
	if err := syscall.Sendmsg(pair[0], []byte{0}, syscall.UnixRights(int(sent.Fd())), nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := sent.Close(); err != nil {
		t.Fatal(err)
	}
	want := []Holder{{os.Getpid(), os.Geteuid()}}
	if got, err := socketHolders([]uint64{held}); err != nil || !slices.Equal(got, want) {
		t.Errorf("the held socket: %v, %v, want %v", got, err, want)
	}
	child := exec.Command("sleep", "20")
	child.ExtraFiles = []*os.File{holder}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Process.Kill(); _ = child.Wait() }()
	if got, err := socketHolders([]uint64{held}); err != nil || len(got) != 2 || !slices.Contains(got, want[0]) || !slices.Contains(got, Holder{child.Process.Pid, os.Geteuid()}) {
		t.Errorf("held by this process and %d: %v, %v", child.Process.Pid, got, err)
	}
	if got, err := socketHolders([]uint64{held, unread}); err == nil {
		t.Errorf("with the socket in flight: %v, want an error", got)
	}
}

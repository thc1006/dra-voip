//go:build linux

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

package node

import (
	"net"
	"os"
	"os/exec"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

// childSocket starts a child process that alone holds a UDP socket, as
// RTPengine holds the media sockets of its relay, and returns the
// child and the socket's inode.
func childSocket(t *testing.T) (*exec.Cmd, uint64) {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	f, err := c.File()
	_ = c.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "60")
	cmd.ExtraFiles = []*os.File{f}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd, st.Ino
}

// selfPIDNS returns the inode of this process's PID namespace.
func selfPIDNS(t *testing.T) uint64 {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Stat("/proc/self/ns/pid", &st); err != nil {
		t.Fatal(err)
	}
	return st.Ino
}

func TestSocketOwners(t *testing.T) {
	own := ownSocket(t)
	child, held := childSocket(t)
	const nobody = 1 << 60
	owners, err := socketOwners([]uint64{own, held, nobody})
	if err != nil {
		t.Fatal(err)
	}
	ns := selfPIDNS(t)
	for _, c := range []struct {
		name  string
		inode uint64
		want  []owner
	}{
		{"this process's", own, []owner{{os.Getpid(), ns}}},
		{"the child's alone", held, []owner{{child.Process.Pid, ns}}},
		{"no one's", nobody, nil},
	} {
		if got := owners[c.inode]; !slices.Equal(got, c.want) {
			t.Errorf("%s socket: owners %v, want %v", c.name, got, c.want)
		}
	}
}

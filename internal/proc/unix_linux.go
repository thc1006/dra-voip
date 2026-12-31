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
	"os"
	"strconv"
	"strings"
)

// Holder is a process that holds a socket, with its effective user.
type Holder struct{ PID, UID int }

// UnixListeners returns the processes that hold a listening Unix socket
// bound to name in this network namespace. An abstract name starts with
// "@", and a path that does too is taken for one. It fails if no process
// that can be read holds one of the sockets.
func UnixListeners(name string) ([]Holder, error) {
	table, err := os.ReadFile("/proc/net/unix")
	if err != nil {
		return nil, err
	}
	var inodes []uint64
	for line := range strings.Lines(string(table)) {
		// Num RefCount Protocol Flags Type St Inode Path
		f := strings.Fields(line)
		if len(f) != 8 || f[3] != "00010000" || f[7] != name {
			continue
		}
		ino, err := strconv.ParseUint(f[6], 10, 64)
		if err != nil {
			return nil, err
		}
		inodes = append(inodes, ino)
	}
	return socketHolders(inodes)
}

// socketHolders returns the processes that hold the sockets inodes, and
// fails for a socket without one that can be read.
func socketHolders(inodes []uint64) ([]Holder, error) {
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var hs []Holder
	for _, ino := range inodes {
		n := len(hs)
		for _, p := range procs {
			pid, err := strconv.Atoi(p.Name())
			if err != nil {
				continue
			}
			if held, _ := HoldsSocket(pid, ino); !held {
				continue
			}
			if uid, err := effectiveUID(pid); err == nil {
				hs = append(hs, Holder{pid, uid})
			}
		}
		if len(hs) == n {
			return nil, fmt.Errorf("no process that can be read holds socket %d", ino)
		}
	}
	return hs, nil
}

// effectiveUID returns the effective user of process pid.
func effectiveUID(pid int) (int, error) {
	status, err := os.ReadFile(procPath(pid, "status"))
	if err != nil {
		return 0, err
	}
	_, uids, _ := strings.Cut(string(status), "\nUid:\t")
	_, uids, _ = strings.Cut(uids, "\t")
	euid, _, _ := strings.Cut(uids, "\t")
	return strconv.Atoi(euid)
}

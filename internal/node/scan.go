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
	"os"
	"slices"
	"strconv"

	"golang.org/x/sys/unix"
)

// owner is a process that holds a socket: its host PID and the inode of
// its PID namespace.
type owner struct {
	pid   int
	pidNS uint64
}

// socketOwners returns the processes in /proc that hold each socket of
// inodes. A process that ends or cannot be read meanwhile is left out,
// so a socket may have no owner.
func socketOwners(inodes []uint64) (map[uint64][]owner, error) {
	want := map[string]uint64{}
	for _, ino := range inodes {
		want["socket:["+strconv.FormatUint(ino, 10)+"]"] = ino
	}
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	owners := map[uint64][]owner{}
	for _, p := range procs {
		pid, err := strconv.Atoi(p.Name())
		if err != nil {
			continue
		}
		dir := "/proc/" + p.Name() + "/"
		fds, _ := os.ReadDir(dir + "fd")
		var held []uint64
		for _, fd := range fds {
			l, _ := os.Readlink(dir + "fd/" + fd.Name())
			if ino, ok := want[l]; ok && !slices.Contains(held, ino) {
				held = append(held, ino)
			}
		}
		var ns unix.Stat_t
		if len(held) == 0 || unix.Stat(dir+"ns/pid", &ns) != nil {
			continue
		}
		for _, ino := range held {
			owners[ino] = append(owners[ino], owner{pid, ns.Ino})
		}
	}
	return owners, nil
}

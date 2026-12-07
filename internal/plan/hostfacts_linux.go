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

package plan

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/hostcheck"
	"github.com/thc1006/dra-voip/internal/proc"
)

// CollectHost runs the probes of node-facts on this host.
func CollectHost() (HostFacts, error) {
	f := HostFacts{NetNSMode: proc.ProbeNetNSMode().String()}
	if err := checkStateDir(StateDir, 0); err != nil {
		f.StateDir = err.Error()
	}
	if err := proc.ProbePeerPidfd(); err != nil {
		f.PeerPidfd = err.Error()
	}
	switch vm, bound, err := hostcheck.VMGenID(); {
	case err != nil:
		f.VMGenID = err.Error()
	case vm && !bound:
		f.VMGenID = "a VM with no device bound to the vmgenid driver"
	}
	return f, nil
}

// Seams for tests: probes no test file system fails.
var (
	openDirect = func(path string) (int, error) {
		return unix.Open(path, unix.O_RDONLY|unix.O_DIRECT|unix.O_CLOEXEC, 0)
	}
	renameExchange = func(a, b string) error {
		return unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE)
	}
)

// checkStateDir checks dir as the node will: a directory, not a link, owned
// by uid with mode 0700, not on tmpfs, where O_DIRECT reads and
// RENAME_EXCHANGE work. It tries the last two in a directory of its own.
func checkStateDir(dir string, uid int) (err error) {
	var st unix.Stat_t
	if err := unix.Lstat(dir, &st); err != nil {
		return &os.PathError{Op: "lstat", Path: dir, Err: err}
	}
	switch {
	case st.Mode&unix.S_IFMT != unix.S_IFDIR:
		return fmt.Errorf("%s is not a directory", dir)
	case int(st.Uid) != uid:
		return fmt.Errorf("%s is owned by uid %d, not %d", dir, st.Uid, uid)
	case st.Mode&0o7777 != 0o700:
		return fmt.Errorf("%s has mode %04o, not 0700", dir, st.Mode&0o7777)
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(dir, &fs); err != nil {
		return &os.PathError{Op: "statfs", Path: dir, Err: err}
	}
	if fs.Type == unix.TMPFS_MAGIC {
		return fmt.Errorf("%s is on tmpfs", dir)
	}
	tmp, err := os.MkdirTemp(dir, ".preflight-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
	a, b := filepath.Join(tmp, "a"), filepath.Join(tmp, "b")
	if err := os.WriteFile(a, make([]byte, 4096), 0o600); err != nil {
		return err
	}
	if err := directRead(a); err != nil {
		return fmt.Errorf("%s: O_DIRECT read: %w", dir, err)
	}
	if err := os.WriteFile(b, nil, 0o600); err != nil {
		return err
	}
	if err := renameExchange(a, b); err != nil {
		return fmt.Errorf("%s: RENAME_EXCHANGE: %w", dir, err)
	}
	return nil
}

// directRead reads 4096 bytes of path with O_DIRECT into an aligned buffer.
func directRead(path string) error {
	fd, err := openDirect(path)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	buf, err := unix.Mmap(-1, 0, 4096, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Munmap(buf) }()
	n, err := unix.Pread(fd, buf, 0)
	if err == nil && n != len(buf) {
		err = fmt.Errorf("read %d of %d bytes", n, len(buf))
	}
	return err
}

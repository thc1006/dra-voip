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
	"encoding/binary"
	"fmt"
	"os"
	"unsafe"

	bolt "go.etcd.io/bbolt"
	"golang.org/x/sys/unix"
)

// recheck is the first two steps before archiving for a value v at key
// in path whose stored crc32c does not match. The pages that hold it are
// read again with O_DIRECT, and both copies are summed again on a
// physical core this thread is not pinned to. It returns why the mismatch
// is excluded: "cpu" when the mapped copy matches there, "page cache"
// when only the copy from the disk does, and "" when it stands. bbolt
// copies an unaligned inline bucket out of the map; such a value is only
// summed again, and the whole file is read again before archiving.
func recheck(tx *bolt.Tx, path [][]byte, key, v []byte) (string, error) {
	base, addr := tx.DB().Info().Data, uintptr(unsafe.Pointer(unsafe.SliceData(v)))
	var direct []byte
	if addr >= base && addr+uintptr(len(v)) <= base+uintptr(tx.Size()) {
		off := int64(addr - base)
		start := off &^ 4095
		disk, err := readDirect(tx.DB().Path(), start, int((off+int64(len(v))+4095)&^4095-start))
		if err != nil {
			return "", err
		}
		defer func() { _ = unix.Munmap(disk) }()
		direct = disk[off-start:][:len(v)]
	}
	var mapped, fromDisk bool
	err := onOtherCore(func() { mapped, fromDisk = sumMatches(path, key, v), direct != nil && sumMatches(path, key, direct) })
	switch {
	case err != nil:
		return "", err
	case mapped:
		return "cpu", nil
	case fromDisk:
		return "page cache", nil
	}
	return "", nil
}

// sumMatches reports whether the crc32c stored at the end of v matches.
func sumMatches(path [][]byte, key, v []byte) bool {
	n := len(v) - 4
	return checksum(path, key, v[:n]) == binary.BigEndian.Uint32(v[n:])
}

// readDirect reads n bytes of the file at path from off, both multiples
// of 4096, with O_DIRECT into a page-aligned map the caller unmaps.
func readDirect(path string, off int64, n int) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open O_DIRECT", Path: path, Err: err}
	}
	defer func() { _ = unix.Close(fd) }()
	buf, err := unix.Mmap(-1, 0, n, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	if err != nil {
		return nil, err
	}
	if got, err := directPread(fd, buf, off); err != nil || got != n {
		_ = unix.Munmap(buf)
		return nil, fmt.Errorf("%s: O_DIRECT read of %d bytes at %d: %d, %v", path, n, off, got, err)
	}
	return buf, nil
}

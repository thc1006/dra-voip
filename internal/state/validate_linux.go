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
	"bytes"
	"context"
	"fmt"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// directPread is unix.Pread on an O_DIRECT descriptor; tests swap it.
var directPread = unix.Pread

// CompareDirect drops the clean cached pages of the file at path, then
// reads it with O_DIRECT and compares each page with what pread reads.
// Only a match shows that the page cache holds what the disk does; a
// difference or a failed read is an error, and the caller's verdict is
// Incomplete. No process may have the file mapped.
func CompareDirect(path string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED); err != nil {
		return fmt.Errorf("drop the cached pages of %s: %w", path, err)
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open O_DIRECT", Path: path, Err: err}
	}
	defer func() { _ = unix.Close(fd) }()
	// An anonymous map is page aligned, as O_DIRECT needs.
	direct, err := unix.Mmap(-1, 0, 1<<20, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Munmap(direct) }()
	cached := make([]byte, len(direct))
	for off := int64(0); ; {
		n, err := directPread(fd, direct, off)
		if err != nil {
			return fmt.Errorf("%s: O_DIRECT read at %d: %w", path, off, err)
		}
		if n == 0 {
			return nil
		}
		if _, err := f.ReadAt(cached[:n], off); err != nil {
			return fmt.Errorf("%s: read at %d: %w", path, off, err)
		}
		for p := 0; p < n; p += 4096 {
			if e := min(p+4096, n); !bytes.Equal(direct[p:e], cached[p:e]) {
				return fmt.Errorf("%s: the page at %d differs on disk from the page cache", path, off+int64(p))
			}
		}
		off += int64(n)
	}
}

// VerifyAgain is the check before archiving the database at path that
// Verify found Corrupt or whose mismatch it excluded. Once CompareDirect
// finds the disk and the page cache the same, Incomplete otherwise, it
// verifies the file again on another physical core than Verify's.
func VerifyAgain(ctx context.Context, path, productUUID string, unwritten uint64) Report {
	if err := CompareDirect(path); err != nil {
		return Report{Verdict: Incomplete, Evidence: err.Error()}
	}
	return runChild(ctx, 1, "verify", path, productUUID, strconv.FormatUint(unwritten, 10))
}

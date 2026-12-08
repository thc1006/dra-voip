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
	"strings"
	"testing"
	"time"
	"unsafe"

	bolt "go.etcd.io/bbolt"
	"golang.org/x/sys/unix"
)

// A crc32c mismatch on the disk stands. One the disk does not have is
// the page cache's, and the verdict is Incomplete.
func TestRecheck(t *testing.T) {
	recomputeWait = 0
	t.Cleanup(func() { recomputeWait, directPread = time.Second, unix.Pread })
	path, b := scenarioFile(t)
	// Markers enough that bbolt keeps them in a page of their own, and
	// not inline, where it may copy them out of the map.
	b = edited(t, path, b, func(tx *bolt.Tx) error {
		for range 4 {
			if _, err := putMarker(tx, testMarker); err != nil {
				return err
			}
		}
		return nil
	})
	i := bytes.Index(b, []byte(testMarker.Reason))
	bad := bytes.Clone(b)
	bad[i] ^= 1
	reads := 0
	directPread = func(fd int, p []byte, off int64) (int, error) {
		reads++
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
		if err != nil || flags&unix.O_DIRECT == 0 || uintptr(unsafe.Pointer(&p[0]))%4096 != 0 {
			t.Errorf("O_DIRECT read: flags %#x, %v, buffer at %p", flags, err, &p[0])
		}
		return unix.Pread(fd, p, off)
	}
	if r := verifyBytes(t, path, bad); r.Verdict != Corrupt || r.Excluded != "" || reads != 1 {
		t.Errorf("a bad value on the disk: %+v after %d O_DIRECT reads, want corrupt after 1", r, reads)
	}
	directPread = func(fd int, p []byte, off int64) (int, error) {
		n, err := unix.Pread(fd, p, off)
		copy(p, b[off:])
		return n, err
	}
	if r := verifyBytes(t, path, bad); r.Verdict != Incomplete || r.Excluded != "page cache" {
		t.Errorf("a bad value in the page cache only: %+v, want incomplete, excluded", r)
	}

	// The bytes are good and the first sum of a value is wrong: of a
	// marker in the scan, and of meta/productUUID in step 3.
	sum := checksum
	t.Cleanup(func() { checksum = sum })
	for _, key := range []string{"\x00\x00\x00\x00\x00\x00\x00\x01", "productUUID"} {
		wrong := true
		checksum = func(path [][]byte, k, body []byte) uint32 {
			s := sum(path, k, body)
			if wrong && string(k) == key {
				wrong = false
				return s ^ 1
			}
			return s
		}
		if r := verifyBytes(t, path, b); r.Verdict != Incomplete || r.Excluded != "cpu" {
			t.Errorf("first sum of %q wrong: %+v, want incomplete, excluded cpu", key, r)
		}
	}
	checksum = sum

	// A value that cannot be read or summed again was not checked.
	directPread = func(int, []byte, int64) (int, error) { return 0, unix.EIO }
	if r := verifyBytes(t, path, bad); r.Verdict != Incomplete || !strings.Contains(r.Evidence, "input/output error") {
		t.Errorf("EIO reading again: %+v, want incomplete", r)
	}
	directPread = unix.Pread
	cpuSysfs = t.TempDir()
	t.Cleanup(func() { cpuSysfs = "/sys/devices/system/cpu" })
	if r := verifyBytes(t, path, bad); r.Verdict != Incomplete || !strings.Contains(r.Evidence, "topology") {
		t.Errorf("no CPU topology: %+v, want incomplete", r)
	}
}

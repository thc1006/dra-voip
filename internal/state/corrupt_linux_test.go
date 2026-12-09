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
	"crypto/sha256"
	"encoding/hex"
	"os"
	"syscall"
	"testing"
)

// A marker holds the file's hash, size and inode; a read error stops the
// hash, and the marker says where.
func TestMarkOf(t *testing.T) {
	path, b := created(t)
	fi, _ := os.Stat(path)
	sum := sha256.Sum256(b)
	want := Marker{SHA256: hex.EncodeToString(sum[:]), ReadTo: uint64(len(b)), Size: uint64(len(b)), Inode: fi.Sys().(*syscall.Stat_t).Ino}
	mk, err := markOf(path)
	if mk.FSID = want.FSID; err != nil || mk != want {
		t.Errorf("markOf = %+v, %v; want %+v", mk, err, want)
	}
	defer func() { readAt = (*os.File).ReadAt }()
	readAt = func(f *os.File, p []byte, off int64) (int, error) {
		n, _ := f.ReadAt(p[:4096], off)
		return n, syscall.EIO
	}
	if mk, err := markOf(path); err != nil || mk.SHA256 != "unreadable" || mk.ReadTo != 4096 || mk.Size != uint64(len(b)) {
		t.Errorf("markOf = %+v, %v; want unreadable at 4096 of %d", mk, err, len(b))
	}
}

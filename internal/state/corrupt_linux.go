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
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// markOf is a marker of the file at path: its SHA-256, or "unreadable"
// and the offset where reading stopped, its size, inode and file system.
func markOf(path string) (Marker, error) {
	f, err := openOwned(path, os.O_RDONLY, 0)
	if err != nil {
		return Marker{}, err
	}
	defer func() { _ = f.Close() }()
	var st unix.Stat_t
	var fs unix.Statfs_t
	if err := errors.Join(unix.Fstat(int(f.Fd()), &st), unix.Fstatfs(int(f.Fd()), &fs)); err != nil {
		return Marker{}, err
	}
	mk := Marker{Size: uint64(st.Size), Inode: st.Ino, FSID: fs.Fsid.Val}
	h := sha256.New()
	buf := make([]byte, 1<<20)
	for {
		n, err := readAt(f, buf, int64(mk.ReadTo))
		h.Write(buf[:n])
		mk.ReadTo += uint64(n)
		if errors.Is(err, io.EOF) {
			mk.SHA256 = hex.EncodeToString(h.Sum(nil))
			return mk, nil
		}
		if err != nil {
			mk.SHA256 = "unreadable"
			return mk, nil
		}
	}
}

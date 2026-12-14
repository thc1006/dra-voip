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
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/fault"
)

// renameExchange swaps NewDBName and DBName in dir; tests make it fail.
var renameExchange = func(dir string) error {
	return unix.Renameat2(unix.AT_FDCWD, filepath.Join(dir, NewDBName), unix.AT_FDCWD, filepath.Join(dir, DBName), unix.RENAME_EXCHANGE)
}

// ArchiveDB takes dir's DBName, found corrupt for reason, out of use: it
// hashes the file, makes archive/<bootID>-<ns>, builds NewDBName with a
// marker of the file, exchanges the two and renames the old file into
// the archive directory, which it returns. DBName is there at every
// point a crash may stop it. A failed commit is a *CommitError.
func ArchiveDB(dir, productUUID, bootID, reason string, now time.Time) (string, error) {
	mk, err := markOf(filepath.Join(dir, DBName))
	if err != nil {
		return "", err
	}
	arch, err := archiveDir(dir, bootID, now)
	if err != nil {
		return "", err
	}
	mk.Path, mk.Reason, mk.BootID, mk.Time = filepath.Join(arch, DBName), reason, bootID, now.UnixNano()
	if err := newDB(dir, productUUID, &mk); err != nil {
		return "", err
	}
	if err := fault.Point(fault.CorruptAfterNewDB); err != nil {
		return "", err
	}
	if err := exchange(dir); err != nil {
		return "", err
	}
	if err := archiveOld(dir, mk.Path); err != nil {
		return "", err
	}
	return arch, fault.Point(fault.CorruptAfterArchiveRename)
}

// archiveDir makes archive/<bootID>-<ns> in dir, and archive/ first if
// it is not there.
func archiveDir(dir, bootID string, now time.Time) (string, error) {
	arch := filepath.Join(dir, "archive", fmt.Sprintf("%s-%d", bootID, now.UnixNano()))
	if err := mkdirSynced(filepath.Dir(arch)); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	return arch, mkdirSynced(arch)
}

// exchange swaps NewDBName, the new database, and DBName, the old one.
func exchange(dir string) error {
	if err := renameExchange(dir); err != nil {
		return fmt.Errorf("exchange %s and %s in %s, with no fallback to two renames: %w", NewDBName, DBName, dir, err)
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	return fault.Point(fault.CorruptAfterSwap)
}

// archiveOld renames NewDBName, the old database after the exchange, to
// to, in an archive directory, and syncs both directories.
func archiveOld(dir, to string) error {
	if err := os.Rename(filepath.Join(dir, NewDBName), to); err != nil {
		return err
	}
	return errors.Join(syncDir(filepath.Dir(to)), syncDir(dir))
}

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

// mkdirSynced makes the directory dir with mode 0700 and syncs its parent.
func mkdirSynced(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	return syncDir(filepath.Dir(dir))
}

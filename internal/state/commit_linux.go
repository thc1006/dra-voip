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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// fdatasync is swapped in tests to see when a commit is synced again.
var fdatasync = unix.Fdatasync

// SettleCommit decides, before a start's verification, the commit whose
// outcome a marker at markerPath of boot bootID left unknown. On any
// start after the boot's first, which left an entry in the marker's
// directory, the page cache may hold pages whose writeback failed, so
// it compares the disk with the page cache first (CompareDirect), marker
// or not. Then it reads the meta pages: a newest one with the marker's
// transaction means it happened, and it syncs the file again through a
// new descriptor. It returns the transaction when it did not happen,
// for Verify, and 0 otherwise. An error is Incomplete.
func SettleCommit(dbPath, markerPath, bootID string) (uint64, error) {
	txid, err := commitMarker(markerPath, bootID)
	if err != nil {
		return 0, err
	}
	if later, err := laterStart(markerPath); err != nil || !later {
		return 0, err
	}
	if err := CompareDirect(dbPath); err != nil || txid == 0 {
		return 0, err
	}
	f, err := openOwned(dbPath, os.O_RDONLY, 0)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	var newest uint64
	for _, off := range []int64{0, 4096} {
		m, err := readBoltMeta(f, off)
		if err != nil {
			return 0, err
		}
		if m.valid {
			newest = max(newest, m.txid)
		}
	}
	switch {
	case newest < txid:
		return txid, nil
	case newest > txid:
		// A start settled it and committed since, then stopped before
		// it removed the marker.
		return 0, nil
	}
	if err := fdatasync(int(f.Fd())); err != nil {
		return 0, fmt.Errorf("sync %s again after transaction %d: %w", dbPath, txid, err)
	}
	return 0, nil
}

// laterStart reports whether a start of this boot ran before: it left an
// entry in the directory of markerPath, which is on tmpfs.
func laterStart(markerPath string) (bool, error) {
	entries, err := os.ReadDir(filepath.Dir(markerPath))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	return len(entries) > 0, nil
}

// compareLater compares the file at path with the disk (CompareDirect)
// on a later start of the boot, as SettleCommit does.
func compareLater(markerPath, path string) error {
	if later, err := laterStart(markerPath); err != nil || !later {
		return err
	}
	return CompareDirect(path)
}

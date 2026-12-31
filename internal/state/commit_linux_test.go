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
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	bolt "go.etcd.io/bbolt"
)

// The marker's transaction happened when the newest meta on the disk
// holds it, and did not when the newest is older. A newer one shows a
// marker settled before.
func TestSettleCommit(t *testing.T) {
	path, _ := created(t)
	db, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	var last uint64
	_ = db.View(func(tx *bolt.Tx) error { last = uint64(tx.ID()); return nil })
	_ = db.Close()
	marker := filepath.Join(t.TempDir(), "commit-error")
	for _, tc := range []struct{ txid, want uint64 }{{last, 0}, {last + 1, last + 1}, {last - 1, 0}} {
		if err := NoteCommitError(marker, testBootID, &CommitError{TxID: tc.txid}, testNow); err != nil {
			t.Fatal(err)
		}
		got, err := SettleCommit(path, marker, testBootID)
		if got != tc.want || err != nil {
			t.Errorf("marker of %d, newest %d: %d, %v; want %d", tc.txid, last, got, err, tc.want)
		}
	}
	if err := os.WriteFile(marker, []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SettleCommit(path, marker, testBootID); err == nil {
		t.Error("settled a commit with a marker it cannot read")
	}
}

// A meta page that cannot be read is no older meta: the commit it may hold
// is unknown, and neither a start nor a verification goes on without it.
func TestMetaPageNotRead(t *testing.T) {
	path, _ := created(t)
	db, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, db, func(*bolt.Tx) error { return nil })
	var last uint64
	_ = db.View(func(tx *bolt.Tx) error { last = uint64(tx.ID()); return nil })
	_ = db.Close()
	if last%2 != 1 {
		t.Fatalf("transaction %d is not in the second page", last)
	}
	marker := filepath.Join(t.TempDir(), "commit-error")
	if err := NoteCommitError(marker, testBootID, &CommitError{TxID: last}, testNow); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { readAt = (*os.File).ReadAt })
	readAt = func(f *os.File, p []byte, off int64) (int, error) {
		if off == 4096 {
			return 0, syscall.EIO
		}
		return f.ReadAt(p, off)
	}
	if ce := commitError(path, last, syscall.ENOSPC); !ce.Unknown {
		t.Errorf("commit with its meta page not read: %v, want unknown", ce)
	}
	if txid, err := SettleCommit(path, marker, testBootID); txid != 0 || !errors.Is(err, syscall.EIO) {
		t.Errorf("SettleCommit = %d, %v; want EIO", txid, err)
	}
	if r := verifyFile(path, testMeta.ProductUUID, 0); r.Verdict != Incomplete {
		t.Errorf("verification %+v, want incomplete", r)
	}
	b, _ := os.ReadFile(path)
	b[40] ^= 1
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := verifyFile(path, testMeta.ProductUUID, 0); r.Verdict != Incomplete {
		t.Errorf("verification with the first meta page broken: %+v, want incomplete", r)
	}
	readAt = (*os.File).ReadAt
	if err := os.Truncate(path, 4096); err != nil {
		t.Fatal(err)
	}
	if ce := commitError(path, last, syscall.ENOSPC); !ce.Unknown {
		t.Errorf("commit with its meta page cut off: %v, want unknown", ce)
	}
}

// A later start of the boot compares the disk with the page cache with
// or without a marker; the first start does not. A file that is not
// there shows which reads it.
func TestSettleCommitComparesLaterStarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), DBName)
	run := t.TempDir()
	marker := filepath.Join(run, "commit-error")
	if _, err := SettleCommit(path, marker, testBootID); err != nil {
		t.Errorf("first start of the boot: %v, want no compare", err)
	}
	if err := WriteMirror(run, testRecord, Gen{Incarnation: 1, LocalGen: 1, AckedGen: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := SettleCommit(path, marker, testBootID); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("later start without a marker: %v, want the compare's error", err)
	}
}

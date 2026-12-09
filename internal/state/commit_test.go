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
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"

	bolt "go.etcd.io/bbolt"
)

// A failed commit whose meta page is not the newest did not happen; one
// whose meta page is may have.
func TestCommitError(t *testing.T) {
	path, _ := created(t)
	db, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	var last uint64
	_ = db.View(func(tx *bolt.Tx) error { last = uint64(tx.ID()); return nil })
	_ = db.Close()
	for id, unknown := range map[uint64]bool{last: true, last + 1: false} {
		if ce := commitError(path, id, syscall.EIO); ce.Unknown != unknown || !errors.Is(ce, syscall.EIO) {
			t.Errorf("transaction %d after %d: %v, want unknown %t", id, last, ce, unknown)
		}
	}
}

// A commit that cannot grow the file, as with ENOSPC, did not happen, and
// the same write succeeds once it can.
func TestCommitFileTooLarge(t *testing.T) {
	path, _ := created(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestCommitFileTooLargeChild$")
	cmd.Env = append(os.Environ(), "DRAVOIP_COMMIT_CHILD="+path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestCommitFileTooLargeChild(t *testing.T) {
	path := os.Getenv("DRAVOIP_COMMIT_CHILD")
	if path == "" {
		t.Skip("run by TestCommitFileTooLarge")
	}
	db, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(path)
	signal.Ignore(syscall.SIGXFSZ)
	lim := syscall.Rlimit{Cur: uint64(fi.Size()), Max: ^uint64(0)}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &lim); err != nil {
		t.Fatal(err)
	}
	write := func(tx *LocalTx) error { return tx.tx.Bucket([]byte("boots")).Put([]byte("k"), make([]byte, 1<<20)) }
	var ce *CommitError
	if err := Update(db, write); !errors.As(err, &ce) || ce.Unknown {
		t.Fatalf("Update past the size limit: %v, want a commit that did not happen", err)
	}
	lim.Cur = ^uint64(0)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &lim); err != nil {
		t.Fatal(err)
	}
	if err := Update(db, write); err != nil {
		t.Fatalf("Update again: %v", err)
	}
}

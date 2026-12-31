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
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/fault"
)

// CommitError is a commit of transaction TxID that failed. Unknown is
// set when the newest meta page already holds TxID, so only its sync can
// have failed and the transaction may be on the disk. Otherwise the
// transaction did not happen, and the write may be tried again.
type CommitError struct {
	TxID    uint64
	Unknown bool
	Err     error
}

func (e *CommitError) Error() string {
	happened := "did not happen"
	if e.Unknown {
		happened = "may have happened"
	}
	return fmt.Sprintf("commit of transaction %d %s: %v", e.TxID, happened, e.Err)
}

func (e *CommitError) Unwrap() error { return e.Err }

// Update runs f in one read-write transaction of db and commits it. A
// commit that fails is a *CommitError, never a success.
func Update(db *bolt.DB, f func(*LocalTx) error) error {
	tx, err := db.Begin(true)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := f(&LocalTx{tx}); err != nil {
		detach(err)
		return err
	}
	id := uint64(tx.ID())
	if err := fault.Point(fault.StoreCommitErrorBefore); err != nil {
		return commitError(db.Path(), id, err)
	}
	if err := tx.Commit(); err != nil {
		return commitError(db.Path(), id, err)
	}
	if err := fault.Point(fault.StoreCommitErrorAfter); err != nil {
		return commitError(db.Path(), id, err)
	}
	return nil
}

// commitError reads the meta pages of the database at path right after
// the commit of transaction id failed with err. They come from the page
// cache, which shows whether bbolt wrote the new meta. One it cannot
// read, or that is not all there, leaves the outcome unknown.
func commitError(path string, id uint64, err error) *CommitError {
	ce := &CommitError{TxID: id, Unknown: true, Err: err}
	f, oerr := openOwned(path, os.O_RDONLY, 0)
	if oerr != nil {
		return ce
	}
	defer func() { _ = f.Close() }()
	var newest uint64
	for _, off := range []int64{0, 4096} {
		m, rerr := readBoltMeta(f, off)
		if rerr != nil || m.short {
			return ce
		}
		if m.valid {
			newest = max(newest, m.txid)
		}
	}
	ce.Unknown = newest >= id
	return ce
}

// CommitErrorPath marks a commit whose outcome is unknown, on tmpfs:
// one line "v1 <boot_id> <ns> <txid>".
const CommitErrorPath = "/run/dra-voip/commit-error"

// NoteCommitError writes the marker at path of ce, a commit that may
// have happened, in boot bootID at now. The node writes it and then
// exits; the next start in the boot settles the commit.
func NoteCommitError(path, bootID string, ce *CommitError, now time.Time) error {
	line := fmt.Sprintf("v1 %s %d %d\n", bootID, now.UnixNano(), ce.TxID)
	if err := os.WriteFile(path+".tmp", []byte(line), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// commitMarker returns the transaction of the marker at path written in
// boot bootID, 0 if there is none. A marker it cannot read is an error.
func commitMarker(path, bootID string) (uint64, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var boot string
	var ns int64
	var txid uint64
	if _, err := fmt.Sscanf(string(b), "v1 %s %d %d\n", &boot, &ns, &txid); err != nil || txid == 0 || fmt.Sprintf("v1 %s %d %d\n", boot, ns, txid) != string(b) {
		return 0, fmt.Errorf("%s holds %q", path, b)
	}
	if boot != bootID {
		return 0, nil
	}
	return txid, nil
}

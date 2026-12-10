//go:build dravoip_faults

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
	"path/filepath"
	"syscall"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/fault"
)

// An error at store/commit-error-before fails a commit that did not
// happen; one at store/commit-error-after fails a commit that did, and
// its outcome is unknown.
func TestCommitErrorPoints(t *testing.T) {
	for _, c := range []struct {
		point   string
		unknown bool
	}{{fault.StoreCommitErrorBefore, false}, {fault.StoreCommitErrorAfter, true}} {
		t.Run(c.point, func(t *testing.T) {
			path, _ := created(t)
			db, err := OpenDB(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			fault.Dir = t.TempDir()
			t.Cleanup(func() { fault.Dir = noFaults })
			faults := `[{"point":"` + c.point + `","action":"error","count":1,"errno":5}]`
			if err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(faults), 0o600); err != nil {
				t.Fatal(err)
			}
			err = Update(db, func(tx *LocalTx) error { return tx.tx.Bucket([]byte("boots")).Put([]byte("k"), []byte("v")) })
			if ce, ok := errors.AsType[*CommitError](err); !ok || ce.Unknown != c.unknown || !errors.Is(err, syscall.EIO) {
				t.Fatalf("Update: %v, want a commit error with unknown %t", err, c.unknown)
			}
			var v []byte
			_ = db.View(func(tx *bolt.Tx) error { v = tx.Bucket([]byte("boots")).Get([]byte("k")); return nil })
			if (v != nil) != c.unknown {
				t.Errorf("value after the commit error %q, want it there: %t", v, c.unknown)
			}
		})
	}
}

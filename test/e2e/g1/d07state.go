//go:build linux || e2e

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

package g1

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/state"
)

// rootPage returns the page of the bbolt database in file that holds its
// root bucket, where every read of the database starts.
func rootPage(file string) (uint64, error) {
	db, err := bolt.Open(file, 0o600, &bolt.Options{ReadOnly: true, Timeout: time.Second})
	if err != nil {
		return 0, err
	}
	var page uint64
	err = db.View(func(tx *bolt.Tx) error { page = uint64(tx.Cursor().Bucket().Root()); return nil })
	return page, errors.Join(err, db.Close())
}

// notCorrupt returns why out, the line of dra-voip-node state verify on a
// corrupted state.db, does not give the verdict Corrupt, or "".
func notCorrupt(out []byte) string {
	var r state.Report
	if err := json.Unmarshal(out, &r); err != nil {
		return fmt.Sprintf("state verify wrote %q: %v", out, err)
	}
	if r.Verdict != state.Corrupt {
		return fmt.Sprintf("state verify finds the corrupted state.db %v: %s", r.Verdict, r.Evidence)
	}
	return ""
}

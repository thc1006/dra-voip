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
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"
)

// branchFile is a bbolt file whose bucket b has a branch page for a root,
// and returns its bytes and the root's page id.
func branchFile(t *testing.T) (string, []byte, uint64) {
	t.Helper()
	path := filepath.Join(t.TempDir(), DBName)
	db, err := bolt.Open(path, 0o600, &bolt.Options{PageSize: 4096})
	if err != nil {
		t.Fatal(err)
	}
	var root uint64
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		b, err := tx.CreateBucket([]byte("b"))
		for i := range 2000 {
			err = errors.Join(err, b.Put(fmt.Appendf(nil, "%06d", i), make([]byte, 100)))
		}
		return err
	})
	_ = db.View(func(tx *bolt.Tx) error { root = uint64(tx.Bucket([]byte("b")).RootPage()); return nil })
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if flags := binary.NativeEndian.Uint16(b[root*4096+8:]); flags != branchPage {
		t.Fatalf("root page %d has flags %#x", root, flags)
	}
	return path, b, root
}

// A branch element that points past the last page is Corrupt wherever
// it points, before bbolt reads the page; so is one that loops.
func TestVerifyPagePastEnd(t *testing.T) {
	path, b, root := branchFile(t)
	pages := uint64(len(b)) / 4096
	for _, to := range []uint64{pages, pages + 3, 1 << 40, root} {
		bad := append([]byte(nil), b...)
		binary.NativeEndian.PutUint64(bad[root*4096+pageHeader+8:], to)
		if r := verifyBytes(t, path, bad); r.Verdict != Corrupt || !strings.Contains(r.Evidence, fmt.Sprintf("page %d of", to)) {
			t.Errorf("element to page %d: %+v, want corrupt", to, r)
		}
	}
}

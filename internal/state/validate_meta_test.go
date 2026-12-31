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
	"bytes"
	"context"
	"encoding/binary"
	"hash/fnv"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// setVersion sets the bbolt file version of the meta page at off, and its
// checksum to match when resum is set.
func setVersion(b []byte, off int, v uint32, resum bool) {
	binary.NativeEndian.PutUint32(b[off+20:], v)
	if resum {
		h := fnv.New64a()
		h.Write(b[off+16 : off+72])
		binary.NativeEndian.PutUint64(b[off+72:], h.Sum64())
	}
}

func verifyBytes(t *testing.T, path string, b []byte) Report {
	t.Helper()
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	r := verifyFile(path, testMeta.ProductUUID, 0)
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, b) {
		t.Errorf("verifying changed %s: %v", path, err)
	}
	return r
}

func TestCheckMetas(t *testing.T) {
	path, _ := created(t)
	// A second commit, so that the older meta holds the whole layout.
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, db, func(*bolt.Tx) error { return nil })
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	newer, older := 0, 4096
	if binary.NativeEndian.Uint64(b[4096+64:]) > binary.NativeEndian.Uint64(b[64:]) {
		newer, older = older, newer
	}
	big := filepath.Join(t.TempDir(), "big.db")
	b16 := bytes16K(t)
	if err := os.WriteFile(big, b16, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		edit func(c []byte) []byte
		want Verdict
		lost bool
		why  string
	}{
		{"newest meta broken", func(c []byte) []byte { c[newer+40] ^= 1; return c }, 0, true, ""},
		{"older meta broken", func(c []byte) []byte { c[older+40] ^= 1; return c }, 0, false, ""},
		{"both metas broken", func(c []byte) []byte { c[40] ^= 1; c[4096+40] ^= 1; return c }, Corrupt, false, "no valid meta"},
		{"newer bbolt", func(c []byte) []byte { setVersion(c, 0, 3, true); setVersion(c, 4096, 3, true); return c }, Unreadable, false, "version 3"},
		{"newer version, old checksum", func(c []byte) []byte { setVersion(c, 0, 3, false); return c }, Unreadable, false, "version 3"},
		{"meta 1 newer only", func(c []byte) []byte { setVersion(c, 4096, 3, true); return c }, Unreadable, false, "version 3"},
		{"other version", func(c []byte) []byte { setVersion(c, newer, 1, true); return c }, 0, true, ""},
		{"truncated", func(c []byte) []byte { return c[:(binary.NativeEndian.Uint64(c[newer+56:])-1)*4096] }, Corrupt, false, "truncated"},
		{"16 KiB pages", func([]byte) []byte { return bytes.Clone(b16) }, Unreadable, false, "page size 16384"},
		{"16 KiB pages, meta 0 broken", func([]byte) []byte { c := bytes.Clone(b16); c[40] ^= 1; return c }, Unreadable, false, "page size 16384"},
	} {
		r := verifyBytes(t, path, tc.edit(bytes.Clone(b)))
		if r.Verdict != tc.want || r.LostCommit != tc.lost || !strings.Contains(r.Evidence, tc.why) {
			t.Errorf("%s: %+v, want %v, lost commit %v, %q", tc.name, r, tc.want, tc.lost, tc.why)
		}
		if strings.Contains(r.Evidence, r.Verdict.String()) {
			t.Errorf("%s: evidence %q repeats the verdict", tc.name, r.Evidence)
		}
	}

	if _, err := OpenDB(big); verdict(err) != Unreadable {
		t.Errorf("OpenDB of 16 KiB pages: %v, want unreadable", err)
	}
}

// bytes16K is a bbolt file with 16 KiB pages.
func bytes16K(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "big.db")
	db, err := bolt.Open(path, 0o600, &bolt.Options{PageSize: 16384})
	if err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, db, func(tx *bolt.Tx) error { _, err := tx.CreateBucket([]byte("meta")); return err })
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	return b
}

// A broken newest meta page is no lost commit when it is the page of a
// failed commit that did not happen: transaction T writes page T % 2.
func TestCheckMetasUnwritten(t *testing.T) {
	path, _ := created(t)
	// A second commit, so that the older meta holds the whole layout.
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, db, func(*bolt.Tx) error { return nil })
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	newer := 0
	if binary.NativeEndian.Uint64(b[4096+64:]) > binary.NativeEndian.Uint64(b[64:]) {
		newer = 4096
	}
	txid := binary.NativeEndian.Uint64(b[newer+64:])
	b[newer+40] ^= 1
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	for unwritten, lost := range map[uint64]bool{0: true, txid: false, txid + 1: true} {
		if r := verifyFile(path, testMeta.ProductUUID, unwritten); r.Verdict != 0 || r.LostCommit != lost {
			t.Errorf("transaction %d did not happen: %+v, want lost commit %t", unwritten, r, lost)
		}
	}
}

// Whatever its bytes, a verification ends in time with a verdict, or
// with Incomplete only for a fault or read error of the file.
func FuzzVerifyFile(f *testing.F) {
	path, b := created(f)
	f.Add(b)
	f.Add(b[:len(b)-4096])
	swapped := bytes.Clone(b)
	copy(swapped[3*4096:], b[4*4096:5*4096])
	copy(swapped[4*4096:], b[3*4096:4*4096])
	f.Add(swapped)
	f.Fuzz(func(t *testing.T, b []byte) {
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		r := Verify(ctx, path, testMeta.ProductUUID, 0)
		if ctx.Err() != nil || r.Verdict == Incomplete && !strings.HasPrefix(r.Evidence, "fault at ") && !strings.Contains(r.Evidence, "read at ") {
			t.Errorf("%+v", r)
		}
	})
}

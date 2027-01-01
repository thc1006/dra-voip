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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// An inline bucket that is not a leaf of values is Corrupt before bbolt
// reads it: a cursor takes it for a branch that is its own first child and
// never ends. Verify runs in a child, so that the test ends either way.
func TestVerifyInlineBucket(t *testing.T) {
	path, b := created(t)
	// rec, the last root bucket, is empty and inline; zeros follow it.
	empty := make([]byte, bucketHeader+pageHeader)
	empty[bucketHeader+8] = leafPage
	v := bytes.Index(b, append([]byte("rec"), empty...))
	if v < 0 {
		t.Fatal("no empty inline bucket rec")
	}
	v += len("rec")
	flags := v + bucketHeader + 8
	root := v - v%4096
	el := root + pageHeader + (int(binary.NativeEndian.Uint16(b[root+10:]))-1)*element
	for name, edit := range map[string]func(b []byte){
		"branch":                func(b []byte) { b[flags] = branchPage },
		"bucket with flags 3":   func(b []byte) { b[flags], b[el] = branchPage, bucketLeaf|leafPage },
		"elements past the end": func(b []byte) { b[flags+2] = 1 },
		"bucket in it":          func(b []byte) { b[el+12] += element; b[flags+2] = 1; b[flags+8] = bucketLeaf },
	} {
		bad := bytes.Clone(b)
		edit(bad)
		if err := os.WriteFile(path, bad, 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		r := Verify(ctx, path, testMeta.ProductUUID, 0)
		cancel()
		if r.Verdict != Corrupt || !strings.Contains(r.Evidence, "inline bucket") {
			t.Errorf("%s: %+v, want corrupt", name, r)
		}
	}
}

// An element whose key or value ends past its page, or past its inline
// bucket, is Corrupt before bbolt reads it: bbolt adds the element's pos to
// the element's address unchecked, and faults outside the map.
func TestVerifyElementOutOfPage(t *testing.T) {
	e := binary.NativeEndian
	path, b := created(t)
	newer := 0
	if e.Uint64(b[4096+64:]) > e.Uint64(b[64:]) {
		newer = 4096
	}
	root := int(e.Uint64(b[newer+32:])) * 4096
	meta := root + pageHeader + 6*element // the seventh root bucket
	inline := meta + int(e.Uint32(b[meta+4:])+e.Uint32(b[meta+8:])) + bucketHeader
	bpath, bb, broot := branchFile(t)
	branch := int(broot) * 4096
	leaf := int(e.Uint64(bb[branch+pageHeader+8:])) * 4096
	for _, tc := range []struct {
		name, path string
		b          []byte
		pos        int
		want       string
	}{
		{"leaf", bpath, bb, leaf + pageHeader + 4, "element 0 out of the page"},
		{"branch", bpath, bb, branch + pageHeader, "element 0 out of the page"},
		{"inline", path, b, inline + pageHeader + 4, "inline bucket 6"},
	} {
		bad := bytes.Clone(tc.b)
		e.PutUint32(bad[tc.pos:], 1<<30)
		if err := os.WriteFile(tc.path, bad, 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		r := Verify(ctx, tc.path, testMeta.ProductUUID, 0)
		cancel()
		if r.Verdict != Corrupt || !strings.Contains(r.Evidence, tc.want) {
			t.Errorf("%s: %+v, want corrupt with %q", tc.name, r, tc.want)
		}
	}
}

// A page that names another id is Corrupt before bbolt reads it. Without
// a freelist page, Tx.Check rebuilds the freelist in a goroutine of its
// own, where bbolt's assertion on the id kills the verifying process.
func TestVerifyPageID(t *testing.T) {
	e := binary.NativeEndian
	path, b := created(t)
	newer := 0
	if e.Uint64(b[4096+64:]) > e.Uint64(b[64:]) {
		newer = 4096
	}
	e.PutUint64(b[newer+48:], noFreelist)
	setVersion(b, newer, boltVersion, true) // the same version, a new checksum
	root := e.Uint64(b[newer+32:])
	e.PutUint64(b[root*4096:], 12345)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	want := fmt.Sprintf("page %d says it is page 12345", root)
	if r := Verify(ctx, path, testMeta.ProductUUID, 0); r.Verdict != Corrupt || !strings.Contains(r.Evidence, want) {
		t.Errorf("root page named 12345: %+v, want corrupt with %q", r, want)
	}
}

// A freelist page whose ids run past it is Corrupt before bbolt reads it:
// Tx.Check reads the ids in its own goroutine, where a fault kills the
// verifying process. The count of 0xffff, kept in the first id, needs a
// freelist page long enough for 0xffff ids to fit.
func TestVerifyFreelistPastPage(t *testing.T) {
	e := binary.NativeEndian
	path, b := created(t)
	long := filepath.Join(t.TempDir(), DBName)
	db, err := bolt.Open(long, 0o600, &bolt.Options{PageSize: 4096})
	if err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		b, err := tx.CreateBucket([]byte("b"))
		return errors.Join(err, b.Put([]byte("k"), make([]byte, 1<<20)))
	})
	mustUpdate(t, db, func(tx *bolt.Tx) error { return tx.Bucket([]byte("b")).Delete([]byte("k")) })
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	lb, _ := os.ReadFile(long)
	for _, tc := range []struct {
		name, path string
		b          []byte
		edit       func(b []byte, free int)
	}{
		{"count", path, b, func(b []byte, free int) { e.PutUint16(b[free+10:], 0xfffe) }},
		{"leading count", long, lb, func(b []byte, free int) {
			if free+129*4096 > len(b) {
				t.Fatalf("freelist page at %d of a %d-byte file", free, len(b))
			}
			e.PutUint32(b[free+12:], 128) // room for 66046 ids
			e.PutUint16(b[free+10:], 0xffff)
			e.PutUint64(b[free+pageHeader:], 1<<30)
		}},
	} {
		bad := bytes.Clone(tc.b)
		newer := 0
		if e.Uint64(bad[4096+64:]) > e.Uint64(bad[64:]) {
			newer = 4096
		}
		tc.edit(bad, int(e.Uint64(bad[newer+48:]))*4096)
		if err := os.WriteFile(tc.path, bad, 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		r := Verify(ctx, tc.path, testMeta.ProductUUID, 0)
		cancel()
		if r.Verdict != Corrupt || !strings.Contains(r.Evidence, "freelist page") {
			t.Errorf("%s: %+v, want corrupt", tc.name, r)
		}
	}
}

// A page that is in use and on the freelist is Corrupt: the next commit
// could write over it.
func TestVerifyLivePageFree(t *testing.T) {
	e := binary.NativeEndian
	path, b := created(t)
	newer := 0
	if e.Uint64(b[4096+64:]) > e.Uint64(b[64:]) {
		newer = 4096
	}
	root, free := e.Uint64(b[newer+32:]), int(e.Uint64(b[newer+48:]))*4096
	e.PutUint16(b[free+10:], 1)
	e.PutUint64(b[free+pageHeader:], root)
	want := fmt.Sprintf("page %d: reachable freed", root)
	if r := verifyBytes(t, path, b); r.Verdict != Corrupt || !strings.Contains(r.Evidence, want) {
		t.Errorf("root page on the freelist: %+v, want corrupt with %q", r, want)
	}
}

// A branch page without elements is Corrupt before bbolt reads it: a
// cursor still follows its element 0, here to the page itself, and the
// verification does not end.
func TestVerifyEmptyBranch(t *testing.T) {
	e := binary.NativeEndian
	path, b := created(t)
	newer := 0
	if e.Uint64(b[4096+64:]) > e.Uint64(b[64:]) {
		newer = 4096
	}
	id := e.Uint64(b[newer+32:])
	root := int(id) * 4096
	e.PutUint16(b[root+8:], branchPage)
	e.PutUint16(b[root+10:], 0)
	e.PutUint64(b[root+pageHeader+8:], id)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	want := fmt.Sprintf("page %d: flags %#x, 0 elements", id, branchPage)
	if r := Verify(ctx, path, testMeta.ProductUUID, 0); r.Verdict != Corrupt || !strings.Contains(r.Evidence, want) {
		t.Errorf("empty root branch: %+v, want corrupt with %q", r, want)
	}
}

// A tree page that is neither branch nor leaf, counts more elements than
// it holds, or has a bucket too short for a root page is Corrupt.
func TestVerifyTreePage(t *testing.T) {
	e := binary.NativeEndian
	path, b := created(t)
	newer := 0
	if e.Uint64(b[4096+64:]) > e.Uint64(b[64:]) {
		newer = 4096
	}
	id := e.Uint64(b[newer+32:])
	root := int(id) * 4096
	for _, tc := range []struct {
		name string
		edit func(p []byte)
		want string
	}{
		{"flags", func(p []byte) { e.PutUint16(p[8:], leafPage|branchPage) }, "flags 0x3"},
		{"count", func(p []byte) { e.PutUint16(p[10:], 256) }, "256 elements"},
		{"bucket", func(p []byte) { e.PutUint32(p[pageHeader+12:], 7) }, "bucket 0 has 7 bytes"},
	} {
		bad := bytes.Clone(b)
		tc.edit(bad[root:])
		if r := verifyBytes(t, path, bad); r.Verdict != Corrupt || !strings.Contains(r.Evidence, tc.want) {
			t.Errorf("%s: %+v, want corrupt with %q", tc.name, r, tc.want)
		}
	}
}

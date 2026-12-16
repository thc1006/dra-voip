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
	"maps"
	"path/filepath"
	"slices"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func testDB(t testing.TB) *bolt.DB {
	t.Helper()
	db, err := bolt.Open(filepath.Join(t.TempDir(), "state.db"), 0o600, &bolt.Options{PageSize: 4096})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func mustUpdate(t testing.TB, db *bolt.DB, f func(tx *bolt.Tx) error) {
	t.Helper()
	if err := db.Update(f); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaTable(t *testing.T) {
	if TargetSchema != 3 || !slices.Equal(SupportedSchemas, []uint32{1, 2, 3}) || MaxSupportedSchema() != 3 {
		t.Errorf("target %d, supported %v; want 3, [1 2 3]", TargetSchema, SupportedSchemas)
	}
	want := []string{"counts", "dbID", "productUUID", "schema", "writerMaxSchema"}
	if got := slices.Sorted(maps.Keys(metaKinds)); !slices.Equal(got, want) {
		t.Errorf("meta keys %v, schemas 1 to 3 have %v", got, want)
	}
	for k := range kinds {
		if !versionAllowed(1) || versionAllowed(2) || versionAllowed(0) {
			t.Errorf("kind %#x: schemas 1 to 3 have payload version 1 only", k)
		}
		path, key := bs("meta"), []byte("schema")
		if k != KindSchema {
			continue
		}
		v := Seal(path, key, Header{k, 2, Binary}, []byte{0, 0, 0, 1})
		if _, _, err := Open(path, key, v); verdict(err) != Unreadable {
			t.Errorf("payload version 2: %v, want unreadable", err)
		}
	}
}

// One key less or one more than meta/counts says is corrupt, in each
// counted root bucket and in an archived incarnation.
func TestCountsCatchOneMoreOrLess(t *testing.T) {
	gen := func(path [][]byte) []byte {
		v, err := sealJSON(path, []byte("gen"), KindGen, Gen{Incarnation: 1})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	rec := bs("rec", "lab.10.77.0.11")
	arc := bs("archive", "\x00\x00\x00\x00\x00\x00\x00\x07", "lab.10.77.0.11")
	for _, tc := range []struct {
		name string
		path [][]byte
		key  []byte
	}{
		{"markers", bs("markers"), []byte("\x00\x00\x00\x00\x00\x00\x00\x01")},
		{"rec", bs("rec"), []byte("lab.10.77.0.12")},
		{"archive", bs("archive"), []byte("\x00\x00\x00\x00\x00\x00\x00\x08")},
		{"archived records", arc[:2], []byte("lab.10.77.0.12")},
	} {
		for _, more := range []bool{false, true} {
			db := testDB(t)
			mustUpdate(t, db, func(tx *bolt.Tx) error {
				if err := putCounts(tx, Counts{}); err != nil {
					return err
				}
				for _, p := range [][][]byte{rec, arc} {
					if err := put(tx, p, []byte("gen"), gen(p)); err != nil {
						return err
					}
				}
				k := []byte("\x00\x00\x00\x00\x00\x00\x00\x01")
				return put(tx, bs("markers"), k, Seal(bs("markers"), k, Header{KindMarker, 1, JSON}, []byte("{}")))
			})
			mustUpdate(t, db, func(tx *bolt.Tx) error { return verifyCounts(tx) })
			if err := db.Update(func(tx *bolt.Tx) error {
				b := bucketAt(tx, tc.path)
				if !more {
					k, _ := b.Cursor().First()
					if b.Bucket(k) != nil {
						return b.DeleteBucket(k)
					}
					return b.Delete(k)
				}
				if tc.name == "markers" {
					k := append(tc.key[:7:7], 9)
					return b.Put(k, Seal(tc.path, k, Header{KindMarker, 1, JSON}, []byte("{}")))
				}
				_, err := b.CreateBucket(tc.key)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.View(verifyCounts); verdict(err) != Corrupt {
				t.Errorf("%s, one more %v: %v, want corrupt", tc.name, more, err)
			}
		}
	}
}

func TestCountsFields(t *testing.T) {
	path, key := bs("meta"), []byte("counts")
	for _, c := range []Counts{
		{Archive: 1},
		{Archive: 2, Archived: []ArchiveCount{{Incarnation: 3}, {Incarnation: 2}}},
		{Archive: 2, Archived: []ArchiveCount{{Incarnation: 3}, {Incarnation: 3}}},
	} {
		v, err := sealJSON(path, key, KindCounts, c)
		if err != nil {
			t.Fatal(err)
		}
		if err := openJSON(path, key, v, KindCounts, new(Counts)); verdict(err) != Unreadable {
			t.Errorf("counts %+v: %v, want unreadable", c, err)
		}
	}
}

// The writer refuses what a reader would refuse.
func TestWriterRefusesWhatReadersRefuse(t *testing.T) {
	db := testDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putCounts(tx, Counts{}) })
	k1, k2 := []byte("\x00\x00\x00\x00\x00\x00\x00\x01"), []byte("\x00\x00\x00\x00\x00\x00\x00\x02")
	moved := Seal(bs("markers"), k1, Header{KindMarker, 1, JSON}, []byte("{}"))
	if err := db.Update(func(tx *bolt.Tx) error { return put(tx, bs("markers"), k2, moved) }); err == nil {
		t.Error("put stored a value sealed for another key")
	}
	if err := db.Update(func(tx *bolt.Tx) error { return putCounts(tx, Counts{Archive: 1}) }); err == nil {
		t.Error("putCounts stored counts that do not list the archived incarnation")
	}
}

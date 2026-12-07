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
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"
	"slices"

	bolt "go.etcd.io/bbolt"
)

// Counts is meta/counts: the direct keys of each counted root bucket, and
// the records of each archive/<incarnation> in increasing order. meta is
// not counted; the schema fixes its keys.
type Counts struct {
	Markers  uint64         `json:"markers"`
	Boots    uint64         `json:"boots"`
	Granted  uint64         `json:"claims.granted"`
	Revoked  uint64         `json:"claims.revoked"`
	Retired  uint64         `json:"claims.retired"`
	Rec      uint64         `json:"rec"`
	Archive  uint64         `json:"archive"`
	Archived []ArchiveCount `json:"archived"`
}

// ArchiveCount is the number of records under one archived incarnation.
type ArchiveCount struct {
	Incarnation uint64 `json:"incarnation"`
	Records     uint64 `json:"records"`
}

func (c *Counts) checkFields() error {
	if uint64(len(c.Archived)) != c.Archive {
		return fmt.Errorf("%d archived incarnations listed, %d counted", len(c.Archived), c.Archive)
	}
	for i := 1; i < len(c.Archived); i++ {
		if c.Archived[i].Incarnation <= c.Archived[i-1].Incarnation {
			return errors.New("archived incarnations out of order")
		}
	}
	return nil
}

// root returns the count of a counted root bucket.
func (c *Counts) root(name string) *uint64 {
	return map[string]*uint64{
		"markers": &c.Markers, "boots": &c.Boots, "claims.granted": &c.Granted, "claims.revoked": &c.Revoked,
		"claims.retired": &c.Retired, "rec": &c.Rec, "archive": &c.Archive,
	}[name]
}

var metaPath = bs("meta")

func readCounts(tx *bolt.Tx) (Counts, error) {
	var c Counts
	k := []byte("counts")
	return c, openJSON(metaPath, k, getValue(tx, metaPath, k), KindCounts, &c)
}

func putCounts(tx *bolt.Tx, c Counts) error {
	v, err := sealChecked(metaPath, []byte("counts"), KindCounts, &c)
	if err != nil {
		return err
	}
	b, err := tx.CreateBucketIfNotExists(metaPath[0])
	if err != nil {
		return err
	}
	return b.Put([]byte("counts"), v)
}

// bs is a bucket path of names.
func bs(names ...string) [][]byte {
	p := make([][]byte, len(names))
	for i, n := range names {
		p[i] = []byte(n)
	}
	return p
}

// bucketAt returns the bucket at path, or nil.
func bucketAt(tx *bolt.Tx, path [][]byte) *bolt.Bucket {
	b := tx.Bucket(path[0])
	for _, name := range path[1:] {
		if b == nil {
			return nil
		}
		b = b.Bucket(name)
	}
	return b
}

// getValue returns the value at key in the buckets of path, or nil.
func getValue(tx *bolt.Tx, path [][]byte, key []byte) []byte {
	if b := bucketAt(tx, path); b != nil {
		return b.Get(key)
	}
	return nil
}

// sealChecked seals v, a pointer to a payload, after reading it back the
// way a reader would: the writer never stores what a reader refuses.
func sealChecked(path [][]byte, key []byte, kind Kind, v any) ([]byte, error) {
	value, err := sealJSON(path, key, kind, v)
	if err != nil {
		return nil, err
	}
	back := reflect.New(reflect.TypeOf(v).Elem()).Interface()
	if err := openJSON(path, key, value, kind, back); err != nil {
		return nil, fmt.Errorf("refusing to write: %w", err)
	}
	return value, nil
}

// getJSON decodes the value at key into v and reports whether there is one.
func getJSON(tx *bolt.Tx, path [][]byte, key []byte, kind Kind, v any) (bool, error) {
	value := getValue(tx, path, key)
	if value == nil {
		return false, nil
	}
	return true, openJSON(path, key, value, kind, v)
}

// putJSON writes v, a pointer to a payload, at key.
func putJSON(tx *bolt.Tx, path [][]byte, key []byte, kind Kind, v any) error {
	value, err := sealChecked(path, key, kind, v)
	if err != nil {
		return err
	}
	return put(tx, path, key, value)
}

// put writes value at key in the buckets of path, creating the buckets.
// meta/counts follows in the same transaction: one for a new key of a
// counted root bucket, a new record, a new archived incarnation, and a
// new record under one. So does the gen of a record for a new key in one
// of its buckets.
func put(tx *bolt.Tx, path [][]byte, key, value []byte) error {
	if _, _, err := Open(path, key, value); err != nil {
		return fmt.Errorf("refusing to write: %w", err)
	}
	c, err := readCounts(tx)
	if err != nil {
		return err
	}
	changed := false
	root := string(path[0])
	b, err := tx.CreateBucketIfNotExists(path[0])
	if err != nil {
		return err
	}
	for i, name := range path[1:] {
		if b.Bucket(name) == nil {
			if err := c.added(root, path[1], i+1); err != nil {
				return err
			}
			changed = true
		}
		if b, err = b.CreateBucketIfNotExists(name); err != nil {
			return err
		}
	}
	isNew := b.Get(key) == nil
	if len(path) == 1 && isNew {
		if err := c.added(root, nil, 0); err != nil {
			return err
		}
		changed = true
	}
	if err := b.Put(key, value); err != nil {
		return err
	}
	inRecord := len(path) == 3 && root == "rec" || len(path) == 4 && root == "archive"
	if inRecord && isNew && (&RecordCounts{}).of(string(path[len(path)-1])) != nil {
		if err := counted(tx, path, 1); err != nil {
			return err
		}
	}
	if !changed {
		return nil
	}
	return putCounts(tx, c)
}

// del removes key from a record's bucket at path and from its gen count.
// Nothing else in the database is ever removed this way.
func del(tx *bolt.Tx, path [][]byte, key []byte) error {
	if len(path) != 3 || string(path[0]) != "rec" || (&RecordCounts{}).of(string(path[2])) == nil {
		return fmt.Errorf("no deletes in %q", path)
	}
	b := bucketAt(tx, path)
	if b == nil || b.Get(key) == nil {
		return nil
	}
	// A corrupt value stays as evidence for the next start.
	if _, _, err := Open(path, key, b.Get(key)); err != nil {
		return err
	}
	if err := b.Delete(key); err != nil {
		return err
	}
	return counted(tx, path, -1)
}

// added counts a new key at depth under root: depth 0 is a key of the
// root bucket itself, depth 1 a record or incarnation, depth 2 a record
// of the archived incarnation inc.
func (c *Counts) added(root string, inc []byte, depth int) error {
	n := c.root(root)
	switch {
	case depth == 0 && n != nil, depth == 1 && (root == "rec" || root == "archive"):
		*n++
	}
	if root != "archive" || depth == 0 || depth > 2 {
		return nil
	}
	if len(inc) != 8 {
		return fmt.Errorf("%d-byte incarnation", len(inc))
	}
	i, found := slices.BinarySearchFunc(c.Archived, binary.BigEndian.Uint64(inc), func(a ArchiveCount, t uint64) int {
		return cmp.Compare(a.Incarnation, t)
	})
	if depth == 1 && !found {
		c.Archived = slices.Insert(c.Archived, i, ArchiveCount{Incarnation: binary.BigEndian.Uint64(inc)})
	}
	if depth == 2 && !found {
		return &ValueError{Corrupt, bs("meta", "counts"), fmt.Sprintf("incarnation %d is not counted", binary.BigEndian.Uint64(inc))}
	}
	if depth == 2 {
		c.Archived[i].Records++
	}
	return nil
}

var countedRoots = []string{"markers", "boots", "claims.granted", "claims.revoked", "claims.retired", "rec", "archive"}

// verifyCounts compares meta/counts with the keys there are. A difference
// is corrupt; counts are never rebuilt from a scan.
func verifyCounts(tx *bolt.Tx) error {
	stored, err := readCounts(tx)
	if err != nil {
		return err
	}
	found := Counts{Archived: []ArchiveCount{}}
	for _, name := range countedRoots {
		*found.root(name) = keys(tx.Bucket([]byte(name)))
	}
	if b := tx.Bucket([]byte("archive")); b != nil {
		if err := b.ForEach(func(k, _ []byte) error {
			if len(k) != 8 {
				return fmt.Errorf("%d-byte incarnation", len(k))
			}
			found.Archived = append(found.Archived, ArchiveCount{binary.BigEndian.Uint64(k), keys(b.Bucket(k))})
			return nil
		}); err != nil {
			return &ValueError{Corrupt, bs("archive"), err.Error()}
		}
	}
	if !reflect.DeepEqual(stored, found) {
		return &ValueError{Corrupt, bs("meta", "counts"), fmt.Sprintf("counts %+v, found %+v", stored, found)}
	}
	return forEachRecord(tx, func(rec [][]byte) error { return verifyRecord(tx, rec) })
}

// forEachRecord calls f with the path of each record, live and archived.
func forEachRecord(tx *bolt.Tx, f func(rec [][]byte) error) error {
	each := func(b *bolt.Bucket, parent [][]byte) error {
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, _ []byte) error { return f(append(parent[:len(parent):len(parent)], k)) })
	}
	if err := each(tx.Bucket([]byte("rec")), bs("rec")); err != nil {
		return err
	}
	if b := tx.Bucket([]byte("archive")); b != nil {
		return b.ForEach(func(inc, _ []byte) error { return each(b.Bucket(inc), [][]byte{[]byte("archive"), inc}) })
	}
	return nil
}

// keys counts the direct keys of b, a nested bucket as one.
func keys(b *bolt.Bucket) uint64 {
	var n uint64
	if b != nil {
		c := b.Cursor()
		for k, _ := c.First(); k != nil; k, _ = c.Next() {
			n++
		}
	}
	return n
}

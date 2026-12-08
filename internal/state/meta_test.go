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
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
)

var testMeta = Meta{Schema: 1, DBID: ids.DBID{0xdb, 1}, ProductUUID: "4c4c4544-0035-4810-8031-b4c04f4e3432", WriterMaxSchema: 1}

var testMarker = Marker{
	Path: "/var/lib/dra-voip/archive/20261207T000000Z-1/state.db", SHA256: "unreadable", ReadTo: 8192, Size: 16384,
	Reason: "crc32c mismatch", BootID: "3f1d2c4b-5a69-4e7f-8a9b-0c1d2e3f4a5b", Time: 1765065600000000000,
	DBID: ids.DBID{0xdb, 2}, Inode: 131075, FSID: [2]int32{-1, 7},
}

func TestMetaRoundTrip(t *testing.T) {
	db := testDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putMeta(tx, testMeta) })
	var got Meta
	var counts Counts
	if err := db.View(func(tx *bolt.Tx) (err error) {
		if got, err = readMeta(tx); err != nil {
			return err
		}
		counts, err = readCounts(tx)
		return err
	}); err != nil || got != testMeta {
		t.Errorf("readMeta = %+v, %v", got, err)
	}
	if counts.Rec != 0 || counts.Archived == nil {
		t.Errorf("new counts %+v", counts)
	}
	for _, bad := range []string{"", "4C4C4544-0035-4810-8031-B4C04F4E3432", "4c4c4544-0035-4810-8031-b4c04f4e343\x01"} {
		m := testMeta
		m.ProductUUID = bad
		if err := db.Update(func(tx *bolt.Tx) error { return putMeta(tx, m) }); err == nil {
			t.Errorf("putMeta with productUUID %q", bad)
		}
	}
}

// Every marker is its own key, so the 200th fits like the first.
func TestMarkers(t *testing.T) {
	db := testDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putMeta(tx, testMeta) })
	for i := range 200 {
		mustUpdate(t, db, func(tx *bolt.Tx) error {
			seq, err := putMarker(tx, testMarker)
			if err == nil && seq != uint64(i+1) {
				t.Errorf("marker %d has sequence %d", i+1, seq)
			}
			return err
		})
	}
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		c, err := readCounts(tx)
		if c.Markers != 200 {
			t.Errorf("counted %d markers", c.Markers)
		}
		return err
	})
	for _, m := range []Marker{
		{SHA256: "unreadable", ReadTo: 1, Size: 1},
		{SHA256: "00", ReadTo: 1, Size: 1},
		{BootID: "3F1D2C4B-5A69-4E7F-8A9B-0C1D2E3F4A5B"},
	} {
		bad := testMarker
		if m.SHA256 != "" {
			bad.SHA256, bad.ReadTo, bad.Size = m.SHA256, m.ReadTo, m.Size
		} else {
			bad.BootID = m.BootID
		}
		if err := db.Update(func(tx *bolt.Tx) error { _, err := putMarker(tx, bad); return err }); err == nil {
			t.Errorf("putMarker(%+v)", bad)
		}
	}
}

// encoding/json fills a short array with zeros and drops extra elements.
func TestMarkerArrayLength(t *testing.T) {
	path, key := bs("markers"), []byte("\x00\x00\x00\x00\x00\x00\x00\x01")
	good, err := sealChecked(path, key, KindMarker, &testMarker)
	if err != nil {
		t.Fatal(err)
	}
	for _, fsid := range []string{`[-1]`, `[-1,7,0]`, `[-0,7]`} {
		payload := strings.Replace(string(good[headerLen:len(good)-4]), `[-1,7]`, fsid, 1)
		v := Seal(path, key, Header{KindMarker, 1, JSON}, []byte(payload))
		if err := openJSON(path, key, v, KindMarker, new(Marker)); verdict(err) != Unreadable {
			t.Errorf("fsid %s: %v, want unreadable", fsid, err)
		}
	}
}

// putMeta rewrites the keys it owns and keeps the counts; readMeta reads
// each key from its own value.
func TestPutMetaAgain(t *testing.T) {
	db := testDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putMeta(tx, testMeta) })
	mustUpdate(t, db, func(tx *bolt.Tx) error { _, err := putMarker(tx, testMarker); return err })
	again := testMeta
	again.Schema, again.WriterMaxSchema = 3, 4
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putMeta(tx, again) })
	if err := db.View(func(tx *bolt.Tx) error {
		m, err := readMeta(tx)
		if m != again {
			t.Errorf("readMeta = %+v, want %+v", m, again)
		}
		if err != nil {
			return err
		}
		return verifyCounts(tx)
	}); err != nil {
		t.Error(err)
	}
}

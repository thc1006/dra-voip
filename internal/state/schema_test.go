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
	"os"
	"slices"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
)

// schema1 stores v, a pointer to an epoch or a block, at key as a writer
// of schema 1 did.
func schema1(t *testing.T, tx *LocalTx, path [][]byte, key []byte, kind Kind, v any) error {
	return put(tx.tx, path, key, Seal(path, key, Header{kind, payloadV1, JSON}, withoutAdded(t, v)))
}

// A database of schema 1 with a block that was Serving in an earlier
// boot: Migrate confirms the block's epoch at the start's boottime, not
// at the block's boottime of the other boot, and confirms no other epoch;
// every epoch gets protocol 1. Then only a binary that reads the target
// schema takes the database, and Migrate does not write it again. An archived
// record's Serving block confirms its epoch too.
func TestMigrateSchema1(t *testing.T) {
	path, _ := created(t)
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	serving, ended := ids.EpochID{0xe1}, ids.EpochID{0xe2}
	const archived = "lab.10.77.0.12"
	block := testBlock
	block.State, block.Epoch, block.StateBootID, block.StateBoottime = "Serving", serving, "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d", 777
	localUpdate(t, db, func(tx *LocalTx) error {
		m, err := readMeta(tx.tx)
		m.Schema, m.WriterMaxSchema = 1, 1
		blocks, epochs := bs("rec", testRecord, "blocks"), bs("rec", testRecord, "epochs")
		e := Epoch{Block: testDevice, ClaimUID: testUID, BootID: testBootID}
		old := e
		old.End = "exited"
		gone := bs("rec", archived, "blocks")
		return errors.Join(err, putMeta(tx.tx, m), tx.CreateRecord(testRecord, testGen),
			schema1(t, tx, blocks, []byte(testName()), KindBlock, &block),
			schema1(t, tx, epochs, serving[:], KindEpoch, &e), schema1(t, tx, epochs, ended[:], KindEpoch, &old),
			tx.CreateRecord(archived, Gen{Incarnation: 2}), schema1(t, tx, gone, []byte(testName()), KindBlock, &block),
			schema1(t, tx, bs("rec", archived, "epochs"), serving[:], KindEpoch, &e), tx.ArchiveRecord(archived))
	})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if r := Verify(context.Background(), path, testMeta.ProductUUID, 0); r.Verdict != 0 || r.Schema != 1 {
		t.Fatalf("Verify of schema 1: %+v, want usable", r)
	}
	if db, err = bolt.Open(path, 0o600, nil); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db, 5); err != nil {
		t.Fatal(err)
	}
	localUpdate(t, db, func(tx *LocalTx) error {
		e, _, err := tx.Epoch(testRecord, serving)
		if !e.Confirmed || e.ConfirmedBoottime != 5 || e.Proto != 1 {
			t.Errorf("epoch of the Serving block: %+v, want confirmed at 5 with protocol 1", e)
		}
		if e, _, _ := tx.Epoch(testRecord, ended); e.Confirmed || e.Proto != 1 || e.End != "exited" {
			t.Errorf("ended epoch: %+v, want unconfirmed, protocol 1, exited", e)
		}
		var a Epoch
		_, aerr := getJSON(tx.tx, bs("archive", string(binary.BigEndian.AppendUint64(nil, 2)), archived, "epochs"), serving[:], KindEpoch, &a)
		if !a.Confirmed || a.ConfirmedBoottime != 5 || a.Proto != 1 {
			t.Errorf("archived epoch of a Serving block: %+v, %v; want confirmed at 5 with protocol 1", a, aerr)
		}
		return err
	})
	newest := func() (id int) { _ = db.View(func(tx *bolt.Tx) error { id = tx.ID(); return nil }); return id }
	before := newest()
	if err := Migrate(db, 6); err != nil || newest() != before {
		t.Errorf("Migrate of the target schema: %v, transaction %d after %d; want no write", err, newest(), before)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if r := Verify(context.Background(), path, testMeta.ProductUUID, 0); r.Verdict != 0 || r.Schema != 3 || r.WriterMaxSchema != 3 {
		t.Errorf("Verify after the migration: %+v, want usable at schema 3", r)
	}
	defer func(s []uint32) { SupportedSchemas = s }(SupportedSchemas)
	SupportedSchemas = []uint32{1}
	if r := verifyFile(path, testMeta.ProductUUID, 0); r.Verdict != Unreadable || r.Schema != 3 {
		t.Errorf("Verify by a binary of schema 1: %+v, want unreadable", r)
	}
}

// A database of schema 2 has epochs and no claimepochs. Migrate writes
// the key of each epoch, in a live and in an archived record, and each
// gen counts them.
func TestMigrateSchema2(t *testing.T) {
	path, _ := created(t)
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	const archived, empty, other = "lab.10.77.0.12", "lab.10.77.0.13", "6d2e9a1c-0b3f-4c8d-9e7a-5f4b3c2d1e0f"
	inc := string(binary.BigEndian.AppendUint64(nil, 2))
	e := Epoch{Block: testDevice, ClaimUID: testUID, BootID: testBootID, Proto: 1}
	o := e
	o.ClaimUID = other
	want := map[string][]string{
		"rec/" + testRecord:               {string(uidKey(t, testUID)) + "\xe1" + strings.Repeat("\x00", 15), string(uidKey(t, other)) + "\xe2" + strings.Repeat("\x00", 15)},
		"archive/" + inc + "/" + archived: {string(uidKey(t, other)) + "\xe3" + strings.Repeat("\x00", 15)},
		"rec/" + empty:                    nil,
	}
	localUpdate(t, db, func(tx *LocalTx) error {
		m, err := readMeta(tx.tx)
		m.Schema, m.WriterMaxSchema = 2, 2
		live, gone := bs("rec", testRecord, "epochs"), bs("rec", archived, "epochs")
		return errors.Join(err, putMeta(tx.tx, m), tx.CreateRecord(testRecord, testGen), tx.CreateRecord(empty, testGen),
			putJSON(tx.tx, live, []byte{0xe1, 15: 0}, KindEpoch, &e), putJSON(tx.tx, live, []byte{0xe2, 15: 0}, KindEpoch, &o),
			tx.CreateRecord(archived, Gen{Incarnation: 2}), putJSON(tx.tx, gone, []byte{0xe3, 15: 0}, KindEpoch, &o), tx.ArchiveRecord(archived))
	})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if r := Verify(t.Context(), path, testMeta.ProductUUID, 0); r.Verdict != 0 || r.Schema != 2 {
		t.Fatalf("Verify of schema 2: %+v, want usable", r)
	}
	if db, err = bolt.Open(path, 0o600, nil); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db, 5); err != nil {
		t.Fatal(err)
	}
	err = db.View(func(tx *bolt.Tx) error {
		for rec, keys := range want {
			path := bs(strings.Split(rec, "/")...)
			var got []string
			if b := bucketAt(tx, append(path, []byte("claimepochs"))); b != nil {
				_ = b.ForEach(func(k, _ []byte) error { got = append(got, string(k)); return nil })
			}
			g, err := readGen(tx, path)
			if !slices.Equal(got, keys) || g.Counts.ClaimEpochs != uint64(len(keys)) || err != nil {
				t.Errorf("%q after Migrate: claimepochs keys %x, counts %+v, %v; want keys %x and their count", rec, got, g.Counts, err, keys)
			}
		}
		return nil
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	if r := Verify(t.Context(), path, testMeta.ProductUUID, 0); r.Verdict != 0 || r.Schema != 3 || r.WriterMaxSchema != 3 {
		t.Errorf("Verify after the migration: %+v, want usable at schema 3", r)
	}
}

// The binary before schema 3 reads schemas 1 and 2 and knows no
// claimepochs. It refuses a database of schema 3 at meta/schema, before
// the bucket, and writes nothing. Under schema 2 it would take the bucket
// for corruption and archive the file.
func TestBinaryOfSchema2RefusesSchema3(t *testing.T) {
	path, b := scenarioFile(t)
	defer func(s []uint32, r []string) { SupportedSchemas, recordBuckets = s, r }(SupportedSchemas, recordBuckets)
	SupportedSchemas, recordBuckets = []uint32{1, 2}, slices.DeleteFunc(slices.Clone(recordBuckets), func(n string) bool { return n == "claimepochs" })
	r := verifyBytes(t, path, b)
	if r.Verdict != Unreadable || r.Schema != 3 || !strings.Contains(r.Refusal(), "upgrade to a release that reads schema 3") {
		t.Errorf("schema 3: %+v, %q; want unreadable and an upgrade", r, r.Refusal())
	}
	if r := inspectFile(path); r.Verdict != Unreadable {
		t.Errorf("inspectFile of schema 3: %+v, want unreadable", r)
	}
	as2 := edited(t, path, b, func(tx *bolt.Tx) error {
		m, err := readMeta(tx)
		m.Schema, m.WriterMaxSchema = 2, 2
		return errors.Join(err, putMeta(tx, m))
	})
	if r := verifyBytes(t, path, as2); r.Verdict != Corrupt || !strings.Contains(r.Evidence, "no bucket belongs here") {
		t.Errorf("the same buckets as schema 2: %+v, want corrupt for a bucket that does not belong", r)
	}
}

// A start that has nothing to migrate still records what this binary
// reads: a transitional release raises meta/writerMaxSchema, a release
// rolled back to lowers it, and neither changes a newer meta/schema. A
// newer schema that already records this binary is not written.
func TestMigrateWriterMaxSchema(t *testing.T) {
	for _, tc := range []struct {
		name           string
		schema, writer uint32
		supported      []uint32
		unwritten      bool
	}{
		{"a transitional release", TargetSchema, TargetSchema, []uint32{TargetSchema, TargetSchema + 1}, false},
		{"a transitional release on the next schema", TargetSchema + 1, TargetSchema, []uint32{TargetSchema, TargetSchema + 1}, false},
		{"after a rollback", TargetSchema, TargetSchema + 1, []uint32{TargetSchema}, false},
		{"a transitional release again on the next schema", TargetSchema + 1, TargetSchema + 1, []uint32{TargetSchema, TargetSchema + 1}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := created(t)
			db, err := bolt.Open(path, 0o600, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			localUpdate(t, db, func(tx *LocalTx) error {
				m, err := readMeta(tx.tx)
				m.Schema, m.WriterMaxSchema = tc.schema, tc.writer
				return errors.Join(err, putMeta(tx.tx, m))
			})
			defer func(s []uint32) { SupportedSchemas = s }(SupportedSchemas)
			SupportedSchemas = tc.supported
			var before, after int
			_ = db.View(func(tx *bolt.Tx) error { before = tx.ID(); return nil })
			if err := Migrate(db, 5); err != nil {
				t.Fatal(err)
			}
			var m Meta
			err = db.View(func(tx *bolt.Tx) (err error) { m, err = readMeta(tx); after = tx.ID(); return err })
			if want := slices.Max(tc.supported); err != nil || m.Schema != tc.schema || m.WriterMaxSchema != want {
				t.Errorf("after Migrate: schema %d, writerMaxSchema %d, %v; want %d and %d", m.Schema, m.WriterMaxSchema, err, tc.schema, want)
			}
			if tc.unwritten && after != before {
				t.Errorf("Migrate wrote transaction %d after %d; want no write", after, before)
			}
		})
	}
}

// An epoch that does not decode stops the migration with an error that
// names it, and the node formats that error after it closed the database.
func TestMigrateRefusesUnreadableEpoch(t *testing.T) {
	path, _ := created(t)
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	localUpdate(t, db, func(tx *LocalTx) error {
		m, err := readMeta(tx.tx)
		m.Schema, m.WriterMaxSchema = 2, 2
		epochs := bs("rec", testRecord, "epochs")
		gen := Seal(epochs, testEpochID[:], Header{KindGen, payloadV1, JSON}, []byte("{}"))
		err = errors.Join(err, putMeta(tx.tx, m), tx.CreateRecord(testRecord, testGen))
		if err != nil {
			return err
		}
		b, err := bucketAt(tx.tx, epochs[:2]).CreateBucketIfNotExists(epochs[2])
		return errors.Join(err, b.Put(testEpochID[:], gen))
	})
	err = Migrate(db, 5)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if verdict(err) != Unreadable || !strings.Contains(err.Error(), "kind 0x10 where 0x15 belongs") {
		t.Errorf("Migrate = %v, want unreadable for the epoch of another kind", err)
	}
}

// A database of schema 2 that already holds a claimepochs key, of no
// epoch, is not migrated: Migrate fails and writes nothing, so no start
// reads a claimepochs that names an epoch the record does not have.
func TestMigrateRefusesStrayKey(t *testing.T) {
	path, _ := created(t)
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	localUpdate(t, db, func(tx *LocalTx) error {
		m, err := readMeta(tx.tx)
		m.Schema, m.WriterMaxSchema = 2, 2
		e := Epoch{Block: testDevice, ClaimUID: testUID, BootID: testBootID, Proto: 1}
		return errors.Join(err, putMeta(tx.tx, m), tx.CreateRecord(testRecord, testGen),
			putJSON(tx.tx, bs("rec", testRecord, "epochs"), testEpochID[:], KindEpoch, &e),
			indexEpoch(tx.tx, bs("rec", testRecord), testBootID, ids.EpochID{0xe7}))
	})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if r := Verify(t.Context(), path, testMeta.ProductUUID, 0); r.Verdict != 0 || r.Schema != 2 {
		t.Fatalf("Verify of schema 2: %+v, want usable", r)
	}
	before, _ := os.ReadFile(path)
	if db, err = bolt.Open(path, 0o600, nil); err != nil {
		t.Fatal(err)
	}
	err = Migrate(db, 5)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// The node formats the error after it closed the database.
	if verdict(err) != Corrupt || !strings.Contains(err.Error(), "2 keys, the record's 1 epochs") {
		t.Errorf("Migrate = %v, want corrupt for the key without an epoch", err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, before) {
		t.Error("the failed Migrate changed the file")
	}
}

// The same in an archived record, whose path holds the incarnation's key.
func TestMigrateRefusesArchivedStrayKey(t *testing.T) {
	path, _ := created(t)
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	const gone = "lab.10.77.0.13"
	localUpdate(t, db, func(tx *LocalTx) error {
		m, err := readMeta(tx.tx)
		m.Schema, m.WriterMaxSchema = 2, 2
		e := Epoch{Block: testDevice, ClaimUID: testUID, BootID: testBootID}
		err = errors.Join(err, putMeta(tx.tx, m), tx.CreateRecord(gone, Gen{Incarnation: 3}),
			tx.AddEpoch(gone, testEpochID, e), tx.ArchiveRecord(gone))
		archived := bs("archive", string(binary.BigEndian.AppendUint64(nil, 3)), gone)
		return errors.Join(err, indexEpoch(tx.tx, archived, testBootID, ids.EpochID{0xe7}))
	})
	err = Migrate(db, 5)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if verdict(err) != Corrupt || !strings.Contains(err.Error(), `"lab.10.77.0.13"/"claimepochs": 2 keys`) {
		t.Errorf("Migrate = %v, want corrupt for the archived key without an epoch", err)
	}
}

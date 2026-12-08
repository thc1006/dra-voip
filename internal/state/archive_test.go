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
	"slices"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
)

var (
	testEpochID = ids.EpochID{0xe0}
	testEpoch   = Epoch{Block: testDevice, ClaimUID: testUID, CallerPID: 4242, CallerStart: 98765, BootID: testBootID, RelayEpoch: "re-" + strings.Repeat("1", 40)}
	testEventID = ids.EventID{0xee}
	testEvent   = Event{Block: testDevice, BlockQuarantine: "bq-" + strings.Repeat("2", 64), Synced: false}
	testChange  = Change{Block: testDevice, ToState: "Quarantined", ClaimUID: testUID, Reason: "ForeignSocket"}
)

// putHistoryOfRecord stores an epoch, an event and a pending sync in the
// test record.
func putHistoryOfRecord(tx *LocalTx) error {
	if err := tx.AddEpoch(testRecord, testEpochID, testEpoch); err != nil {
		return err
	}
	if err := tx.AddEvent(testRecord, testEventID, testEvent); err != nil {
		return err
	}
	return tx.AddSync(testRecord, 5, testChange)
}

func recordDB(t *testing.T) *bolt.DB {
	t.Helper()
	db := intentDB(t)
	localUpdate(t, db, putHistoryOfRecord)
	return db
}

func TestEpochsEventsSyncs(t *testing.T) {
	db := recordDB(t)
	localUpdate(t, db, func(tx *LocalTx) error {
		if e, ok, err := tx.Epoch(testRecord, testEpochID); !ok || e != testEpoch {
			t.Errorf("Epoch = %+v, %v, %v", e, ok, err)
		}
		if err := tx.AddEpoch(testRecord, testEpochID, testEpoch); err == nil {
			t.Error("AddEpoch added an epoch twice")
		}
		if err := tx.ChangeEpoch(testRecord, testEpochID, func(e *Epoch) error { e.End = "Exited"; return nil }); err != nil {
			return err
		}
		if err := tx.ChangeEvent(testRecord, testEventID, func(e *Event) error { e.Synced = true; return nil }); err != nil {
			return err
		}
		if c, ok, err := tx.Sync(testRecord, 5); !ok || c != testChange {
			t.Errorf("Sync = %+v, %v, %v", c, ok, err)
		}
		return tx.DeleteSync(testRecord, 5)
	})
	if err := db.View(func(tx *bolt.Tx) error {
		l := &LocalTx{tx}
		e, _, _ := l.Epoch(testRecord, testEpochID)
		ev, _, _ := l.Event(testRecord, testEventID)
		if _, ok, _ := l.Sync(testRecord, 5); ok || e.End != "Exited" || !ev.Synced {
			t.Errorf("epoch %+v, event %+v, sync left %v", e, ev, ok)
		}
		return verifyCounts(tx)
	}); err != nil {
		t.Error(err)
	}
	for name, err := range map[string]error{
		"epoch name":  (&Epoch{Block: testDevice, ClaimUID: testUID, BootID: testBootID, RelayEpoch: "re-1"}).checkFields(),
		"epoch boot":  (&Epoch{Block: testDevice, ClaimUID: testUID, BootID: ""}).checkFields(),
		"epoch claim": (&Epoch{Block: testDevice, BootID: testBootID}).checkFields(),
		"event name":  (&Event{Block: testDevice, BlockQuarantine: "re-" + strings.Repeat("2", 64)}).checkFields(),
		"event block": (&Event{Block: "x"}).checkFields(),
		"change":      (&Change{Block: testDevice, ToState: "Ready", Reason: "x"}).checkFields(),
		"no reason":   (&Change{Block: testDevice, ToState: "Cleaning"}).checkFields(),
	} {
		if err == nil {
			t.Errorf("%s passed", name)
		}
	}
	checkZeroRoundTrip(t, Epoch{})
	checkZeroRoundTrip(t, Event{})
}

func TestClaimEpochs(t *testing.T) {
	const other = "6d2e9a1c-0b3f-4c8d-9e7a-5f4b3c2d1e0f"
	localUpdate(t, recordDB(t), func(tx *LocalTx) error {
		if err := tx.AddEpoch(testRecord, ids.EpochID{0xe1}, Epoch{Block: testDevice, ClaimUID: other, BootID: testBootID}); err != nil {
			return err
		}
		for uid, want := range map[string][]ids.EpochID{testUID: {testEpochID}, other: {{0xe1}}, testBootID: nil} {
			if got, err := tx.ClaimEpochs(testRecord, uid); err != nil || !slices.Equal(got, want) {
				t.Errorf("ClaimEpochs(%s) = %v, %v; want %v", uid, got, err, want)
			}
		}
		return nil
	})
}

// A transfer moves the record whole; every value is resealed for its new
// path with the same payload, and the counts follow.
func TestArchiveRecord(t *testing.T) {
	db := recordDB(t)
	var before [][]byte
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		before = payloads(t, bucketAt(tx, bs("rec", testRecord)), bs("rec", testRecord))
		return nil
	})
	localUpdate(t, db, func(tx *LocalTx) error { return tx.ArchiveRecord(testRecord) })
	if err := db.View(func(tx *bolt.Tx) error {
		arc := [][]byte{[]byte("archive"), {0, 0, 0, 0, 0, 0, 0, 1}, []byte(testRecord)}
		if tx.Bucket([]byte("rec")).Bucket([]byte(testRecord)) != nil {
			t.Error("the record is still live")
		}
		if after := payloads(t, bucketAt(tx, arc), arc); !slicesEqual(before, after) {
			t.Error("archiving changed a payload")
		}
		c, err := readCounts(tx)
		if c.Rec != 0 || c.Archive != 1 || len(c.Archived) != 1 || c.Archived[0] != (ArchiveCount{1, 1}) {
			t.Errorf("counts %+v", c)
		}
		if err != nil {
			return err
		}
		return verifyCounts(tx)
	}); err != nil {
		t.Error(err)
	}
	// The same record and incarnation cannot be archived twice.
	err := Update(db, func(tx *LocalTx) error {
		if err := tx.CreateRecord(testRecord, testGen); err != nil {
			return err
		}
		return tx.ArchiveRecord(testRecord)
	})
	if err == nil || !strings.Contains(err.Error(), "archived already") {
		t.Errorf("archiving twice: %v", err)
	}
}

// Bytes that fail their check are never resealed: a transfer over a bad
// value fails as corrupt and changes nothing.
func TestArchiveRefusesUncheckedBytes(t *testing.T) {
	db := recordDB(t)
	path := bs("rec", testRecord, "epochs")
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		b := bucketAt(tx, path)
		k, v := b.Cursor().First()
		bad := bytes.Clone(v)
		bad[EnvelopeLen] ^= 1
		return b.Put(bytes.Clone(k), bad)
	})
	err := Update(db, func(tx *LocalTx) error { return tx.ArchiveRecord(testRecord) })
	if verdict(err) != Corrupt {
		t.Errorf("ArchiveRecord = %v, want corrupt", err)
	}
	if err := db.View(func(tx *bolt.Tx) error {
		if tx.Bucket([]byte("archive")) != nil || bucketAt(tx, bs("rec", testRecord)) == nil {
			t.Error("a failed transfer moved something")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A value copied as it is to another key, record or archive is corrupt.
func TestValueMovedIsCorrupt(t *testing.T) {
	db := recordDB(t)
	from, key := bs("rec", testRecord, "epochs"), testEpochID[:]
	other := ids.EpochID{0xe1}
	for _, to := range []struct {
		path [][]byte
		key  []byte
	}{
		{from, other[:]},
		{bs("rec", "lab.10.77.0.12", "epochs"), key},
		{[][]byte{[]byte("archive"), {0, 0, 0, 0, 0, 0, 0, 1}, []byte(testRecord), []byte("epochs")}, key},
	} {
		if err := db.View(func(tx *bolt.Tx) error {
			_, _, err := Open(to.path, to.key, getValue(tx, from, key))
			if verdict(err) != Corrupt {
				t.Errorf("%q/%x: %v, want corrupt", to.path, to.key, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// payloads returns every header and payload under b, in key order.
func payloads(t *testing.T, b *bolt.Bucket, path [][]byte) [][]byte {
	t.Helper()
	var out [][]byte
	if err := b.ForEach(func(k, v []byte) error {
		if v == nil {
			out = append(out, payloads(t, b.Bucket(k), append(path[:len(path):len(path)], k))...)
			return nil
		}
		out = append(out, append(bytes.Clone(k), v[:len(v)-4]...))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func slicesEqual(a, b [][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			return false
		}
	}
	return len(a) > 0
}

// An archived incarnation that meta/counts does not list is corrupt, not
// a panic or a count on the wrong incarnation.
func TestArchiveIntoUncountedIncarnation(t *testing.T) {
	db := recordDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		a, err := tx.CreateBucketIfNotExists([]byte("archive"))
		if err != nil {
			return err
		}
		_, err = a.CreateBucket([]byte{0, 0, 0, 0, 0, 0, 0, 1})
		return err
	})
	err := Update(db, func(tx *LocalTx) error { return tx.ArchiveRecord(testRecord) })
	if verdict(err) != Corrupt {
		t.Errorf("ArchiveRecord = %v, want corrupt", err)
	}
}

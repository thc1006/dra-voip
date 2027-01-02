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
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
)

var (
	testEpochID = ids.EpochID{0xe0}
	testEpoch   = Epoch{Block: testDevice, ClaimUID: testUID, CallerPID: 4242, CallerStart: 98765, BootID: testBootID, RelayEpoch: "re-" + strings.Repeat("1", 40),
		Proto: 2, Confirmed: true, ConfirmedBoottime: 1000, ReadyToRegister: true, RegisteredToken: "k-1", Draining: Draining{Boottime: 2000, Source: "ReportDraining"},
		DrainReport:   DrainReport{Seq: 7, Digest: strings.Repeat("d", 64), Answer: strings.Repeat("a", 64), Boottime: 3000},
		DrainConflict: DrainReport{Seq: 8, Digest: strings.Repeat("e", 64), Answer: strings.Repeat("b", 64), Boottime: 4000}, JournalSeq: 9, Recreated: true}
	testEventID = ids.EventID{0xee}
	testEvent   = Event{Block: testDevice, Reason: "ForeignSocket", BlockState: "Starting", Epoch: testEpochID, ObservedAt: 1765353600000000000, BlockQuarantine: "bq-" + strings.Repeat("2", 64), Synced: false}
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

// A change names the UID of its claim, and an event that has one of the
// added fields has both; its BlockQuarantine may come later.
func TestChangeAndEventFields(t *testing.T) {
	c := Change{Block: testDevice, ToState: "Cooling", Reason: "x", ClaimUID: "x"}
	if err := c.checkFields(); err == nil {
		t.Errorf("change %+v passed", c)
	}
	e := testEvent
	e.BlockQuarantine = ""
	if err := e.checkFields(); err != nil {
		t.Errorf("event %+v: %v", e, err)
	}
	e.BlockState = ""
	if err := e.checkFields(); err == nil {
		t.Errorf("event %+v passed", e)
	}
}

// A tightening whose value does not open fails the list of them.
func TestSyncsCorrupt(t *testing.T) {
	db := recordDB(t)
	err := db.Update(func(tx *bolt.Tx) error {
		b := bucketAt(tx, bs("rec", testRecord, "sync"))
		k, v := b.Cursor().First()
		v = bytes.Clone(v)
		v[len(v)-1] ^= 1
		return b.Put(k, v)
	})
	if err != nil {
		t.Fatal(err)
	}
	localUpdate(t, db, func(tx *LocalTx) error {
		if gens, err := tx.Syncs(testRecord); err == nil {
			t.Errorf("Syncs = %v, want an error", gens)
		}
		return nil
	})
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
		if err := tx.AddSync(testRecord, 300, testChange); err != nil {
			return err
		}
		if gens, err := tx.Syncs(testRecord); err != nil || !slices.Equal(gens, []uint64{5, 300}) {
			t.Errorf("Syncs = %v, %v; want 5 and 300", gens, err)
		}
		return errors.Join(tx.DeleteSync(testRecord, 5), tx.DeleteSync(testRecord, 300))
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
		"protocol":    (&Epoch{Block: testDevice, ClaimUID: testUID, BootID: testBootID, Proto: 3}).checkFields(),
		"drain from":  (&Epoch{Block: testDevice, ClaimUID: testUID, BootID: testBootID, Draining: Draining{Source: "SIGTERM"}}).checkFields(),
		"drain push":  (&Epoch{Block: testDevice, ClaimUID: testUID, BootID: testBootID, Draining: Draining{Source: "DrainRequest"}}).checkFields(),
		"drain hash":  (&Epoch{Block: testDevice, ClaimUID: testUID, BootID: testBootID, DrainReport: DrainReport{Answer: "AB"}}).checkFields(),
		"other hash":  (&Epoch{Block: testDevice, ClaimUID: testUID, BootID: testBootID, DrainConflict: DrainReport{Digest: "ab"}}).checkFields(),
		"event name":  (&Event{Block: testDevice, Reason: "x", BlockState: "Starting", BlockQuarantine: "re-" + strings.Repeat("2", 64)}).checkFields(),
		"event block": (&Event{Block: "x", Reason: "x", BlockState: "Starting"}).checkFields(),
		"event state": (&Event{Block: testDevice, Reason: "x", BlockState: "Ready"}).checkFields(),
		"event cause": (&Event{Block: testDevice, BlockState: "Starting"}).checkFields(),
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

// addedFields are the fields of an epoch or a block that values written
// before them lack.
var addedFields = []string{"proto", "confirmed", "confirmedBoottime", "readyToRegister", "registeredToken",
	"draining", "drainReport", "drainConflict", "journalSeq", "recreated", "coolingTable", "coolingCounter", "quietBootID", "quietBoottime",
	"quietFloor", "untrusted"}

// withoutAdded encodes v, a pointer to an epoch or a block, as a writer
// before addedFields did.
func withoutAdded(t *testing.T, v any) []byte {
	t.Helper()
	b, err := encodeJSON(v)
	var m map[string]json.RawMessage
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range addedFields {
		delete(m, f)
	}
	b, _ = json.Marshal(m)
	return b
}

// An epoch and a block stored before the added fields read with them zero.
func TestEpochAndBlockWithoutAddedFields(t *testing.T) {
	var e Epoch
	err := decodeJSON(withoutAdded(t, &testEpoch), &e)
	if want := (Epoch{Block: testDevice, ClaimUID: testUID, CallerPID: 4242, CallerStart: 98765, BootID: testBootID, RelayEpoch: testEpoch.RelayEpoch}); err != nil || e != want {
		t.Errorf("epoch %+v, %v; want %+v", e, err, want)
	}
	var b BlockRecord
	if err := decodeJSON(withoutAdded(t, &testBlock), &b); err != nil || !reflect.DeepEqual(b, testBlock) {
		t.Errorf("block %+v, %v; want %+v", b, err, testBlock)
	}
}

// A quarantine event as origin/main's writer stored it, before the added
// fields: the bytes of its line in the golden file then. The database stays
// usable, the event reads as old and unsynced, and a change writes it whole.
func TestEventWithoutAddedFields(t *testing.T) {
	path, _ := created(t)
	events := bs("rec", testRecord, "events")
	payload := `{"block":"` + testDevice + `","blockQuarantine":"bq-` + strings.Repeat("2", 64) + `","synced":false}`
	value := Seal(events, testEventID[:], Header{KindEvent, payloadV1, JSON}, []byte(payload))
	if got := fmt.Sprintf("%x %x", value[:headerLen], value[len(value)-4:]); got != "44560116000101000000008e 6032ddcf" {
		t.Fatalf("header and crc32c %s, want the golden line's", got)
	}
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	localUpdate(t, db, func(tx *LocalTx) error {
		if err := tx.CreateRecord(testRecord, Gen{Incarnation: 1}); err != nil {
			return err
		}
		return put(tx.tx, events, testEventID[:], value)
	})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if r := Verify(context.Background(), path, testMeta.ProductUUID, 0); r.Verdict != 0 {
		t.Fatalf("Verify: %+v, want usable", r)
	}
	if db, err = bolt.Open(path, 0o600, nil); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	localUpdate(t, db, func(tx *LocalTx) error {
		e, ok, err := tx.Event(testRecord, testEventID)
		if err != nil || !ok || !e.Old() || e.Block != testDevice || e.Synced {
			t.Errorf("Event = %+v, %v, %v; want an old unsynced event of %s", e, ok, err, testDevice)
		}
		if got, err := tx.Events(testRecord); err != nil || !slices.Equal(got, []ids.EventID{testEventID}) {
			t.Errorf("Events = %v, %v; want %v", got, err, testEventID)
		}
		return tx.ChangeEvent(testRecord, testEventID, func(e *Event) error { e.Synced = true; return nil })
	})
	localUpdate(t, db, func(tx *LocalTx) error {
		if e, _, err := tx.Event(testRecord, testEventID); err != nil || !e.Synced {
			t.Errorf("Event after the change = %+v, %v; want synced", e, err)
		}
		return nil
	})
}

func TestEvents(t *testing.T) {
	localUpdate(t, recordDB(t), func(tx *LocalTx) error {
		synced := testEvent
		synced.Synced = true
		if err := tx.AddEvent(testRecord, ids.EventID{0xed}, synced); err != nil {
			return err
		}
		want := []ids.EventID{{0xed}, testEventID}
		if got, err := tx.Events(testRecord); err != nil || !slices.Equal(got, want) {
			t.Errorf("Events = %v, %v; want %v", got, err, want)
		}
		if got, err := tx.Events("lab.10.77.0.99"); err != nil || got != nil {
			t.Errorf("Events of no record = %v, %v", got, err)
		}
		return nil
	})
}

// AddEpoch writes the epoch and its claimepochs key in one transaction,
// and the gen counts both; an epoch that is refused leaves no key, and
// ChangeEpoch cannot move an epoch away from its key's claim.
func TestAddEpochIndexesClaim(t *testing.T) {
	db := recordDB(t)
	index := bs("rec", testRecord, "claimepochs")
	key := append(uidKey(t, testUID), testEpochID[:]...)
	localUpdate(t, db, func(tx *LocalTx) error {
		g, err := tx.Gen(testRecord)
		h, payload, oerr := Open(index, key, getValue(tx.tx, index, key))
		if g.Counts.ClaimEpochs != 1 || g.Counts.Epochs != 1 || oerr != nil || h.Kind != KindClaimEpoch || len(payload) != 0 {
			t.Errorf("after AddEpoch: counts %+v, key %x holds %+v, %q, %v; want one key of an empty claim epoch", g.Counts, key, h, payload, oerr)
		}
		return err
	})
	if err := Update(db, func(tx *LocalTx) error { return tx.AddEpoch(testRecord, testEpochID, testEpoch) }); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("AddEpoch of a stored epoch = %v, want an error that it exists", err)
	}
	bad := testEpoch
	bad.ClaimUID = "odd"
	if err := Update(db, func(tx *LocalTx) error { return tx.AddEpoch(testRecord, ids.EpochID{0xe9}, bad) }); err == nil || !strings.Contains(err.Error(), "not a lowercase UUID") {
		t.Errorf("AddEpoch for an odd UID = %v, want an error that it is no lowercase UUID", err)
	}
	moved := func(e *Epoch) error { e.ClaimUID = testBootID; return nil }
	if err := Update(db, func(tx *LocalTx) error { return tx.ChangeEpoch(testRecord, testEpochID, moved) }); err == nil || !strings.Contains(err.Error(), "changed to claim "+testBootID) {
		t.Errorf("ChangeEpoch to another claim = %v, want an error that the claim changed", err)
	}
	localUpdate(t, db, func(tx *LocalTx) error {
		if e, _, _ := tx.Epoch(testRecord, testEpochID); e.ClaimUID != testUID {
			t.Errorf("the epoch's claim after the refused change: %s, want %s", e.ClaimUID, testUID)
		}
		if n := keys(bucketAt(tx.tx, index)); n != 1 {
			t.Errorf("%d keys in claimepochs after two refused epochs, want 1", n)
		}
		return verifyCounts(tx.tx)
	})
}

func TestClaimEpochs(t *testing.T) {
	const other = "6d2e9a1c-0b3f-4c8d-9e7a-5f4b3c2d1e0f"
	localUpdate(t, recordDB(t), func(tx *LocalTx) error {
		if err := tx.AddEpoch(testRecord, ids.EpochID{0xe1}, Epoch{Block: testDevice, ClaimUID: other, BootID: testBootID}); err != nil {
			return err
		}
		if err := tx.AddEpoch(testRecord, ids.EpochID{0xe2}, testEpoch); err != nil {
			return err
		}
		for uid, want := range map[string][]ids.EpochID{testUID: {testEpochID, {0xe2}}, other: {{0xe1}}, testBootID: nil, "odd uid": nil, "": nil} {
			if got, err := tx.ClaimEpochs(testRecord, uid); err != nil || !slices.Equal(got, want) {
				t.Errorf("ClaimEpochs(%q) = %v, %v; want %v", uid, got, err, want)
			}
		}
		return nil
	})
}

// A claim's epochs are found while every epoch of the record, its own
// included, holds bytes that do not open: ClaimEpochs reads none of them.
// A key of the claim that does not open still fails its list, and only its.
func TestClaimEpochsReadsNoEpoch(t *testing.T) {
	const other = "6d2e9a1c-0b3f-4c8d-9e7a-5f4b3c2d1e0f"
	db, e1 := recordDB(t), ids.EpochID{0xe1}
	localUpdate(t, db, func(tx *LocalTx) error {
		return tx.AddEpoch(testRecord, e1, Epoch{Block: testDevice, ClaimUID: other, BootID: testBootID})
	})
	flip := func(bucket string, key []byte) {
		mustUpdate(t, db, func(tx *bolt.Tx) error {
			b := bucketAt(tx, bs("rec", testRecord, bucket))
			v := bytes.Clone(b.Get(key))
			v[len(v)-1] ^= 1
			return b.Put(key, v)
		})
	}
	claimEpochs := func(uid string) (got []ids.EpochID, err error) {
		t.Helper()
		localUpdate(t, db, func(tx *LocalTx) error { got, err = tx.ClaimEpochs(testRecord, uid); return nil })
		return got, err
	}
	flip("epochs", e1[:])
	if got, err := claimEpochs(testUID); err != nil || !slices.Equal(got, []ids.EpochID{testEpochID}) {
		t.Errorf("with another claim's epoch corrupt: ClaimEpochs(%s) = %v, %v; want %v", testUID, got, err, testEpochID)
	}
	flip("epochs", testEpochID[:])
	if got, err := claimEpochs(testUID); err != nil || !slices.Equal(got, []ids.EpochID{testEpochID}) {
		t.Errorf("with every epoch corrupt: ClaimEpochs(%s) = %v, %v; want %v", testUID, got, err, testEpochID)
	}
	flip("claimepochs", append(uidKey(t, other), e1[:]...))
	if got, err := claimEpochs(other); verdict(err) != Corrupt {
		t.Errorf("with its key corrupt: ClaimEpochs(%s) = %v, %v; want corrupt", other, got, err)
	}
	if got, err := claimEpochs(testUID); err != nil || !slices.Equal(got, []ids.EpochID{testEpochID}) {
		t.Errorf("with another claim's key corrupt: ClaimEpochs(%s) = %v, %v; want %v", testUID, got, err, testEpochID)
	}
}

// A transfer takes a record's claimepochs to the archive with it, and the
// record made after it has none of the old claims' epochs.
func TestClaimEpochsAfterTransfer(t *testing.T) {
	localUpdate(t, recordDB(t), func(tx *LocalTx) error {
		if err := errors.Join(tx.ArchiveRecord(testRecord), tx.CreateRecord(testRecord, Gen{Incarnation: 2})); err != nil {
			return err
		}
		if got, err := tx.ClaimEpochs(testRecord, testUID); err != nil || len(got) != 0 {
			t.Errorf("ClaimEpochs of the new record = %v, %v; want none", got, err)
		}
		archived := bs("archive", string(binary.BigEndian.AppendUint64(nil, 1)), testRecord, "claimepochs")
		key := append(uidKey(t, testUID), testEpochID[:]...)
		if _, _, err := Open(archived, key, getValue(tx.tx, archived, key)); err != nil {
			t.Errorf("the archived record's claimepochs key: %v", err)
		}
		return verifyCounts(tx.tx)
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

// Archived finds a record of the incarnation or of a later one, and no other
// record.
func TestArchived(t *testing.T) {
	db := recordDB(t) // testRecord is of incarnation 1
	const other = "lab.10.77.0.12"
	localUpdate(t, db, func(tx *LocalTx) error {
		err := errors.Join(tx.CreateRecord(other, Gen{Incarnation: 3}), tx.ArchiveRecord(other), tx.ArchiveRecord(testRecord))
		for inc, want := range map[uint64]bool{2: true, 3: true, 4: false} {
			if got := tx.Archived(other, inc); got != want {
				t.Errorf("incarnation %d: archived %t, want %t", inc, got, want)
			}
		}
		if tx.Archived(testRecord, 2) {
			t.Error("a later incarnation of another record counts")
		}
		return err
	})
}

// Each archived block gives its last epoch, and one that never had a relay
// gives none.
func TestArchivedEpochs(t *testing.T) {
	db := recordDB(t)
	want := map[ids.EpochID]Epoch{testEpochID: testEpoch, {0xe1}: testEpoch}
	localUpdate(t, db, func(tx *LocalTx) error {
		for set, epoch := range map[string]ids.EpochID{"2": {0xe1}, "3": {}} {
			b := testBlock
			b.Def, b.Epoch = slices.Clone(testDef), epoch
			b.Def[7] = "kamailioSetID=" + set
			if err := tx.AddBlock(testRecord, b); err != nil {
				return err
			}
		}
		return errors.Join(tx.AddEpoch(testRecord, ids.EpochID{0xe1}, testEpoch), tx.AddEpoch(testRecord, ids.EpochID{0xe2}, testEpoch),
			tx.ArchiveRecord(testRecord))
	})
	localUpdate(t, db, func(tx *LocalTx) error {
		got, err := tx.ArchivedEpochs(testRecord)
		if !maps.Equal(got, want) {
			t.Errorf("archived epochs %v, want %v", got, want)
		}
		return err
	})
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

// Archiving a record after a write to it in the same transaction frees all
// its pages: before v1.5.1, bbolt's DeleteBucket then skipped every second
// nested bucket, here epochs (etcd-io/bbolt#1305).
func TestArchiveAfterWriteFreesPages(t *testing.T) {
	db := recordDB(t)
	localUpdate(t, db, func(tx *LocalTx) error {
		for i := range 20 {
			if err := tx.AddEpoch(testRecord, ids.EpochID{0xe1, byte(i)}, testEpoch); err != nil {
				return err
			}
		}
		return nil
	})
	localUpdate(t, db, func(tx *LocalTx) error {
		g, err := tx.Gen(testRecord)
		if err != nil {
			return err
		}
		if err := tx.AppendWriteID(testRecord, writeID(g.NextSeq)); err != nil {
			return err
		}
		return tx.ArchiveRecord(testRecord)
	})
	if err := db.View(func(tx *bolt.Tx) error {
		for err := range tx.Check() {
			t.Error(err)
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
}

// BenchmarkClaimEpochs finds the one epoch of a claim in a record that
// holds an epoch of each of n claims.
func BenchmarkClaimEpochs(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			db := testDB(b)
			uid := func(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012x", i) }
			mustUpdate(b, db, func(tx *bolt.Tx) error {
				l := &LocalTx{tx}
				if err := errors.Join(putMeta(tx, testMeta), putRecord(l)); err != nil {
					return err
				}
				for i := range n {
					e := testEpoch
					e.ClaimUID = uid(i)
					if err := l.AddEpoch(testRecord, ids.EpochID(binary.BigEndian.AppendUint64(make([]byte, 8), uint64(i))), e); err != nil {
						return err
					}
				}
				return nil
			})
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				err := View(db, func(tx *LocalTx) error {
					got, err := tx.ClaimEpochs(testRecord, uid(n/2))
					if len(got) != 1 {
						b.Fatalf("ClaimEpochs = %v, %v; want one epoch", got, err)
					}
					return err
				})
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

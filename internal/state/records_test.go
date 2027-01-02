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
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

var testDef = strings.Split(strings.TrimSuffix(
	"dra-voip-block-v2\nrealm=lab\nlocalIP=10.77.0.11\nadvertisedIP=192.0.2.11\nmedia=udp:40000-40099\n"+
		"gateIngress=udp:10.77.0.11:5070\nrelayBackend=tcp:127.0.0.1:2223\nkamailioSetID=1\nauthority=dra\n", "\n"), "\n")

var testGen = Gen{Incarnation: 1, LocalGen: 3, AckedGen: 2, FirstSeq: 0, NextSeq: 0}

var testBlock = BlockRecord{
	Def: testDef, State: "Prepared", ClaimUID: testUID, PodUID: "5d0e8a1c-2b3f-4c6d-9e7f-8a9b0c1d2e3f",
	Epoch: ids.EpochID{0xe0}, CDIID: "dra.voip/endpoint=" + testUID,
	EndpointSHA256: strings.Repeat("ab", 32), CDISHA256: strings.Repeat("cd", 32),
	StateBootID: testBootID, StateBoottime: 123456789,
}

func testName() string { return endpoint.NameOf([]byte(strings.Join(testDef, "\n") + "\n")) }

// putRecord stores one record with one block.
func putRecord(tx *LocalTx) error {
	if err := tx.CreateRecord(testRecord, testGen); err != nil {
		return err
	}
	return tx.AddBlock(testRecord, testBlock)
}

func localUpdate(t *testing.T, db *bolt.DB, f func(*LocalTx) error) {
	t.Helper()
	if err := Update(db, f); err != nil {
		t.Fatal(err)
	}
}

func TestRecordAndBlock(t *testing.T) {
	db := testDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putCounts(tx, Counts{}) })
	localUpdate(t, db, putRecord)
	localUpdate(t, db, func(tx *LocalTx) error {
		g, err := tx.Gen(testRecord)
		if g.Counts.Blocks != 1 || g.LocalGen != 3 {
			t.Errorf("Gen = %+v", g)
		}
		b, ok, err2 := tx.Block(testRecord, testName())
		if !ok || b.ClaimUID != testUID || b.State != "Prepared" {
			t.Errorf("Block = %+v, %v, %v", b, ok, err2)
		}
		if err := tx.AddBlock(testRecord, testBlock); err == nil {
			t.Error("AddBlock added the same block twice")
		}
		return err
	})
	// The counts stay the store's own whatever a change sets.
	localUpdate(t, db, func(tx *LocalTx) error {
		return tx.ChangeGen(testRecord, func(g *Gen) error { g.Counts.Blocks = 99; return nil })
	})
	if err := db.View(verifyCounts); err != nil {
		t.Error(err)
	}
}

// An archived record is not live.
func TestRecords(t *testing.T) {
	db := testDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putCounts(tx, Counts{}) })
	var got []string
	localUpdate(t, db, func(tx *LocalTx) error {
		for _, r := range []string{"lab.10.77.0.13", "lab.10.77.0.12", testRecord} {
			if err := tx.CreateRecord(r, testGen); err != nil {
				return err
			}
		}
		err := tx.ArchiveRecord("lab.10.77.0.13")
		got = tx.Records()
		return err
	})
	if want := []string{testRecord, "lab.10.77.0.12"}; !slices.Equal(got, want) {
		t.Errorf("Records() = %q, want %q", got, want)
	}
}

func TestBlocksList(t *testing.T) {
	db := testDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putCounts(tx, Counts{}) })
	localUpdate(t, db, putRecord)
	if err := db.View(func(tx *bolt.Tx) error {
		got, err := (&LocalTx{tx}).Blocks("lab.10.77.0.12")
		if len(got) != 0 || err != nil {
			t.Errorf("no record: %v, %v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	localUpdate(t, db, func(tx *LocalTx) error {
		for _, set := range []string{"2", "3"} {
			b := testBlock
			b.Def = slices.Clone(testDef)
			b.Def[7] = "kamailioSetID=" + set
			if err := tx.AddBlock(testRecord, b); err != nil {
				return err
			}
		}
		return nil
	})
	var names []string
	if err := db.View(func(tx *bolt.Tx) error {
		got, err := (&LocalTx{tx}).Blocks(testRecord)
		for _, b := range got {
			names = append(names, b.Name)
			if b.Name != endpoint.NameOf(b.def()) || b.ClaimUID != testUID {
				t.Errorf("block %s: %+v", b.Name, b.BlockRecord)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(names) != 3 || !slices.IsSorted(names) || !slices.Contains(names, testName()) {
		t.Fatalf("Blocks = %q, want three names in order with %s", names, testName())
	}
	flipStored(t, db, bs("rec", testRecord, "blocks"), []byte(names[2]))
	if err := db.View(func(tx *bolt.Tx) error {
		got, err := (&LocalTx{tx}).Blocks(testRecord)
		if verdict(err) != Corrupt || got != nil {
			t.Errorf("with a corrupt block: %v, %v, want corrupt", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A block that goes bad after the start's verification fails Blocks with
// an error that names a cursor key, and the node formats that error after
// it closed the database, also when the error is wrapped or joined.
func TestReaderErrorAfterClose(t *testing.T) {
	path, _ := created(t)
	open := func() *bolt.DB {
		db, err := bolt.Open(path, 0o600, nil)
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := open()
	// Two blocks, so that bbolt gives the bucket a page of the map: it may
	// copy an inline bucket to the heap.
	localUpdate(t, db, func(tx *LocalTx) error {
		b := testBlock
		b.Def = slices.Clone(testDef)
		b.Def[7] = "kamailioSetID=2"
		return errors.Join(putRecord(tx), tx.AddBlock(testRecord, b))
	})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if r := Verify(t.Context(), path, testMeta.ProductUUID, 0); r.Verdict != 0 {
		t.Fatalf("Verify = %+v, want usable", r)
	}
	db = open()
	flipStored(t, db, bs("rec", testRecord, "blocks"), []byte(testName()))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	blocks := func(tx *LocalTx) error { _, err := tx.Blocks(testRecord); return err }
	key := strconv.Quote(testName())
	for _, tc := range []struct {
		name string
		run  func(*bolt.DB) error
		want string
	}{
		{"View", func(db *bolt.DB) error { return View(db, blocks) }, key},
		{"Update wrapped", func(db *bolt.DB) error {
			return Update(db, func(tx *LocalTx) error { return fmt.Errorf("read: %w", blocks(tx)) })
		}, "read: corrupt value at"},
		{"View joined", func(db *bolt.DB) error {
			return View(db, func(tx *LocalTx) error { return errors.Join(blocks(tx), &ValueError{Unreadable, nil, "other"}) })
		}, "\nunreadable: other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := open()
			err := tc.run(db)
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			ve, ok := errors.AsType[*ValueError](err)
			if !ok || ve.Verdict != Corrupt || !strings.Contains(ve.Error(), key) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error after Close = %v, want corrupt at block %s and %q", err, key, tc.want)
			}
		})
	}
}

// The nine lines values.golden holds for the test block's def rebuild the
// canonical bytes of the block, which parse back to the same block. The
// test block is the only Prepared one.
func TestBlockDefRoundTrip(t *testing.T) {
	want, err := endpoint.ParseBlock(endpoint.RawBlock{
		Realm: "lab", LocalIP: "10.77.0.11", AdvertisedIP: "192.0.2.11", MediaFirst: 40000, MediaLast: 40099,
		GateIngress:   endpoint.RawListener{Transport: "UDP", BindIP: "10.77.0.11", Port: 5070},
		RelayBackend:  endpoint.RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: 2223},
		KamailioSetID: 1, Authority: "dra",
	})
	if err != nil {
		t.Fatal(err)
	}
	golden, err := os.ReadFile(goldenFile)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for l := range strings.Lines(string(golden)) {
		if strings.HasPrefix(l, "block\t") && strings.Contains(l, `"state":"Prepared"`) {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("%s has %d block lines, want 1", goldenFile, len(lines))
	}
	var b BlockRecord
	if err := decodeJSON([]byte(strings.Split(lines[0], "\t")[4]), &b); err != nil {
		t.Fatal(err)
	}
	if got := b.def(); !bytes.Equal(got, endpoint.CanonicalBytes(want)) {
		t.Errorf("stored def rebuilds %q, want %q", got, endpoint.CanonicalBytes(want))
	}
	if got, err := endpoint.ParseCanonical(b.def()); err != nil || got != want {
		t.Errorf("ParseCanonical = %+v, %v; want %+v", got, err, want)
	}
}

// A block whose def does not hash to its key is corrupt.
func TestBlockNameMustMatchDef(t *testing.T) {
	path := bs("rec", testRecord, "blocks")
	other := strings.Replace(testName(), testName()[3:9], "000000", 1)
	v, err := sealJSON(path, []byte(other), KindBlock, testBlock)
	if err != nil {
		t.Fatal(err)
	}
	if err := openJSON(path, []byte(other), v, KindBlock, new(BlockRecord)); verdict(err) != Corrupt {
		t.Errorf("openJSON = %v, want corrupt", err)
	}
}

func TestBlockFields(t *testing.T) {
	for name, change := range map[string]func(*BlockRecord){
		"state":        func(b *BlockRecord) { b.State = "Ready" },
		"odd claim":    func(b *BlockRecord) { b.ClaimUID = strings.ToUpper(testUID) },
		"pod":          func(b *BlockRecord) { b.PodUID = "x" },
		"retired from": func(b *BlockRecord) { b.State, b.RetiredFrom = "Retired", "Ready" },
		"from, live":   func(b *BlockRecord) { b.RetiredFrom = "Cooling" },
		"from, other":  func(b *BlockRecord) { b.RetiredFrom = "nonsense" },
		"sha256":       func(b *BlockRecord) { b.CDISHA256 = strings.Repeat("AB", 32) },
		"boot_id":      func(b *BlockRecord) { b.StateBootID = "" },
		"def lines":    func(b *BlockRecord) { b.Def = b.Def[1:] },
		"def short":    func(b *BlockRecord) { b.Def = b.Def[:8] },
		"def schema":   func(b *BlockRecord) { b.Def = append([]string{"dra-voip-block-v1"}, b.Def[1:]...) },
	} {
		b := testBlock
		b.Def = append([]string(nil), testDef...)
		change(&b)
		if err := b.checkFields(); err == nil {
			t.Errorf("%s: %+v passed", name, b)
		}
	}
	for _, g := range []Gen{{Incarnation: 0}, {Incarnation: 1, LocalGen: 1, AckedGen: 2}, {Incarnation: 1, FirstSeq: 2, NextSeq: 1}} {
		if err := g.checkFields(); err == nil {
			t.Errorf("gen %+v passed", g)
		}
	}
	checkZeroRoundTrip(t, Gen{})
	checkZeroRoundTrip(t, BlockRecord{})
}

// A second transaction cannot run between the read and the write of a
// change: it waits, then works on what the first one wrote.
func TestChangeReadsAndWritesInOneTransaction(t *testing.T) {
	db := testDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putCounts(tx, Counts{}) })
	localUpdate(t, db, putRecord)
	second := make(chan error, 1)
	localUpdate(t, db, func(tx *LocalTx) error {
		return tx.ChangeBlock(testRecord, testName(), func(b *BlockRecord) error {
			go func() {
				second <- Update(db, func(tx *LocalTx) error {
					return tx.ChangeGen(testRecord, func(g *Gen) error { g.LocalGen++; return nil })
				})
			}()
			select {
			case err := <-second:
				t.Errorf("a second transaction ran inside the first: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			b.State = "Starting"
			return nil
		})
	})
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if err := db.View(func(tx *bolt.Tx) error {
		l := &LocalTx{tx}
		g, err := l.Gen(testRecord)
		b, _, err2 := l.Block(testRecord, testName())
		if g.LocalGen != 4 || b.State != "Starting" {
			t.Errorf("gen %d, state %s: a write was lost", g.LocalGen, b.State)
		}
		if err == nil {
			err = err2
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// One block less or more than the record's gen counts is corrupt, and so
// is a record name that is not <realm>.<localIP>.
func TestRecordCounts(t *testing.T) {
	for _, more := range []bool{false, true} {
		db := testDB(t)
		mustUpdate(t, db, func(tx *bolt.Tx) error { return putCounts(tx, Counts{}) })
		localUpdate(t, db, putRecord)
		mustUpdate(t, db, func(tx *bolt.Tx) error {
			b := bucketAt(tx, bs("rec", testRecord, "blocks"))
			k, v := b.Cursor().First()
			if !more {
				return b.Delete(k)
			}
			k2 := bytes.Clone(k)
			k2[len(k2)-1] ^= 1
			return b.Put(k2, reseal(bs("rec", testRecord, "blocks"), k2, v))
		})
		if err := db.View(verifyCounts); verdict(err) != Corrupt {
			t.Errorf("one more %v: %v, want corrupt", more, err)
		}
	}
	path := bs("rec", "lab.10.77.0.011")
	v := Seal(path, []byte("gen"), Header{KindGen, 1, JSON}, []byte("{}"))
	if _, _, err := Open(path, []byte("gen"), v); verdict(err) != Unreadable {
		t.Errorf("record name: %v, want unreadable", err)
	}
}

// The incarnation changes only while the record acked no generation and has
// no open intent, and nothing else of its gen does.
func TestSetIncarnation(t *testing.T) {
	db := recordDB(t)
	const r = "lab.10.77.0.12"
	localUpdate(t, db, func(tx *LocalTx) error {
		if err := tx.CreateRecord(r, Gen{Incarnation: 2, LocalGen: 3, FirstSeq: 4, NextSeq: 5}); err != nil {
			return err
		}
		if err := tx.SetIncarnation(r, 1); err != nil {
			return err
		}
		if g, err := tx.Gen(r); err != nil || g != (Gen{Incarnation: 1, LocalGen: 3, FirstSeq: 4, NextSeq: 5}) {
			t.Errorf("gen %+v, %v; want only incarnation 1 in it changed", g, err)
		}
		if err := tx.WriteIntent(r, testTxn, Intent{Kind: IntentInit, State: IntentSent}); err != nil {
			return err
		}
		if err := tx.SetIncarnation(r, 2); err == nil {
			t.Error("a record with an open intent changed its incarnation")
		}
		if err := errors.Join(tx.Abandon(r, testTxn, 1), tx.SetIncarnation(r, 2)); err != nil {
			t.Errorf("with its intent abandoned: %v", err)
		}
		const acked = "lab.10.77.0.13" // without an intent
		if err := tx.CreateRecord(acked, Gen{Incarnation: 1, LocalGen: 1, AckedGen: 1}); err != nil {
			return err
		}
		if err := tx.SetIncarnation(acked, 2); err == nil {
			t.Error("a record that acked a generation changed its incarnation")
		}
		return nil
	})
}

// A change cannot move what only the store moves: the incarnation, the
// writeID numbers and the counts of a record, the files of a grant.
func TestChangesKeepStoreFields(t *testing.T) {
	db := intentDB(t)
	localUpdate(t, db, func(tx *LocalTx) error {
		before, err := tx.Gen(testRecord)
		if err != nil {
			return err
		}
		if err := tx.ChangeGen(testRecord, func(g *Gen) error {
			g.Incarnation, g.FirstSeq, g.NextSeq, g.LocalGen = 9, 5, 99, 7
			return nil
		}); err != nil {
			return err
		}
		g, err := tx.Gen(testRecord)
		if g.Incarnation != before.Incarnation || g.FirstSeq != before.FirstSeq || g.NextSeq != before.NextSeq || g.LocalGen != 7 {
			t.Errorf("gen %+v after a change, from %+v", g, before)
		}
		if err != nil {
			return err
		}
		in, _, err := tx.Intent(testRecord, testTxn)
		if err != nil {
			return err
		}
		if err := tx.ChangeIntent(testRecord, testTxn, func(i *Intent) error {
			i.CDISHA256 = strings.Repeat("0", 64)
			return nil
		}); err != nil {
			return err
		}
		after, _, err := tx.Intent(testRecord, testTxn)
		if after.CDISHA256 != in.CDISHA256 || after.EndpointSHA256 != in.EndpointSHA256 {
			t.Errorf("a change moved the files of a grant: %s", after.CDISHA256)
		}
		return err
	})
}

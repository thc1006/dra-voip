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
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
)

var (
	testFiles = GrantFiles{
		Endpoint: []byte("{\"schemaVersion\":1}\n"),
		CDI:      []byte("{\"cdiVersion\":\"1.0.0\",\"kind\":\"dra.voip/endpoint\"}\n"),
	}
	grantTxn = ids.TxnID{0x9a}
	testCDI  = "dra.voip/endpoint=" + testUID
)

func hexSHA(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// grantIntent is a grant of the test block to testUID, files not set.
func grantIntent() Intent {
	in := testIntent
	in.Body.Block = testName()
	in.EndpointSHA256, in.CDISHA256 = "", ""
	return in
}

// filesDB has the test record, its block Available, and a grant intent
// with its files.
func filesDB(t *testing.T) *bolt.DB {
	t.Helper()
	db := testDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putCounts(tx, Counts{}) })
	localUpdate(t, db, func(tx *LocalTx) error {
		b := testBlock
		b.State, b.ClaimUID, b.PodUID, b.EndpointSHA256, b.CDISHA256, b.CDIID = "Available", "", "", "", "", ""
		if err := tx.CreateRecord(testRecord, testGen); err != nil {
			return err
		}
		if err := tx.AddBlock(testRecord, b); err != nil {
			return err
		}
		return tx.WriteGrantIntent(testRecord, grantTxn, grantIntent(), testFiles)
	})
	return db
}

func TestGrantFiles(t *testing.T) {
	db := filesDB(t)
	localUpdate(t, db, func(tx *LocalTx) error {
		in, _, err := tx.Intent(testRecord, grantTxn)
		if in.EndpointSHA256 != hexSHA(testFiles.Endpoint) || in.CDISHA256 != hexSHA(testFiles.CDI) {
			t.Errorf("the intent records %s and %s", in.EndpointSHA256, in.CDISHA256)
		}
		if err != nil {
			return err
		}
		got, err := tx.GrantFilesFor(testRecord, testUID, in.EndpointSHA256, in.CDISHA256)
		if !bytes.Equal(got.Endpoint, testFiles.Endpoint) || !bytes.Equal(got.CDI, testFiles.CDI) {
			t.Errorf("GrantFilesFor = %q, %v", got, err)
		}
		if err := tx.WriteGrantIntent(testRecord, ids.TxnID{0x9b}, grantIntent(), testFiles); err == nil {
			t.Error("a second grant intent wrote over stored files")
		}
		return tx.CommitGrantFiles(testRecord, grantTxn, testCDI, testFiles)
	})
	localUpdate(t, db, func(tx *LocalTx) error {
		b, _, err := tx.Block(testRecord, testName())
		if b.EndpointSHA256 != hexSHA(testFiles.Endpoint) || b.CDISHA256 != hexSHA(testFiles.CDI) || b.CDIID != testCDI {
			t.Errorf("block after commit: %+v", b)
		}
		if err != nil {
			return err
		}
		// After the commit the block is the reference.
		_, err = tx.GrantFilesFor(testRecord, testUID, b.EndpointSHA256, b.CDISHA256)
		return err
	})
	if err := db.View(verifyCounts); err != nil {
		t.Error(err)
	}
}

// Bytes that no longer have the recorded SHA-256 are neither committed
// nor written back, and the block keeps no SHA-256 of them.
func TestGrantFilesMismatch(t *testing.T) {
	db := filesDB(t)
	path := bs("rec", testRecord, "files")
	key := append(uidKey(t, testUID), FileCDI)
	other := []byte("{}\n")
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		return bucketAt(tx, path).Put(key, Seal(path, key, Header{KindFile, 1, Raw}, other))
	})
	err := Update(db, func(tx *LocalTx) error {
		return tx.CommitGrantFiles(testRecord, grantTxn, testCDI, testFiles)
	})
	if verdict(err) != Corrupt {
		t.Errorf("commit over changed bytes: %v, want corrupt", err)
	}
	if err := db.View(func(tx *bolt.Tx) error {
		b, _, err := (&LocalTx{tx}).Block(testRecord, testName())
		if b.CDISHA256 != "" || b.CDIID != "" {
			t.Errorf("the failed commit wrote %+v", b)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A write-back gets no bytes, changes nothing and warns.
	var warned bytes.Buffer
	defer func(l *slog.Logger, w io.Writer, flags int) {
		slog.SetDefault(l)
		log.SetOutput(w)
		log.SetFlags(flags)
	}(slog.Default(), log.Writer(), log.Flags())
	slog.SetDefault(slog.New(slog.NewTextHandler(&warned, nil)))
	before, _ := os.ReadFile(db.Path())
	var got GrantFiles
	err = Update(db, func(tx *LocalTx) error {
		in, _, err := tx.Intent(testRecord, grantTxn)
		if err != nil {
			return err
		}
		got, err = tx.GrantFilesFor(testRecord, testUID, in.EndpointSHA256, in.CDISHA256)
		return err
	})
	after, _ := os.ReadFile(db.Path())
	if verdict(err) != Corrupt || got.Endpoint != nil || got.CDI != nil || !bytes.Equal(before, after) {
		t.Errorf("write-back of changed bytes: %q, %v, database changed %t; want no bytes, corrupt, unchanged", got, err, !bytes.Equal(before, after))
	}
	if w := warned.String(); strings.Count(w, "level=WARN") != 1 || !strings.Contains(w, "claimUID="+testUID) {
		t.Errorf("warnings %q, want one for %s", w, testUID)
	}
	// One flipped byte of a stored file fails its crc32c.
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		v := bytes.Clone(getValue(tx, path, key))
		v[headerLen] ^= 1
		return bucketAt(tx, path).Put(key, v)
	})
	if err := db.View(func(tx *bolt.Tx) error {
		_, err := (&LocalTx{tx}).GrantFilesFor(testRecord, testUID, hexSHA(other), hexSHA(other))
		if verdict(err) != Corrupt {
			t.Errorf("a flipped byte: %v, want corrupt", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Stored files go only when the UID has no holder, no authorized epoch
// that has not ended, and no grant intent that was not abandoned.
func TestDeleteGrantFiles(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(tx *LocalTx) error
		gone bool
	}{
		{"open intent", func(tx *LocalTx) error { return nil }, false},
		{"none of the three", func(tx *LocalTx) error { return tx.Abandon(testRecord, grantTxn, 1) }, true},
		{"holder", func(tx *LocalTx) error {
			if err := tx.Abandon(testRecord, grantTxn, 1); err != nil {
				return err
			}
			return tx.ChangeBlock(testRecord, testName(), func(b *BlockRecord) error { b.State, b.ClaimUID = "Prepared", testUID; return nil })
		}, false},
		{"running epoch", func(tx *LocalTx) error {
			if err := tx.Abandon(testRecord, grantTxn, 1); err != nil {
				return err
			}
			return tx.AddEpoch(testRecord, testEpochID, testEpoch)
		}, false},
		{"ended epoch", func(tx *LocalTx) error {
			if err := tx.Abandon(testRecord, grantTxn, 1); err != nil {
				return err
			}
			e := testEpoch
			e.End = "Exited"
			return tx.AddEpoch(testRecord, testEpochID, e)
		}, true},
	} {
		db := filesDB(t)
		localUpdate(t, db, tc.set)
		localUpdate(t, db, func(tx *LocalTx) error {
			gone, err := tx.DeleteGrantFiles(testRecord, testUID)
			if gone != tc.gone {
				t.Errorf("%s: deleted %v", tc.name, gone)
			}
			return err
		})
		if err := db.View(func(tx *bolt.Tx) error {
			if n := keys(bucketAt(tx, bs("rec", testRecord, "files"))); (n == 0) != tc.gone {
				t.Errorf("%s: %d stored files left", tc.name, n)
			}
			return verifyCounts(tx)
		}); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// Files of a UID stay while what may hold them cannot be read.
func TestDeleteGrantFilesUnread(t *testing.T) {
	other := ids.EpochID{0xe1}
	for _, tc := range []struct {
		bucket string
		key    []byte
	}{
		{"blocks", []byte(testName())},
		{"epochs", other[:]},
		{"intents", grantTxn[:]},
		{"abandoned", grantTxn[:]},
	} {
		db := filesDB(t)
		localUpdate(t, db, func(tx *LocalTx) error {
			if err := tx.Abandon(testRecord, grantTxn, 1); err != nil {
				return err
			}
			e := testEpoch
			e.End = "Exited"
			return tx.AddEpoch(testRecord, other, e)
		})
		flipStored(t, db, bs("rec", testRecord, tc.bucket), tc.key)
		var gone bool
		err := Update(db, func(tx *LocalTx) (err error) { gone, err = tx.DeleteGrantFiles(testRecord, testUID); return err })
		if verdict(err) != Corrupt || gone {
			t.Errorf("%s not readable: deleted %t, %v; want corrupt", tc.bucket, gone, err)
		}
		if err := db.View(func(tx *bolt.Tx) error {
			if n := keys(bucketAt(tx, bs("rec", testRecord, "files"))); n != 2 {
				t.Errorf("%s not readable: %d stored files left, want 2", tc.bucket, n)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// The files read back from disk must be the stored ones too.
func TestCommitGrantFilesChecksReadBack(t *testing.T) {
	other := []byte("{}\n")
	for _, tc := range []struct {
		name     string
		readBack GrantFiles
	}{
		{"endpoint.json", GrantFiles{Endpoint: other, CDI: testFiles.CDI}},
		{"CDI spec", GrantFiles{Endpoint: testFiles.Endpoint, CDI: other}},
		{"both", GrantFiles{Endpoint: other, CDI: other}},
	} {
		db := filesDB(t)
		err := Update(db, func(tx *LocalTx) error {
			return tx.CommitGrantFiles(testRecord, grantTxn, testCDI, tc.readBack)
		})
		if err == nil {
			t.Errorf("%s read back differently: committed", tc.name)
		}
		if err := db.View(func(tx *bolt.Tx) error {
			b, _, err := (&LocalTx{tx}).Block(testRecord, testName())
			if b.CDISHA256 != "" {
				t.Errorf("%s: the refused commit wrote %+v", tc.name, b)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// A missing stored file says so instead of reading as a short value.
func TestGrantFilesMissing(t *testing.T) {
	db := filesDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		return bucketAt(tx, bs("rec", testRecord, "files")).Delete(append(uidKey(t, testUID), FileCDI))
	})
	err := Update(db, func(tx *LocalTx) error { return tx.CommitGrantFiles(testRecord, grantTxn, testCDI, testFiles) })
	if verdict(err) != Corrupt || !strings.Contains(err.Error(), "no stored file") {
		t.Errorf("commit without a stored file: %v", err)
	}
}

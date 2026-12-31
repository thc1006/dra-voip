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
	"encoding/binary"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/ids"
)

// A value that does not open is an error to whatever reads it, never a
// value that is not there.
func TestReadersReportCorruptValues(t *testing.T) {
	gen := binary.BigEndian.AppendUint64(nil, 5)
	attempt := binary.BigEndian.AppendUint32(testTxn[:], 1)
	rec := func(bucket string) [][]byte { return bs("rec", testRecord, bucket) }
	for _, tc := range []struct {
		name string
		path [][]byte
		key  []byte
		read func(*LocalTx) error
	}{
		{"Claim", bs("claims.granted"), uidKey(t, testUID), func(l *LocalTx) error { _, _, err := l.Claim(Granted, testUID); return err }},
		{"Gen", bs("rec", testRecord), genKey, func(l *LocalTx) error { _, err := l.Gen(testRecord); return err }},
		{"ChangeGen", bs("rec", testRecord), genKey, func(l *LocalTx) error {
			return l.ChangeGen(testRecord, func(g *Gen) error { *g = testGen; return nil })
		}},
		{"Block", rec("blocks"), []byte(testName()), func(l *LocalTx) error { _, _, err := l.Block(testRecord, testName()); return err }},
		{"ChangeBlock", rec("blocks"), []byte(testName()), func(l *LocalTx) error {
			return l.ChangeBlock(testRecord, testName(), func(b *BlockRecord) error { *b = testBlock; return nil })
		}},
		{"Epoch", rec("epochs"), testEpochID[:], func(l *LocalTx) error { _, _, err := l.Epoch(testRecord, testEpochID); return err }},
		{"ChangeEpoch", rec("epochs"), testEpochID[:], func(l *LocalTx) error {
			return l.ChangeEpoch(testRecord, testEpochID, func(e *Epoch) error { *e = testEpoch; return nil })
		}},
		{"Event", rec("events"), testEventID[:], func(l *LocalTx) error { _, _, err := l.Event(testRecord, testEventID); return err }},
		{"ChangeEvent", rec("events"), testEventID[:], func(l *LocalTx) error {
			return l.ChangeEvent(testRecord, testEventID, func(e *Event) error { *e = testEvent; return nil })
		}},
		{"Events", rec("events"), testEventID[:], func(l *LocalTx) error { _, err := l.Events(testRecord); return err }},
		{"Sync", rec("sync"), gen, func(l *LocalTx) error { _, _, err := l.Sync(testRecord, 5); return err }},
		{"Syncs", rec("sync"), gen, func(l *LocalTx) error { _, err := l.Syncs(testRecord); return err }},
		{"Intent", rec("intents"), testTxn[:], func(l *LocalTx) error { _, _, err := l.Intent(testRecord, testTxn); return err }},
		{"ChangeIntent", rec("intents"), testTxn[:], func(l *LocalTx) error {
			return l.ChangeIntent(testRecord, testTxn, func(in *Intent) error { *in = grantIntent(); return nil })
		}},
		{"AddAttempt", rec("intents"), testTxn[:], func(l *LocalTx) error { _, err := l.AddAttempt(testRecord, testTxn, ids.WriteID{3}); return err }},
		{"Attempts", rec("attempts"), attempt, func(l *LocalTx) error { _, err := l.Attempts(testRecord, testTxn); return err }},
	} {
		db := recordDB(t)
		localUpdate(t, db, func(l *LocalTx) error {
			_, err := l.AddClaim(Granted, testUID, ClaimEntry{Record: testRecord, Block: testDevice, Source: SourcePrepare})
			return err
		})
		flipStored(t, db, tc.path, tc.key)
		if err := Update(db, tc.read); verdict(err) != Corrupt {
			t.Errorf("%s of a flipped byte: %v, want corrupt", tc.name, err)
		}
	}
}

// A change is of a value that is there: it never adds one.
func TestChangeMissing(t *testing.T) {
	db := recordDB(t)
	const empty = "lab.10.77.0.12"
	localUpdate(t, db, func(l *LocalTx) error { return l.CreateRecord(empty, testGen) })
	for name, change := range map[string]func(*LocalTx) error{
		"block": func(l *LocalTx) error {
			return l.ChangeBlock(empty, testName(), func(b *BlockRecord) error { *b = testBlock; return nil })
		},
		"epoch": func(l *LocalTx) error {
			return l.ChangeEpoch(testRecord, ids.EpochID{1}, func(e *Epoch) error { *e = testEpoch; return nil })
		},
		"event": func(l *LocalTx) error {
			return l.ChangeEvent(testRecord, ids.EventID{1}, func(e *Event) error { *e = testEvent; return nil })
		},
		"intent": func(l *LocalTx) error {
			return l.ChangeIntent(testRecord, ids.TxnID{1}, func(in *Intent) error {
				*in = Intent{Kind: IntentRelax, State: IntentWritten, Body: IntentBody{Block: testName(), ToState: "Available"}}
				return nil
			})
		},
		"intent for an attempt": func(l *LocalTx) error {
			_, err := l.AddAttempt(testRecord, ids.TxnID{1}, ids.WriteID{3})
			return err
		},
	} {
		want := "no " + strings.Fields(name)[0] + " "
		if err := Update(db, change); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("change of a missing %s: %v, want %q", name, err, want)
		}
	}
	if err := db.View(verifyCounts); err != nil {
		t.Error(err)
	}
}

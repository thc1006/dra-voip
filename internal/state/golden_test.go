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
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"
)

var update = flag.Bool("update", false, "rewrite testdata/state/HEAD/values.golden")

const goldenFile = "testdata/state/HEAD/values.golden"

// goldenValue is one value of a fixed set whose bytes values.golden holds.
type goldenValue struct {
	name  string
	path  [][]byte
	key   []byte
	value []byte
}

// goldenValues is the fixed set: a stored file, and every value the
// scenario stores.
func goldenValues(t *testing.T) []goldenValue {
	files := bs("rec", "lab.10.77.0.11", "files")
	fileKey := append(uidKey(t, testUID), FileEndpoint)
	return append([]goldenValue{
		{"file", files, fileKey, Seal(files, fileKey, Header{KindFile, 1, Raw}, []byte("{\"schemaVersion\":1}\n"))},
	}, storedValues(t)...)
}

// scenario stores a fixed set of records. Each kind adds its own here.
func scenario(tx *bolt.Tx) error {
	if err := putMeta(tx, testMeta); err != nil {
		return err
	}
	if _, err := putMarker(tx, testMarker); err != nil {
		return err
	}
	if err := putHistory(tx); err != nil {
		return err
	}
	l := &LocalTx{tx}
	for _, f := range []func(*LocalTx) error{putRecord, putIntents, putHistoryOfRecord} {
		if err := f(l); err != nil {
			return err
		}
	}
	for s := range uint64(2) {
		if err := l.AppendWriteID(testRecord, writeID(s)); err != nil {
			return err
		}
	}
	if err := l.CreateRecord("lab.10.77.0.12", Gen{Incarnation: 2, LocalGen: 1}); err != nil {
		return err
	}
	return l.ArchiveRecord("lab.10.77.0.12")
}

var kindNames = map[Kind]string{
	KindSchema: "schema", KindProductUUID: "productUUID", KindMarker: "marker", KindCounts: "counts",
	KindBoot: "boot", KindGranted: "granted", KindRevoked: "revoked", KindRetired: "retired",
	KindDBID: "dbID", KindWriterMaxSchema: "writerMaxSchema", KindGen: "gen", KindBlock: "block",
	KindIntent: "intent", KindAbandoned: "abandoned", KindWID: "wid", KindEpoch: "epoch",
	KindEvent: "event", KindSync: "sync", KindFile: "file", KindAttempt: "attempt",
}

// storedValues runs the scenario on a new database and returns every
// value in it, in key order.
func storedValues(t *testing.T) []goldenValue {
	db := testDB(t)
	mustUpdate(t, db, scenario)
	var out []goldenValue
	var walk func(b *bolt.Bucket, path [][]byte) error
	walk = func(b *bolt.Bucket, path [][]byte) error {
		return b.ForEach(func(k, v []byte) error {
			if v == nil {
				return walk(b.Bucket(k), append(path[:len(path):len(path)], bytes.Clone(k)))
			}
			out = append(out, goldenValue{kindNames[Kind(v[3])], path, bytes.Clone(k), bytes.Clone(v)})
			return nil
		})
	}
	if err := db.View(func(tx *bolt.Tx) error {
		return tx.ForEach(func(name []byte, b *bolt.Bucket) error { return walk(b, [][]byte{bytes.Clone(name)}) })
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestValuesGolden pins the bytes the HEAD encoder writes. A change to the
// golden file is a format change: it needs a new schema and a migration.
func TestValuesGolden(t *testing.T) {
	var b strings.Builder
	b.WriteString("# name, path, key, header, payload (JSON as is, others in hex), crc32c\n")
	for _, v := range goldenValues(t) {
		h, payload, err := Open(v.path, v.key, v.value)
		if err != nil {
			t.Fatalf("%s: %v", v.name, err)
		}
		where := make([]string, len(v.path))
		for i, p := range v.path {
			where[i] = strconv.Quote(string(p))
		}
		shown := hex.EncodeToString(payload)
		if h.Encoding == JSON {
			shown = string(payload)
		}
		n := len(v.value)
		fmt.Fprintf(&b, "%s\t%s\t%x\t%x\t%s\t%x\n", v.name, strings.Join(where, "/"), v.key, v.value[:headerLen], shown, v.value[n-4:])
	}
	if *update {
		if err := os.WriteFile(goldenFile, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(goldenFile)
	if err != nil {
		t.Fatal(err)
	}
	if b.String() != string(want) {
		t.Errorf("the encoder writes\n%s\nbut %s holds\n%s", b.String(), goldenFile, want)
	}
}

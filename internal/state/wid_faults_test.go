//go:build dravoip_faults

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
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/fault"
)

// noFaults has no faults.json, so the points of this build stay quiet
// unless a test points fault.Dir elsewhere.
const noFaults = "/nonexistent/dravoip-state-test"

func init() { fault.Dir = noFaults }

func openAt(t *testing.T, path string) *bolt.DB {
	t.Helper()
	db, err := bolt.Open(path, 0o600, &bolt.Options{PageSize: 4096})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// widBytes returns the record's gen and wid values, in key order.
func widBytes(t *testing.T, db *bolt.DB) []byte {
	t.Helper()
	var out []byte
	if err := db.View(func(tx *bolt.Tx) error {
		out = append(out, getValue(tx, bs("rec", testRecord), genKey)...)
		return bucketAt(tx, bs("rec", testRecord, "wid")).ForEach(func(k, v []byte) error {
			out = append(append(out, k...), v...)
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// A node killed after a chunk is resealed, before the transaction
// commits, comes back with the history it had; appending again ends as a
// run that was never killed.
func TestWIDAfterChunkResealKill(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	db := openAt(t, path)
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putCounts(tx, Counts{}) })
	localUpdate(t, db, func(tx *LocalTx) error { return tx.CreateRecord(testRecord, Gen{Incarnation: 1}) })
	appendWriteIDs(t, db, testRecord, 0, 10)
	before := widBytes(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	fault.Dir = dir
	t.Cleanup(func() { fault.Dir = noFaults })
	faults := `[{"point":"wid/after-chunk-reseal","action":"kill","count":1}]`
	if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(faults), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestWIDKillChild$")
	cmd.Env = append(os.Environ(), "DRAVOIP_WID_CHILD="+dir)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("child was not killed: %v\n%s", err, out)
	}
	db = openAt(t, path)
	t.Cleanup(func() { _ = db.Close() })
	if !bytes.Equal(widBytes(t, db), before) {
		t.Error("the killed append left a trace")
	}
	appendWriteIDs(t, db, testRecord, 10, 11)

	whole := openAt(t, filepath.Join(t.TempDir(), "state.db"))
	t.Cleanup(func() { _ = whole.Close() })
	mustUpdate(t, whole, func(tx *bolt.Tx) error { return putCounts(tx, Counts{}) })
	localUpdate(t, whole, func(tx *LocalTx) error { return tx.CreateRecord(testRecord, Gen{Incarnation: 1}) })
	appendWriteIDs(t, whole, testRecord, 0, 11)
	if !bytes.Equal(widBytes(t, db), widBytes(t, whole)) {
		t.Error("the history after the kill differs from one never killed")
	}
}

func TestWIDKillChild(t *testing.T) {
	dir := os.Getenv("DRAVOIP_WID_CHILD")
	if dir == "" {
		t.Skip("run by TestWIDAfterChunkResealKill")
	}
	fault.Dir = dir
	db := openAt(t, filepath.Join(dir, "state.db"))
	appendWriteIDs(t, db, testRecord, 10, 11)
	t.Fatal("not killed at wid/after-chunk-reseal")
}

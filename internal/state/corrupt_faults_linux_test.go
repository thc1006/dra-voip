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
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/fault"
)

// A corruption path killed after any step leaves state.db there, as the
// old file or the new database, and the old file whole under one name.
// The recovery then finishes the path.
func TestArchiveDBKilled(t *testing.T) {
	for _, tc := range []struct {
		point          string
		oldAt, marksAt string // relative to the state directory
	}{
		{fault.CorruptAfterNewDB, DBName, NewDBName},
		{fault.CorruptAfterSwap, NewDBName, DBName},
		{fault.CorruptAfterArchiveRename, filepath.Join("archive", testBootID+"-1765065600000000007", DBName), DBName},
	} {
		path, _ := created(t)
		dir := filepath.Dir(path)
		old, _ := os.Stat(path)
		faults := `[{"point":"` + tc.point + `","action":"kill","count":1}]`
		if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(faults), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestArchiveDBChild$")
		cmd.Env = append(os.Environ(), "DRAVOIP_ARCHIVE_CHILD="+dir)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("%s: child was not killed: %v\n%s", tc.point, err, out)
		}
		if fi, err := os.Stat(filepath.Join(dir, tc.oldAt)); err != nil || !os.SameFile(fi, old) {
			t.Errorf("%s: %s is not the old file: %v", tc.point, tc.oldAt, err)
		}
		if mk := firstMarker(t, filepath.Join(dir, tc.marksAt)); mk.Inode != old.Sys().(*syscall.Stat_t).Ino {
			t.Errorf("%s: marker of %s %+v", tc.point, tc.marksAt, mk)
		}
		if _, r := Recover(context.Background(), dir, noMarker, testBootID, testNow); r.Verdict != 0 {
			t.Errorf("%s: Recover: %+v", tc.point, r)
		}
		archived(t, dir, old)
	}
}

func TestArchiveDBChild(t *testing.T) {
	dir := os.Getenv("DRAVOIP_ARCHIVE_CHILD")
	if dir == "" {
		t.Skip("run by TestArchiveDBKilled")
	}
	fault.Dir = dir
	_, err := ArchiveDB(dir, testMeta.ProductUUID, testBootID, "crc32c mismatch", testNow)
	t.Fatalf("not killed: %v", err)
}

// A first creation killed at either point is recovered to a first
// database with no marker: state.db.new is renamed when it was
// committed, or set aside for a new creation.
func TestCreateDBKilledRecovers(t *testing.T) {
	for _, point := range []string{fault.CreateAfterOpen, fault.CreateBeforeRename} {
		dir := t.TempDir()
		faults := `[{"point":"` + point + `","action":"kill","count":1}]`
		if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(faults), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestCreateDBChild$")
		cmd.Env = append(os.Environ(), "DRAVOIP_CREATE_CHILD="+dir)
		_ = cmd.Run()
		if _, r := Recover(context.Background(), dir, noMarker, testBootID, testNow); r.Verdict != 0 {
			t.Fatalf("%s: Recover: %+v", point, r)
		}
		if _, err := os.Lstat(filepath.Join(dir, DBName)); os.IsNotExist(err) {
			if err := CreateDB(dir, testMeta.ProductUUID); err != nil {
				t.Fatalf("%s: %v", point, err)
			}
		}
		db, err := OpenDB(filepath.Join(dir, DBName))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.View(func(tx *bolt.Tx) error {
			if n := keys(tx.Bucket([]byte("markers"))); n != 0 {
				t.Errorf("%s: %d markers", point, n)
			}
			return verifyCounts(tx)
		}); err != nil {
			t.Error(err)
		}
		_ = db.Close()
	}
}

// A failed commit of a new database, at the start or on the corruption
// path, is a *CommitError that tells whether it may have happened.
func TestNewDBCommitError(t *testing.T) {
	for _, c := range []struct {
		point   string
		unknown bool
	}{{fault.StoreCommitErrorBefore, false}, {fault.StoreCommitErrorAfter, true}} {
		for _, archive := range []bool{false, true} {
			dir := t.TempDir()
			if archive {
				path, _ := created(t)
				dir = filepath.Dir(path)
			}
			faults := `[{"point":"` + c.point + `","action":"error","count":1,"errno":5}]`
			if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(faults), 0o600); err != nil {
				t.Fatal(err)
			}
			fault.Dir = dir
			var err error
			if archive {
				_, err = ArchiveDB(dir, testMeta.ProductUUID, testBootID, "crc32c mismatch", testNow)
			} else {
				err = CreateDB(dir, testMeta.ProductUUID)
			}
			fault.Dir = noFaults
			if ce, ok := errors.AsType[*CommitError](err); !ok || ce.Unknown != c.unknown || !errors.Is(err, syscall.EIO) {
				t.Errorf("archive %t, %s: %v, want a commit error with unknown %t", archive, c.point, err, c.unknown)
			}
		}
	}
}

// An archive-unreadable whose new database's commit may have happened
// leaves the commit-error marker of that commit, as a start does.
func TestArchiveUnreadableCommitError(t *testing.T) {
	dir := stateDir(t)
	if err := os.Remove(filepath.Join(dir, NewDBName)); err != nil {
		t.Fatal(err)
	}
	faults := `[{"point":"` + fault.StoreCommitErrorAfter + `","action":"error","count":1,"errno":5}]`
	fault.Dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(faults), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "commit-error")
	_, err := ArchiveUnreadable(dir, marker, socketName(t, "node"), testMeta.ProductUUID, testBootID, testNow)
	fault.Dir = noFaults
	ce, ok := errors.AsType[*CommitError](err)
	if !ok || !ce.Unknown {
		t.Fatalf("ArchiveUnreadable: %v, want a commit of unknown outcome", err)
	}
	if txid, err := commitMarker(marker, testBootID); txid != ce.TxID || err != nil {
		t.Errorf("marker of transaction %d, %v; want %d", txid, err, ce.TxID)
	}
}

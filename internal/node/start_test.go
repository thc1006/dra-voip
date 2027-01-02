//go:build linux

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

package node

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

const testMachine = "6a2f41a3-c54c-4ce8-b2d2-0324e1c32e22"

// noRun is a run directory that is never there.
const noRun = "/nonexistent/dravoip-node-test"

// testSocket is an abstract socket name of this test in this process only.
func testSocket(t *testing.T) string {
	return fmt.Sprintf("@dra-voip-node-test-%d-%s", os.Getpid(), t.Name())
}

// acquireAs takes the lock under the abstract socket name, or fails.
func acquireAs(name string) func(string) (*state.Lock, error) {
	return func(path string) (*state.Lock, error) { return state.AcquireLock(name, path) }
}

// TestMain serves `state`, as dra-voip-node does: openState verifies
// state.db in a child process of this binary.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "state" {
		os.Exit(state.Command(os.Args[2:], os.Stdout, os.Stderr))
	}
	// t.TempDir makes directories of mode 0755, on tmpfs in the gates;
	// TestOpenStateChecksDir runs the real check.
	checkStateDir = func(string) error { return nil }
	procRoot = noProcs
	os.Exit(m.Run())
}

// A state directory that differs from its baseline stops the start
// before state.db is verified or made.
func TestOpenStateChecksDir(t *testing.T) {
	setVar(t, &checkStateDir, state.CheckStateDir)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := openState(t.Context(), dir, noRun, acquireAs(testSocket(t)), testMachine, testUID); err == nil || !strings.Contains(err.Error(), "drwxr-xr-x") {
		t.Errorf("open of a state directory with mode 0755: %v, want it refused", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, state.DBName)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a refused start made %s: %v", state.DBName, err)
	}
}

func TestOpenStateFirstStart(t *testing.T) {
	dir := t.TempDir()
	lock, db, _, err := openState(t.Context(), dir, noRun, acquireAs(testSocket(t)), testMachine, testUID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := openState(t.Context(), dir, noRun, acquireAs(testSocket(t)+"-2"), testMachine, testUID); err == nil || !strings.Contains(err.Error(), "flock") {
		t.Errorf("second open while the first holds the lock file: %v, want the flock refused", err)
	}
	if _, _, _, err := openState(t.Context(), t.TempDir(), noRun, acquireAs(testSocket(t)), testMachine, testUID); err == nil || !strings.Contains(err.Error(), "network namespace") {
		t.Errorf("second open while the first holds the socket: %v, want the socket refused", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	// A later start opens the same database: CreateDB would refuse it.
	lock, db, _, err = openState(t.Context(), dir, noRun, acquireAs(testSocket(t)), testMachine, testUID)
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	if p := archived(t, db); p != "" {
		t.Errorf("second start: marker of an archive %s", p)
	}
	_ = db.Close()
	_ = lock.Close()
}

// archived is the archived file db's marker names, "" without one.
func archived(t *testing.T, db *bolt.DB) string {
	t.Helper()
	var mk state.Marker
	if err := state.View(db, func(tx *state.LocalTx) (err error) { mk, _, err = tx.Marker(); return err }); err != nil {
		t.Fatal(err)
	}
	return mk.Path
}

// A state.db.new left by a crash is set aside, and a corrupt state.db is
// archived with its SHA-256; a new state.db opens in its place.
func TestOpenStateArchivesCorrupt(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{state.NewDBName, state.DBName} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lock, db, _, err := openState(t.Context(), dir, noRun, acquireAs(testSocket(t)), testMachine, testUID)
	if err != nil {
		t.Fatal(err)
	}
	p := archived(t, db)
	_ = db.Close()
	_ = lock.Close()
	if b, err := os.ReadFile(p); string(b) != "x" {
		t.Errorf("archived %s: %q, %v; want the corrupt file", state.DBName, b, err)
	}
	left, _ := filepath.Glob(filepath.Join(dir, "archive", "*", state.NewDBName))
	if _, err := os.Lstat(filepath.Join(dir, state.NewDBName)); len(left) != 1 || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s set aside as %q; in place: %v", state.NewDBName, left, err)
	}
}

// A page of state.db overwritten, as D07 does, is found before any read:
// the file is archived, and the node does not panic in bbolt.
func TestOpenStateArchivesOverwrittenPage(t *testing.T) {
	dir := t.TempDir()
	lock, db, _, err := openState(t.Context(), dir, noRun, acquireAs(testSocket(t)), testMachine, testUID)
	if err != nil {
		t.Fatal(err)
	}
	err = state.Update(db, func(tx *state.LocalTx) error {
		return tx.CreateRecord(testRecord, state.Gen{Incarnation: 1, FirstSeq: 1, NextSeq: 1})
	})
	_ = db.Close()
	_ = lock.Close()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, state.DBName)
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt(bytes.Repeat([]byte{0xff}, 4096), 3*4096)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	corrupt, _ := os.ReadFile(path)
	lock, db, _, err = openState(t.Context(), dir, noRun, acquireAs(testSocket(t)), testMachine, testUID)
	if err != nil {
		t.Fatal(err)
	}
	p := archived(t, db)
	_ = db.Close()
	_ = lock.Close()
	if b, _ := os.ReadFile(p); p == "" || !bytes.Equal(b, corrupt) {
		t.Errorf("archive %q holds %d bytes, want the %d of the corrupt file", p, len(b), len(corrupt))
	}
}

// A corrupt verdict stands only when a second verification, after the
// disk and the page cache are compared, finds the file corrupt too.
// Whatever the first finds, one the second clears counts as an excluded
// mismatch of this boot, and the start goes on; a second that does not
// complete refuses the start.
func TestVerifyCorroboratesCorrupt(t *testing.T) {
	run := t.TempDir()
	hostHealth := filepath.Join(run, "host-health")
	setVar(t, &verifyAgain, func(context.Context, string, string, uint64) state.Report { return state.Report{} })
	for i, tc := range []struct {
		first []byte // state.db, which the first verification finds corrupt
		count string // of host-health after the start
	}{
		{[]byte("x"), "1"},
		{nil, "2"}, // a page overwritten as D07 does
	} {
		dir := t.TempDir()
		if err := state.CreateDB(dir, testMachine); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, state.DBName)
		db, err := state.OpenDB(path)
		if err != nil {
			t.Fatal(err)
		}
		err = state.Update(db, func(tx *state.LocalTx) error {
			return tx.CreateRecord(testRecord, state.Gen{Incarnation: 1, FirstSeq: 1, NextSeq: 1})
		})
		if err = errors.Join(err, db.Close()); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(path)
		if tc.first != nil {
			b = tc.first
		} else {
			copy(b[3*4096:], bytes.Repeat([]byte{0xff}, 4096))
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		v, err := verify(t.Context(), dir, run, testMachine, testUID)
		if want := []string{"second verification"}; !slices.Equal(v.excluded, want) {
			t.Errorf("case %d: excluded by %q, want %q", i, v.excluded, want)
		}
		line, _ := os.ReadFile(hostHealth)
		count := ""
		if f := strings.Fields(string(line)); len(f) > 2 {
			count = f[2]
		}
		if _, aerr := os.Lstat(filepath.Join(dir, "archive")); err != nil || aerr == nil || count != tc.count {
			t.Errorf("case %d: %v, archive %v, host-health %q; want a start, nothing archived, count %s", i, err, aerr, line, tc.count)
		}
	}

	// A start whose page cache holds other bytes than the disk, as
	// VerifyAgain finds, is refused, and nothing is archived or counted.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, state.DBName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	verifyAgain = func(context.Context, string, string, uint64) state.Report {
		return state.Report{Verdict: state.Incomplete, Evidence: "the page at 0 differs on disk from the page cache"}
	}
	before, _ := os.ReadFile(hostHealth)
	_, _, _, err := openState(t.Context(), dir, run, acquireAs(testSocket(t)), testMachine, testUID)
	after, _ := os.ReadFile(hostHealth)
	if _, aerr := os.Lstat(filepath.Join(dir, "archive")); err == nil || !strings.Contains(err.Error(), "differs") || aerr == nil || !bytes.Equal(before, after) {
		t.Errorf("a page cache that differs from the disk: %v, archive %v, host-health %q then %q; want refused, nothing archived or counted", err, aerr, before, after)
	}
}

// A corrupt verdict after an excluded mismatch does not archive state.db:
// the start is refused.
func TestVerifyCorruptAfterExcluded(t *testing.T) {
	setVar(t, &verifyDB, func(context.Context, string, string, uint64) state.Report {
		return state.Report{Verdict: state.Incomplete, Evidence: "crc32c mismatch", Excluded: "cpu"}
	})
	setVar(t, &verifyAgain, func(context.Context, string, string, uint64) state.Report {
		return state.Report{Verdict: state.Corrupt, Evidence: "page 3"}
	})
	dir := t.TempDir()
	if err := state.CreateDB(dir, testMachine); err != nil {
		t.Fatal(err)
	}
	_, err := verify(t.Context(), dir, noRun, testMachine, testUID)
	re, ok := errors.AsType[*state.RefusalError](err)
	if !ok || re.Report.Verdict != state.Incomplete || !strings.Contains(re.Report.Evidence, "after a mismatch excluded") {
		t.Errorf("verify: %v, want it refused as incomplete", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "archive")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("archive: %v, want none", err)
	}
}

// A state.db.new that the recovery cannot judge refuses the start, and no
// state.db is made beside it.
func TestVerifyRecoveryRefused(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, state.NewDBName), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := verify(t.Context(), dir, noRun, testMachine, testUID)
	if re, ok := errors.AsType[*state.RefusalError](err); !ok || filepath.Base(re.Path) != state.NewDBName {
		t.Errorf("verify: %v, want %s refused", err, state.NewDBName)
	}
	if _, err := os.Lstat(filepath.Join(dir, state.DBName)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s: %v, want none", state.DBName, err)
	}
}

// A state.db whose newest meta page is not valid may have lost its last
// commit, which no generation mirror recorded: row 13 (design L405). The
// block is Quarantined, with no conflict. A note in the run directory
// keeps it for a restart before the record is reached, after a commit
// wrote over that meta page. When this boot's commit-error marker names
// the transaction of the page, the commit did not happen, and the start
// goes on as row 12.
func TestRunLostCommitIsRow13(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"lost", "restarted before row 13", "marked"} {
		tn := newTestNode(t)
		tn.api.eo = testEO()
		tn.api.put(v1alpha1.EndpointOwnershipStatus{})
		dir := t.TempDir()
		r := startRunIn(t, tn, dir)
		r.devices(t, 1)
		if err := r.stop(); err != nil {
			t.Fatal(err)
		}
		run := filepath.Join(dir, "run")
		if err := os.RemoveAll(run); err != nil {
			t.Fatal(err)
		}
		txid := loseLastCommit(t, dir)
		switch tc {
		case "restarted before row 13":
			// After a reboot, with the API not back yet, the start
			// commits the boot's nonce, which writes over the bad meta
			// page, then stops before it reaches the record.
			tn.BootID = "8d1c4f2e-7a3b-4c5d-9e6f-0a1b2c3d4e5f"
			tn.api.mu.Lock()
			tn.api.listErrs = 1 << 30
			tn.api.mu.Unlock()
			r = startRunIn(t, tn, dir)
			for listed := false; !listed; time.Sleep(10 * time.Millisecond) {
				tn.api.mu.Lock()
				listed = tn.api.listErrs < 1<<30
				tn.api.mu.Unlock()
			}
			if err := r.stop(); err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			tn.api.mu.Lock()
			tn.api.listErrs = 0
			tn.api.mu.Unlock()
		case "marked":
			ce := &state.CommitError{TxID: txid, Unknown: true}
			err := errors.Join(os.Mkdir(run, 0o700), state.NoteCommitError(filepath.Join(run, filepath.Base(state.CommitErrorPath)), testUID, ce, time.Now()))
			if err != nil {
				t.Fatal(err)
			}
		}
		r = startRunIn(t, tn, dir)
		if tc != "marked" {
			r.tainted(t)
		} else if taints := r.devices(t, 1)[0].Taints; len(taints) != 0 {
			t.Errorf("a commit the marker says did not happen: taints %+v, want none", taints)
		}
		tn.api.mu.Lock()
		if c := tn.api.eo.Status.Conflicts; len(c) != 0 {
			t.Errorf("%s: conflicts %+v, want none", tc, c)
		}
		tn.api.mu.Unlock()
		if err := r.stop(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(run, filepath.Base(state.LostCommitPath))); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the note of a lost commit after row 13: %v, want it removed", tc, err)
		}
	}
}

// loseLastCommit commits to the state.db in dir a boot that no record
// shows, so that the reconcile table cannot see it lost, then breaks the
// checksum of the meta page it wrote. It returns that commit's txid.
func loseLastCommit(t *testing.T, dir string) uint64 {
	t.Helper()
	path := filepath.Join(dir, state.DBName)
	db, err := state.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	err = state.Update(db, func(tx *state.LocalTx) error {
		return tx.AddBoot("0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", state.Boot{Nonce: ids.Nonce{7}})
	})
	if err = errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The checksum of the meta page with the larger txid.
	newest := 0
	if binary.LittleEndian.Uint64(b[4096+64:]) > binary.LittleEndian.Uint64(b[64:]) {
		newest = 4096
	}
	b[newest+72] ^= 1
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return binary.LittleEndian.Uint64(b[newest+64:])
}

// A commit-error marker names a transaction of the file the corruption
// path archives: it goes before the new database takes its place, so
// that no later start reads it against that database.
func TestVerifyArchiveDropsCommitMarker(t *testing.T) {
	dir := t.TempDir()
	if err := state.CreateDB(dir, testMachine); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, state.DBName)
	db, err := state.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	err = state.Update(db, func(tx *state.LocalTx) error {
		return tx.CreateRecord(testRecord, state.Gen{Incarnation: 1, FirstSeq: 1, NextSeq: 1})
	})
	if err = errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	// A page overwritten as D07 does, and a marker of a commit before it.
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt(bytes.Repeat([]byte{0xff}, 4096), 3*4096)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "commit-error")
	if err := state.NoteCommitError(marker, testUID, &state.CommitError{TxID: 1, Unknown: true}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := verify(t.Context(), dir, filepath.Dir(marker), testMachine, testUID); err != nil {
		t.Fatal(err)
	}
	arch, _ := filepath.Glob(filepath.Join(dir, "archive", "*", state.DBName))
	if _, err := os.Lstat(marker); len(arch) != 1 || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("archived %q, marker %v; want one archive and no marker", arch, err)
	}
}

// A state.db of another machine stops the start and is left as it is.
// The error, which goes to the termination message, gives the way out.
func TestOpenStateRefusesForeign(t *testing.T) {
	dir := t.TempDir()
	if err := state.CreateDB(dir, testUID); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, state.DBName))
	_, _, _, err := openState(t.Context(), dir, noRun, acquireAs(testSocket(t)), testMachine, testUID)
	if err == nil || !strings.Contains(err.Error(), "foreign") || !strings.Contains(err.Error(), "state archive-unreadable") {
		t.Fatalf("open of another machine's state.db: %v, want it refused as foreign with the way out", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, state.DBName))
	if _, aerr := os.Lstat(filepath.Join(dir, "archive")); !bytes.Equal(before, after) || aerr == nil {
		t.Error("a refused start changed the state directory")
	}
}

// A commit marker the start cannot read stops it before verification,
// and stays; a start that goes on removes the marker it settled.
func TestOpenStateSettlesMarker(t *testing.T) {
	dir := t.TempDir()
	if err := state.CreateDB(dir, testMachine); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "commit-error")
	if err := os.WriteFile(marker, []byte("v1 "+testUID+" 1 x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, _, err := openState(t.Context(), dir, filepath.Dir(marker), acquireAs(testSocket(t)), testMachine, testUID)
	if _, serr := os.Stat(marker); err == nil || !strings.Contains(err.Error(), "incomplete") || serr != nil {
		t.Fatalf("start with an unreadable marker: %v, marker %v; want incomplete and the marker kept", err, serr)
	}
	if err := state.NoteCommitError(marker, testUID, &state.CommitError{TxID: 1}, time.Now()); err != nil {
		t.Fatal(err)
	}
	lock, db, _, err := openState(t.Context(), dir, filepath.Dir(marker), acquireAs(testSocket(t)), testMachine, testUID)
	if err != nil {
		t.Fatal(err)
	}
	_ = errors.Join(db.Close(), lock.Close())
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("marker after a start: %v, want it removed", err)
	}
}

// A mismatch the verification child excluded, which a second
// verification clears, is a Warning Event with its cause; the boot's
// second one also asks for the host to be checked. A start whose second
// verification excludes a mismatch too is refused, with an Event for
// each, and counts none.
func TestRunExcludedMismatchEvents(t *testing.T) {
	setVar(t, &verifyDB, func(context.Context, string, string, uint64) state.Report {
		return state.Report{Verdict: state.Incomplete, Evidence: "crc32c mismatch", Excluded: "cpu"}
	})
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	if err := state.CreateDB(dir, testMachine); err != nil {
		t.Fatal(err)
	}
	for start, c := range []struct {
		second   state.Report
		excluded string // the causes the Events name
		suspect  int
	}{
		{state.Report{}, "cpu", 0},
		{state.Report{Verdict: state.Incomplete, Excluded: "page cache"}, "cpu page cache", 0},
		{state.Report{}, "cpu", 1},
	} {
		setVar(t, &verifyAgain, func(context.Context, string, string, uint64) state.Report { return c.second })
		r := startRunIn(t, tn, dir)
		if c.second.Verdict != 0 {
			if _, ok := errors.AsType[*state.RefusalError](<-r.done); !ok {
				t.Fatalf("start %d: Run went on, want it refused", start)
			}
			r.done <- nil
		} else {
			r.devices(t, 1)
			if err := r.stop(); err != nil {
				t.Fatalf("start %d: %v", start, err)
			}
		}
		var causes []string
		for _, msg := range nodeEvents(t, r.kube, "StateMismatchExcluded") {
			causes = append(causes, msg[strings.LastIndex(msg, "by ")+3:])
		}
		got := nodeEvents(t, r.kube, "StateHostIntegritySuspect")
		if strings.Join(causes, " ") != c.excluded || len(got) != c.suspect {
			t.Errorf("start %d: StateMismatchExcluded by %q, StateHostIntegritySuspect %q; want %q and %d", start, causes, got, c.excluded, c.suspect)
		}
	}
}

// A refused start ends Run with the verdict and its way out, and says so
// in an Event.
func TestRunRefusesForeign(t *testing.T) {
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	if err := state.CreateDB(dir, testUID); err != nil {
		t.Fatal(err)
	}
	r := startRunIn(t, tn, dir)
	select {
	case err := <-r.done:
		r.done <- nil
		if re, ok := errors.AsType[*state.RefusalError](err); !ok || re.Report.Verdict != state.Foreign {
			t.Fatalf("Run = %v, want a refusal as foreign", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not end")
	}
	if got := nodeEvents(t, r.kube, "StateRefused"); len(got) != 1 || !strings.Contains(got[0], "state archive-unreadable") {
		t.Errorf("StateRefused Events %q, want one with the way out", got)
	}
}

// testEO is testRecord with testBlock, owned by testMachine, never written.
func testEO() v1alpha1.EndpointOwnership {
	var eo v1alpha1.EndpointOwnership
	eo.Name = testRecord
	eo.Spec = v1alpha1.EndpointOwnershipSpec{Realm: "lab", LocalIP: "10.77.0.11", IPFamily: "IPv4",
		Blocks: []v1alpha1.BlockEntry{{Name: testBlock, AdvertisedIP: "10.77.0.11", MediaFirst: 20000, MediaLast: 20255,
			GateIngress:   v1alpha1.ListenerSpec{Transport: "UDP", BindIP: "10.77.0.11", Port: 25001},
			RelayBackend:  v1alpha1.ListenerSpec{Transport: "TCP", BindIP: "127.0.0.1", Port: 26001},
			KamailioSetID: 1, Authority: "dra"}},
		Owners: []v1alpha1.Owner{{MachineUUID: testMachine, NodeName: "worker-a", Incarnation: 1}}}
	return eo
}

// newStartNode is a testNode on a state.db without its record, and an
// API server with testEO.
func newStartNode(t *testing.T) *testNode {
	tn := newTestNode(t)
	dir := t.TempDir()
	if err := state.CreateDB(dir, testMachine); err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenDB(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// The boot of the Reconciler's bootNonce, as Run stores it.
	err = state.Update(db, func(tx *state.LocalTx) error { return tx.AddBoot(testUID, state.Boot{Nonce: ids.Nonce{9}}) })
	if err != nil {
		t.Fatal(err)
	}
	tn.Ledger = &Ledger{DB: db, Record: testRecord, Now: time.Now, GrantFiles: tn.grantFiles, StartCheck: tn.recheckStart, Stop: func(error) {}}
	cfg := tn.Reconcile.Config
	cfg.Ledger = tn.Ledger
	tn.Reconcile = reconcile.New(cfg)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	return tn
}

func (tn *testNode) gen(t *testing.T) (state.Gen, error) {
	t.Helper()
	var g state.Gen
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) (err error) { g, err = tx.Gen(testRecord); return err })
	return g, err
}

// The scan of row 6 covers each port of an entry that does not parse,
// retired or not. A socket on one makes row 9, which kills the relay on the
// gateIngress. Without one, a retired entry does not hold back row 6.
func TestInitializeScansBadEntry(t *testing.T) {
	for _, c := range []struct {
		port string
		held sockdiag.Socket
		row  int
	}{
		{"gateIngress", sockdiag.Socket{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort("10.77.0.11:25001")}, 9},
		{"media", sockdiag.Socket{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort("10.77.0.11:20255")}, 9},
		{"relayBackend", sockdiag.Socket{Proto: sockdiag.TCP, Local: netip.MustParseAddrPort("127.0.0.1:26001")}, 9},
		{"no port", sockdiag.Socket{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort("10.77.0.11:25002")}, 6},
	} {
		for _, retired := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, retired %t", c.port, retired), func(t *testing.T) {
				tn := newStartNode(t)
				tn.api.eo.Spec.Blocks[0].AdvertisedIP, tn.api.eo.Spec.Blocks[0].Retired = badIP, retired
				relay := tn.relayOnGate(t)
				held := c.held
				held.Inode = tn.dumps[sockdiag.UDP].Sockets[0].Inode
				tn.setDumps(map[sockdiag.Proto]sockdiag.Dump{held.Proto: {Complete: true, Sockets: []sockdiag.Socket{held}}})
				err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy())
				if _, ok := errors.AsType[*endpoint.UndecidedError](err); ok == retired {
					t.Error(err)
				}
				st := tn.api.eo.Status
				if got := len(st.Conflicts); (got == 1) != (c.row == 9) {
					t.Errorf("%d conflicts on row %d", got, c.row)
				}
				if initialized := st.Generation == 1; initialized != (c.row == 6 && retired) {
					t.Errorf("row %d: initialized: %t", c.row, initialized)
				}
				if c.port == "gateIngress" {
					checkKilled(t, relay)
				}
			})
		}
	}
}

// The scan of row 6 covers a retired block too. With no socket on it the
// record is initialized without that block; a relay on it makes row 9,
// which kills the relay and isolates every block.
func TestInitializeScansRetiredBlock(t *testing.T) {
	for _, held := range []bool{false, true} {
		tn := newStartNode(t)
		eo, _ := grownEO(t, 20256)
		eo.Spec.Blocks[1].Retired = true
		tn.api.eo.Spec = eo.Spec
		var relay *exec.Cmd
		if held {
			var inode uint64
			relay, inode = heldSocket(t)
			tn.setDumps(map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25002", inode)})
			setVar(t, &podUIDs, func(int) ([]string, error) { return []string{"8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"}, nil })
		}
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
			t.Errorf("held %t: %v", held, err)
		}
		want, conflicts := "Available", 0
		if held {
			want, conflicts = "Quarantined", 1
			checkKilled(t, relay)
		}
		b, stored := tn.stored(t, eo.Spec.Blocks[1].Name)
		if got := tn.block(t).State; got != want || stored != held || held && b.State != want {
			t.Errorf("held %t: block %s, retired one stored %t as %q; want %s, %t", held, got, stored, b.State, want, held)
		}
		if got := len(tn.api.eo.Status.Conflicts); got != conflicts {
			t.Errorf("held %t: %d conflicts, want %d", held, got, conflicts)
		}
	}
}

func TestReconcileStartInitializesThenSyncs(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatalf("row 6: %v", err)
	}
	g, err := tn.gen(t)
	if err != nil || g.LocalGen != 1 || g.AckedGen != 1 || g.Incarnation != 1 {
		t.Fatalf("record after row 6: %+v, %v; want incarnation 1 at generation 1", g, err)
	}
	if b := tn.block(t); b.State != "Available" {
		t.Errorf("block %s is %s, want Available", testBlock, b.State)
	}
	st := tn.api.eo.Status
	if st.Generation != 1 || st.WriterIncarnation != 1 || st.BootNonce != (ids.Nonce{9}).String() {
		t.Errorf("external status %+v; want generation 1 written by incarnation 1 with this boot's nonce", st)
	}
	// The next start of the same boot finds the record in step: row 12.
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatalf("row 12: %v", err)
	}
	if g2, err := tn.gen(t); err != nil || g2.LocalGen != 1 || g2.AckedGen != 1 {
		t.Errorf("record after row 12: %+v, %v; want generation 1", g2, err)
	}
}

// A first initialization whose witness request fails is done on the next
// round: the generation the failed one took is not left unsynced.
func TestReconcileStartRetriesInit(t *testing.T) {
	tn := newStartNode(t)
	tn.api.statusErrs = 1
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("first round: %v, want a retry", err)
	}
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatalf("second round: %v", err)
	}
	if g, err := tn.gen(t); err != nil || g.LocalGen != 1 || g.AckedGen != 1 || tn.api.eo.Status.Generation != 1 {
		t.Errorf("record %+v, %v, external generation %d; want generation 1 on both sides", g, err, tn.api.eo.Status.Generation)
	}
}

// A first initialization whose CAS took effect without an answer is
// committed on the next round (row 5), also of a new boot.
func TestReconcileStartCompletesInit(t *testing.T) {
	for _, reboot := range []bool{false, true} {
		tn := newStartNode(t)
		tn.api.lostCAS = 1
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, reconcile.ErrUnknown) {
			t.Fatalf("reboot %v: first round: %v, want an unknown CAS outcome", reboot, err)
		}
		if reboot {
			tn.reboot(t)
		}
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
			t.Fatalf("reboot %v: second round: %v", reboot, err)
		}
		if g, err := tn.gen(t); err != nil || g.LocalGen != 1 || g.AckedGen != 1 || tn.api.eo.Status.Generation != 1 {
			t.Errorf("reboot %v: record %+v, %v, external generation %d; want generation 1 on both sides",
				reboot, g, err, tn.api.eo.Status.Generation)
		}
	}
}

// An initialization commits in one transaction with the tightenings of the
// Retired blocks, also once ctx has ended.
func TestCommitInit(t *testing.T) {
	for _, bad := range []bool{false, true} {
		tn := newStartNode(t)
		try := func() error { return tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()) }
		tn.api.getErrs = 1
		if err := try(); !errors.Is(err, reconcile.ErrRetry) {
			t.Fatalf("first try: %v, want ErrRetry", err)
		}
		if err := tn.Node.retire(t.Context(), testBlock, "Available", true); err != nil {
			t.Fatal(err)
		}
		tn.api.lostCAS = 1
		if err := try(); !errors.Is(err, reconcile.ErrUnknown) {
			t.Fatalf("second try: %v, want an unknown CAS outcome", err)
		}
		txn, err := ids.ParseTxnID(tn.record().Status.TxnID)
		if err == nil {
			_, err = tn.Reconcile.RetryCAS(t.Context(), txn)
		}
		if err != nil {
			t.Fatal(err)
		}
		acked := uint64(1)
		if bad {
			// The tightening cannot take the place of a value that does not open.
			tn.holdSync(t)
			tn.spoil(t, "sync", binary.BigEndian.AppendUint64(nil, 2))
			acked = 0
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := tn.commitInit(ctx, txn); (err != nil) != bad {
			t.Errorf("commitInit with a bad tightening %v: %v", bad, err)
		}
		if g, err := tn.gen(t); err != nil || g.AckedGen != acked || g.LocalGen != 1+acked {
			t.Errorf("a bad tightening %v: record %+v, %v; want ackedGen %d, localGen %d", bad, g, err, acked, 1+acked)
		}
	}
}

// An offer of a block in Cooling since an earlier boot is not completed.
func TestCompleteOfferOfEarlierBoot(t *testing.T) {
	tn := newTestNode(t)
	tn.cooling(t, 0)
	in := reconcile.Intent{TxnID: ids.TxnID{7}, Kind: reconcile.CoolingToAvailable, TargetGen: tn.localGen(t), State: reconcile.Confirmed,
		Attempts: []ids.WriteID{{8: 1}}, Body: reconcile.Body{Block: testBlock, ToState: "Available"}}
	if err := tn.Ledger.Update(func(tx reconcile.Tx) error { return tx.WriteIntent(in) }); err != nil {
		t.Fatal(err)
	}
	tn.api.eo.Status.TxnID, tn.api.eo.Status.WriteID = in.TxnID.String(), in.Attempts[0].String()
	tn.reboot(t)
	err := tn.complete(t.Context(), in)
	if re, ok := errors.AsType[*RowError](err); !ok || re.Row != 5 || tn.block(t).State != "Cooling" {
		t.Errorf("complete: %v, block %s; want row 5 refused, Cooling", err, tn.block(t).State)
	}
}

// A crash between an initialization's intent and its CAS leaves the
// intent open, unsent or sent without effect. Later rounds, also of a new
// boot, settle it and initialize the record.
func TestReconcileStartInitLeftOpen(t *testing.T) {
	for _, c := range []struct {
		st     reconcile.IntentState
		reboot bool
	}{{reconcile.Written, false}, {reconcile.Sent, false}, {reconcile.Written, true}, {reconcile.Sent, true}} {
		tn := newStartNode(t)
		// A first try whose witness request failed stores the record.
		tn.api.statusErrs = 1
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, reconcile.ErrRetry) {
			t.Fatalf("%+v: first try: %v, want a retry", c, err)
		}
		in := reconcile.Intent{TxnID: ids.TxnID{7}, Kind: reconcile.Init6, Init: true, TargetGen: 1, BaseRV: tn.api.eo.ResourceVersion, State: c.st}
		err := tn.Ledger.Update(func(tx reconcile.Tx) error {
			if err := tx.WriteIntent(in); err != nil || c.st != reconcile.Sent {
				return err
			}
			w, err := tx.NextWriteID()
			if err != nil {
				return err
			}
			return tx.AddAttempt(in.TxnID, w)
		})
		if err != nil {
			t.Fatal(err)
		}
		if c.reboot {
			tn.reboot(t)
		}
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, reconcile.ErrRetry) {
			t.Errorf("%+v: first round: %v, want a retry", c, err)
		}
		err = tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy())
		if g, gerr := tn.gen(t); err != nil || g.LocalGen != 1 || g.AckedGen != 1 || tn.api.eo.Status.Generation != 1 {
			t.Errorf("%+v: second round %v, record %+v, %v, external generation %d; want generation 1 on both sides",
				c, err, g, gerr, tn.api.eo.Status.Generation)
		}
	}
}

// Another machine's record (row 3) is refused with one conflict of this
// machine, also over two starts, and without a record stored.
func TestReconcileStartRefusesOtherMachine(t *testing.T) {
	tn := newStartNode(t)
	tn.api.eo.Spec.Owners[0].MachineUUID = testUID
	for range 2 {
		err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy())
		if row, ok := errors.AsType[*RowError](err); !ok || row.Row != 3 {
			t.Fatalf("reconcileStart: %v, want row 3 refused", err)
		}
	}
	if _, err := tn.gen(t); err == nil {
		t.Error("a refused row stored the record")
	}
	got := tn.api.eo.Status.Conflicts
	want := v1alpha1.Conflict{NodeName: "worker-a", MachineUUID: testMachine, BootNonce: (ids.Nonce{9}).String(), Reason: "ForeignMachine"}
	if len(got) == 1 {
		got[0].At = ""
	}
	if len(got) != 1 || got[0] != want {
		t.Errorf("conflicts %+v, want %+v", got, want)
	}
}

// A record this machine served and that another machine now owns (row
// 3) has its block Quarantined and unpublished at a start, which still
// refuses it, and at a round.
func TestOtherMachineIsolates(t *testing.T) {
	for _, start := range []bool{false, true} {
		tn := newStartNode(t)
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		tn.api.eo.Spec.Owners[0].MachineUUID = testUID
		var err error
		if start {
			err = tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy())
			if row, ok := errors.AsType[*RowError](err); !ok || row.Row != 3 {
				t.Fatalf("reconcileStart: %v, want row 3 refused", err)
			}
			err = nil
		} else {
			err = tn.reconcileRound(t.Context())
		}
		if err != nil {
			t.Fatalf("start %t: %v", start, err)
		}
		if b := tn.block(t); b.State != "Quarantined" {
			t.Errorf("start %t: block %s is %q, want Quarantined", start, testBlock, b.State)
		}
		for _, bq := range tn.bqs.objs {
			if bq.Spec.Reason != "ForeignMachine" {
				t.Errorf("start %t: BlockQuarantine for %s, want ForeignMachine", start, bq.Spec.Reason)
			}
		}
		if n := len(tn.api.eo.Status.Conflicts); len(tn.bqs.objs) != 1 || n != 1 {
			t.Errorf("start %t: %d BlockQuarantines and %d conflicts, want 1 and 1", start, len(tn.bqs.objs), n)
		}
		if got := tn.publishedDevices(t); len(got) != 0 {
			t.Errorf("start %t: published %+v, want nothing of another machine's record", start, got)
		}
	}
}

// Rows 9 and 13 Quarantine every block of the record, in state.db only,
// with a BlockQuarantine each; a block state.db lost is added so. Row 9
// appends a conflict. A next start below row 4 adds none.
func TestReconcileStartIsolates(t *testing.T) {
	for _, c := range []struct {
		name     string
		edit     func(t *testing.T, tn *testNode)
		reason   string
		conflict bool
		retry    bool // the first start ends in ErrRetry
	}{
		{"written before", func(_ *testing.T, tn *testNode) {
			tn.api.eo.Status.Generation, tn.api.eo.Status.WriterIncarnation = 3, 1
		}, "LocalStateUntrusted", true, false},
		{"socket on the block", func(_ *testing.T, tn *testNode) {
			tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", 5)}
		}, "LocalStateUntrusted", true, false},
		// The conflict is written, though not every process was read.
		{"socket on the block, a process not read", func(t *testing.T, tn *testNode) {
			tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", 5)}
			unreadableProc(t)
		}, "LocalStateUntrusted", true, true},
		{"stale", func(t *testing.T, tn *testNode) {
			if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
				t.Fatal(err)
			}
			tn.api.eo.Status.Generation = 5
		}, "LocalStateStale", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn := newStartNode(t)
			c.edit(t, tn)
			before := tn.api.eo.Status
			if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); (err != nil) != c.retry || err != nil && !errors.Is(err, reconcile.ErrRetry) {
				t.Fatalf("reconcileStart: %v, want ErrRetry: %t", err, c.retry)
			}
			got := tn.api.eo.Status.Conflicts
			want := v1alpha1.Conflict{NodeName: "worker-a", MachineUUID: testMachine, BootNonce: (ids.Nonce{9}).String(), Reason: c.reason}
			if len(got) > 0 {
				got[0].At = ""
			}
			if c.conflict != slices.Contains(got, want) || len(got) > 1 {
				t.Errorf("conflicts %+v, want %+v: %t", got, want, c.conflict)
			}
			if !c.conflict {
				tn.api.eo.Status.Conflicts = []v1alpha1.Conflict{{Reason: "below row 4"}}
			}
			if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
				t.Fatalf("reconcileStart below row 4: %v", err)
			}
			if len(tn.api.eo.Status.Conflicts) != 1 {
				t.Errorf("%d conflicts after a start below row 4, want 1", len(tn.api.eo.Status.Conflicts))
			}
			if b := tn.block(t); b.State != "Quarantined" {
				t.Errorf("block %s is %q, want Quarantined", testBlock, b.State)
			}
			if len(tn.bqs.objs) != 1 {
				t.Fatalf("%d BlockQuarantines, want 1", len(tn.bqs.objs))
			}
			for _, bq := range tn.bqs.objs {
				if bq.Spec.Block != testBlock || bq.Spec.Reason != c.reason {
					t.Errorf("BlockQuarantine of %s for %s, want %s for %s", bq.Spec.Block, bq.Spec.Reason, testBlock, c.reason)
				}
			}
			after := tn.api.eo.Status
			after.Conflicts = nil
			if !reflect.DeepEqual(after, before) {
				t.Errorf("status went from %+v to %+v; want it not synced", before, after)
			}
		})
	}
}

// unackedConflict adds a conflict of another machine to the record.
func (tn *testNode) unackedConflict() {
	eo := tn.record()
	eo.Status.Conflicts = append(eo.Status.Conflicts, v1alpha1.Conflict{NodeName: "worker-b", Reason: "ForeignMachine"})
	tn.restore(eo)
}

// Below row 4 a start abandons a grant whose CAS took effect, once its
// files are gone, and an AuthorizeStart, whose block is Quarantined if an
// earlier boot left it. The generations then catch up with the record's
// (row 11), which stays frozen.
func TestReconcileStartBelowRow4(t *testing.T) {
	grant := func(t *testing.T, tn *testNode) {
		tn.api.lostCAS = 1
		if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrUnknown) {
			t.Fatalf("prepare: %v, want an unknown CAS outcome", err)
		}
		if err := errors.Join(os.Mkdir(filepath.Join(tn.Claims, testUID), 0o700),
			os.WriteFile(filepath.Join(tn.CDI, files.CDIFileName(testUID)), nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name  string
		leave func(t *testing.T, tn *testNode)
		want  string
	}{
		{"grant", grant, "Available"},
		{"abandoned grant", func(t *testing.T, tn *testNode) {
			grant(t, tn)
			if err := tn.unprepare(t, testUID); err != nil {
				t.Fatal(err)
			}
		}, "Available"},
		{"AuthorizeStart", func(t *testing.T, tn *testNode) { tn.authorizeUnanswered(t) }, "Prepared"},
		{"AuthorizeStart of an earlier boot", func(t *testing.T, tn *testNode) {
			tn.authorizeUnanswered(t)
			tn.reboot(t)
		}, "Quarantined"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn := newServedNode(t)
			c.leave(t, tn)
			tn.unackedConflict()
			before := tn.record()
			if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
				t.Fatalf("reconcileStart: %v", err)
			}
			if open := tn.intents(t); len(open) != 0 || !tn.frozen.Load() {
				t.Errorf("intents %+v open, frozen %t; want none, frozen", open, tn.frozen.Load())
			}
			if b := tn.block(t); b.State != c.want {
				t.Errorf("block %s, want %s", b.State, c.want)
			}
			if g, err := tn.gen(t); err != nil || g.AckedGen != uint64(before.Status.Generation) {
				t.Errorf("ackedGen %d, %v; want the record's %d", g.AckedGen, err, before.Status.Generation)
			}
			if after := tn.record(); !reflect.DeepEqual(after.Status, before.Status) {
				t.Errorf("status went from %+v to %+v", before.Status, after.Status)
			}
			_, err := os.Lstat(filepath.Join(tn.CDI, files.CDIFileName(testUID)))
			if gone := errors.Is(err, fs.ErrNotExist) && errors.Is(tn.configDir(), fs.ErrNotExist); gone != (tn.block(t).ClaimUID == "") {
				t.Errorf("CDI spec %v, config directory %v; want both only while the claim holds the block", err, tn.configDir())
			}
			if n := tn.storedFiles(t); (n == 0) != (tn.block(t).ClaimUID == "") {
				t.Errorf("%d stored files; want them only while the claim holds the block", n)
			}
		})
	}
}

// Below row 4, also on a retired address, a start abandons the grant and
// the AuthorizeStart of an earlier boot whose CAS did not take effect, and
// the latter's block is Quarantined under its epoch (design L380).
func TestReconcileStartBelowRow4EarlierBoot(t *testing.T) {
	for _, retired := range []bool{false, true} {
		for _, kind := range []string{"grant", "AuthorizeStart"} {
			tn := newServedNode(t)
			want := "Available"
			if kind == "grant" {
				tn.api.casErrs = 1
				if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrUnknown) {
					t.Fatalf("prepare: %v, want an unknown CAS outcome", err)
				}
			} else {
				want = "Quarantined"
				tn.mustPrepare(t)
				tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
				tn.api.casErrs = 1
				if r := tn.authorize(t); r.Result != authority.Unavailable {
					t.Fatalf("reply %+v, want Unavailable", r)
				}
			}
			left := tn.intents(t)
			tn.reboot(t)
			tn.unackedConflict()
			eo := tn.record()
			eo.Spec.Retired = retired
			tn.restore(eo)
			if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
				t.Errorf("%s, retired %t: %v", kind, retired, err)
			}
			b := tn.block(t)
			if open := tn.intents(t); len(left) != 1 || len(open) != 0 || b.State != want || b.Epoch != left[0].Body.Epoch {
				t.Errorf("%s, retired %t: intents %+v, then %+v open, block %s under %v; want one, then none, %s",
					kind, retired, left, open, b.State, b.Epoch, want)
			}
		}
	}
}

// Below row 4 a start that cannot create the BlockQuarantine of an earlier
// boot's AuthorizeStart returns an error to retry, whether or not that
// intent's CAS took effect.
func TestReconcileStartBelowRow4Unreported(t *testing.T) {
	for _, effect := range []bool{false, true} {
		tn := newServedNode(t)
		tn.mustPrepare(t)
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
		if effect {
			tn.api.lostCAS = 1
		} else {
			tn.api.casErrs = 1
		}
		if r := tn.authorize(t); r.Result != authority.Unavailable {
			t.Fatalf("CAS took effect %t: reply %+v, want Unavailable", effect, r)
		}
		tn.reboot(t)
		tn.unackedConflict()
		tn.bqs.fails = 1
		if err := tn.reconcileStart(t.Context(), tn.record()); !errors.Is(err, reconcile.ErrRetry) {
			t.Errorf("CAS took effect %t: start: %v, want an error to retry", effect, err)
		}
	}
}

// Row 7 archives the record of the incarnation before a transfer and
// initializes one of the new incarnation, its block Quarantined and every
// owner's retired Claim UIDs retired; writeIDs go on. A generation mirror
// ahead of state.db does not stop it.
func TestReconcileStartTransfer(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	old, err := tn.gen(t)
	if err != nil {
		t.Fatal(err)
	}
	// A mirror ahead of state.db, as after a lost state.db in this boot.
	tn.Ledger.Mirror = t.TempDir()
	if err := state.WriteMirror(tn.Ledger.Mirror, testRecord, state.Gen{Incarnation: 1, LocalGen: 9}); err != nil {
		t.Fatal(err)
	}
	retired := []string{"5c6d7e8f-9a0b-4c1d-8e2f-3a4b5c6d7e8f", "6d7e8f9a-0b1c-4d2e-9f3a-4b5c6d7e8f9a", "7e8f9a0b-1c2d-4e3f-8a4b-5c6d7e8f9a0b"}
	tn.api.eo.Spec.Owners[0].RetiredClaimUIDs = retired[:1]
	tn.api.eo.Spec.Owners = append(tn.api.eo.Spec.Owners,
		v1alpha1.Owner{MachineUUID: testMachine, NodeName: "worker-a", Incarnation: 2, RetiredClaimUIDs: retired[1:]})
	tn.Reconcile.Incarnation = 2
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatalf("row 7: %v", err)
	}
	g, err := tn.gen(t)
	if err != nil || g.Incarnation != 2 || g.AckedGen != 1 || g.FirstSeq != old.NextSeq {
		t.Errorf("record after row 7: %+v, %v; want incarnation 2 at generation 1 from sequence %d", g, err, old.NextSeq)
	}
	if b := tn.block(t); b.State != "Quarantined" {
		t.Errorf("block %s is %q, want Quarantined", testBlock, b.State)
	}
	for _, uid := range retired {
		var ok bool
		err = state.Update(tn.Ledger.DB, func(tx *state.LocalTx) (err error) { _, ok, err = tx.Claim(state.Retired, uid); return err })
		if err != nil || !ok {
			t.Errorf("retired claim %s stored: %t, %v", uid, ok, err)
		}
	}
	if st := tn.api.eo.Status; st.WriterIncarnation != 2 || st.Generation != 1 {
		t.Errorf("external status %+v; want generation 1 written by incarnation 2", st)
	}
	for _, bq := range tn.bqs.objs {
		if bq.Spec.Reason != "TransferInit" {
			t.Errorf("BlockQuarantine for %s, want TransferInit", bq.Spec.Reason)
		}
	}
	if len(tn.bqs.objs) != 1 {
		t.Errorf("%d BlockQuarantines, want 1", len(tn.bqs.objs))
	}
}

// The database that replaced a corrupt one has row 13 once its record
// acked a generation: a mirror ahead of it isolates the record's blocks.
func TestReconcileStartArchivedThenBack(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, state.DBName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, db, _, err := openState(t.Context(), dir, noRun, acquireAs(testSocket(t)), testMachine, testUID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = errors.Join(db.Close(), lock.Close()) })
	tn := newStartNode(t)
	tn.Ledger.DB = db
	if err := state.Update(db, func(tx *state.LocalTx) error { return tx.AddBoot(testUID, state.Boot{Nonce: ids.Nonce{9}}) }); err != nil {
		t.Fatal(err)
	}
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	if g, err := tn.gen(t); err != nil || g.AckedGen == 0 || tn.block(t).State != "Available" {
		t.Fatalf("first start: %+v, %v, block %s; want an acked generation and Available", g, err, tn.block(t).State)
	}
	tn.Ledger.Mirror = t.TempDir()
	if err := state.WriteMirror(tn.Ledger.Mirror, testRecord, state.Gen{Incarnation: 1, LocalGen: 9}); err != nil {
		t.Fatal(err)
	}
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil || tn.block(t).State != "Quarantined" {
		t.Errorf("mirror ahead: %v, block %s; want Quarantined", err, tn.block(t).State)
	}
}

// A row 7 beside a process that cannot be read, with a socket on the
// block's gateIngress, still completes: that holder is only warned about.
func TestReconcileStartTransferUnread(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", 5)}
	unreadableProc(t)
	tn.api.eo.Spec.Owners = append(tn.api.eo.Spec.Owners, v1alpha1.Owner{MachineUUID: testMachine, NodeName: "worker-a", Incarnation: 2})
	tn.Reconcile.Incarnation = 2
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Errorf("row 7: %v", err)
	}
	if st := tn.api.eo.Status; st.WriterIncarnation != 2 || st.Generation != 1 {
		t.Errorf("external status %+v; want generation 1 written by incarnation 2", st)
	}
}

// A row 7 that stopped before its initialization's CAS, or whose CAS
// failed or took effect with its answer lost, completes at a later start.
func TestReconcileStartTransferResumes(t *testing.T) {
	for _, c := range []struct {
		name string
		fail func(tn *testNode)
	}{
		{"stopped before the CAS", func(tn *testNode) { tn.bqs.err = errors.New("BlockQuarantine refused") }},
		{"CAS refused", func(tn *testNode) { tn.api.statusErrs = 100 }},
		{"answer lost", func(tn *testNode) { tn.api.lostCAS = 1 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn := newStartNode(t)
			if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
				t.Fatal(err)
			}
			old, _ := tn.gen(t)
			tn.api.eo.Spec.Owners = append(tn.api.eo.Spec.Owners, v1alpha1.Owner{MachineUUID: testMachine, NodeName: "worker-a", Incarnation: 2})
			tn.Reconcile.Incarnation = 2
			c.fail(tn)
			if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err == nil {
				t.Fatal("row 7 with its CAS failing: no error")
			}
			tn.api.statusErrs, tn.api.lostCAS, tn.bqs.err = 0, 0, nil
			var err error
			for range 3 {
				if err = tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err == nil {
					break
				}
			}
			if g, gerr := tn.gen(t); err != nil || g.Incarnation != 2 || g.AckedGen != 1 || g.FirstSeq != old.NextSeq {
				t.Errorf("later starts: %v; record %+v, %v; want incarnation 2 at generation 1 from sequence %d", err, g, gerr, old.NextSeq)
			}
			if b := tn.block(t); b.State != "Quarantined" {
				t.Errorf("block %s is %q, want Quarantined", testBlock, b.State)
			}
		})
	}
}

func TestReconcileStartWaitsForScan(t *testing.T) {
	tn := newStartNode(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.TCP: {}}
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, reconcile.ErrRetry) {
		t.Errorf("with an incomplete scan: %v, want a retry", err)
	}
}

// An AuthorizeStart whose CAS took effect without an answer is committed
// at start while its caller runs, and abandoned once it has ended (row 5).
func TestReconcileStartAuthorizeRow5(t *testing.T) {
	for _, c := range []struct {
		alive bool
		want  string
	}{{true, "Starting"}, {false, "Prepared"}} {
		tn := newTestNode(t)
		tn.mustPrepare(t)
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
		tn.api.lostCAS = 1
		if r := tn.authorize(t); r.Result != authority.Unavailable {
			t.Fatalf("alive %v: reply %+v, want Unavailable", c.alive, r)
		}
		tn.Alive = func(proc.Identity) (bool, error) { return c.alive, nil }
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error { return tx.AddBoot(testUID, state.Boot{Nonce: ids.Nonce{9}}) })
		if err != nil {
			t.Fatal(err)
		}
		ext := tn.api.eo.DeepCopy()
		if err := tn.reconcileStart(context.Background(), ext); err != nil {
			t.Fatalf("alive %v: reconcileStart: %v", c.alive, err)
		}
		g, err := tn.gen(t)
		if want := uint64(ext.Status.Generation); err != nil || g.LocalGen != want || g.AckedGen != want {
			t.Errorf("alive %v: gens local %d acked %d, %v; want %d", c.alive, g.LocalGen, g.AckedGen, err, want)
		}
		if b := tn.block(t); b.State != c.want {
			t.Errorf("alive %v: block %s, want %s", c.alive, b.State, c.want)
		}
	}
}

// An offer that took effect on a block whose quarantine is still to be
// stored is not completed at start: the block goes to Quarantined.
func TestReconcileStartQuarantinesBeforeRow5(t *testing.T) {
	tn := newTestNode(t)
	tn.cooling(t, 5)
	tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
	tn.api.lostCAS = 1
	if err := tn.FinishCooling(t.Context()); err == nil {
		t.Fatal("the offer was answered")
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error { return tx.AddBoot(testUID, state.Boot{Nonce: ids.Nonce{9}}) })
	if err != nil {
		t.Fatal(err)
	}
	tn.unstored = map[string]string{testBlock: "ForeignSocket"}
	tn.bqs.fails = 1
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, reconcile.ErrRetry) {
		t.Errorf("reconcileStart without a BlockQuarantine: %v, want ErrRetry", err)
	}
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Errorf("reconcileStart again: %v", err)
	}
	if got := tn.block(t).State; got != "Quarantined" || tn.reason(t) != "ForeignSocket" {
		t.Errorf("block %s for %s; want Quarantined for ForeignSocket", got, tn.reason(t))
	}
	if open := tn.openIntents(t); len(open) != 0 {
		t.Errorf("open intents %+v, want none", open)
	}
}

// A start that quarantines the block of an intent leaves the quarantines of
// other blocks until it watches their relays again, which then kill them.
func TestReconcileStartLeavesOtherQuarantines(t *testing.T) {
	tn := newTestNode(t)
	tn.cooling(t, 5)
	tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
	tn.api.lostCAS = 1
	if err := tn.FinishCooling(t.Context()); err == nil {
		t.Fatal("the offer was answered")
	}
	relay := sleeper(t)
	b := grow(t, &tn.api.eo, 20256, 1)
	rec, epoch := tn.available(b), ids.EpochID{9}
	rec.State, rec.ClaimUID, rec.PodUID, rec.Epoch = "Serving", otherUID, otherUID, epoch
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return errors.Join(tx.AddBoot(testUID, state.Boot{Nonce: ids.Nonce{9}}), tx.AddBlock(testRecord, rec),
			tx.AddEpoch(testRecord, epoch, state.Epoch{Block: endpoint.DeviceName(b), ClaimUID: otherUID, CallerPID: uint32(relay.Process.Pid),
				CallerStart: 7, BootID: testUID, Proto: 1, Confirmed: true}))
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tn.Claims, otherUID), 0o755); err != nil {
		t.Fatal(err)
	}
	tn.unstored = map[string]string{testBlock: "ForeignSocket", endpoint.DeviceName(b): "ForeignSocket"}
	err = errors.Join(tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()), tn.rewatch(t.Context()), tn.RetryQuarantines(t.Context()))
	if err != nil {
		t.Errorf("start: %v", err)
	}
	for _, name := range []string{testBlock, endpoint.DeviceName(b)} {
		if got, _ := tn.stored(t, name); got.State != "Quarantined" {
			t.Errorf("block %s is %s, want Quarantined", name, got.State)
		}
	}
	checkKilled(t, relay)
}

// An AuthorizeStart whose CAS went out and did not take effect is
// abandoned at start once its caller has ended, without its CAS sent
// again. A failed check of the caller is retried.
func TestReconcileStartAuthorizeCallerEnded(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	tn.api.casErrs = 1
	if r := tn.authorize(t); r.Result != authority.Unavailable {
		t.Fatalf("reply %+v, want Unavailable", r)
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error { return tx.AddBoot(testUID, state.Boot{Nonce: ids.Nonce{9}}) })
	if err != nil {
		t.Fatal(err)
	}
	cas := 0
	tn.api.onCAS = func() { cas++ }
	tn.Alive = func(proc.Identity) (bool, error) { return false, errors.New("no /proc") }
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("reconcileStart with a failed check = %v, want a retry", err)
	}
	tn.Alive = func(proc.Identity) (bool, error) { return false, nil }
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil || cas != 0 || tn.block(t).State != "Prepared" {
		t.Errorf("reconcileStart: %v, %d CASes, block %s; want no CAS and Prepared", err, cas, tn.block(t).State)
	}
}

// A restart writes a held claim's files back from state.db and serves its
// socket; a revoked holder gets neither.
func TestRebuildHeldClaims(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		tn := newTestNode(t)
		tn.mustPrepare(t)
		ep, cdi, err := tn.grantFilesOnDisk()
		if err != nil {
			t.Fatal(err)
		}
		tn.stopServing(testUID)
		if err := errors.Join(os.RemoveAll(filepath.Join(tn.Claims, testUID)), os.Remove(filepath.Join(tn.CDI, files.CDIFileName(testUID)))); err != nil {
			t.Fatal(err)
		}
		if revoke {
			tn.setBlock(t, "Prepared", true)
		}
		if err := tn.rebuild(t.Context()); err != nil {
			t.Fatalf("revoked %v: %v", revoke, err)
		}
		ep2, cdi2, err := tn.grantFilesOnDisk()
		_, askErr := tn.ask(testUID)
		switch {
		case revoke && (err == nil || askErr == nil):
			t.Errorf("revoked holder: files %v, socket %v; want neither", err, askErr)
		case !revoke && (err != nil || !bytes.Equal(ep, ep2) || !bytes.Equal(cdi, cdi2) || askErr != nil):
			t.Errorf("held claim: files %v (same %v %v), socket %v; want the stored bytes and the socket",
				err, bytes.Equal(ep, ep2), bytes.Equal(cdi, cdi2), askErr)
		}
	}
}

// An Unprepare during the CAS of an AuthorizeStart abandons the intent,
// whose CAS still takes effect. The next start finds that txnID on the
// record: row 11 takes the larger generations and goes on to row 12.
func TestReconcileStartRow11(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	tn.api.onCAS = func() {
		tn.api.onCAS = nil
		if err := tn.unprepare(t, testUID); err != nil {
			t.Errorf("Unprepare in the CAS: %v", err)
		}
	}
	if r := tn.authorize(t); r.Result == authority.OK {
		t.Fatalf("reply %+v, want a refusal", r)
	}
	if err := tn.Reconcile.SyncTightenings(context.Background()); err != nil {
		t.Fatal(err)
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.AddBoot(testUID, state.Boot{Nonce: ids.Nonce{9}, FirstSeen: 1})
	})
	if err != nil {
		t.Fatal(err)
	}
	ext := tn.api.eo.DeepCopy()
	if err := tn.reconcileStart(context.Background(), ext); err != nil {
		t.Fatalf("reconcileStart: %v", err)
	}
	g, err := tn.gen(t)
	if want := uint64(ext.Status.Generation); err != nil || g.LocalGen < want || g.AckedGen != want {
		t.Errorf("gens local %d acked %d, %v; want acked %d", g.LocalGen, g.AckedGen, err, want)
	}
	if b := tn.block(t); b.State != "Cleaning" || b.Epoch != (ids.EpochID{}) {
		t.Errorf("block %s with epoch %v, want Cleaning with none", b.State, b.Epoch)
	}
}

// A start takes on the generation of a CAS that came after its intent was
// abandoned (row 11), also when the record retires its address.
func TestStartAbandonedCASAhead(t *testing.T) {
	for _, retired := range []bool{false, true} {
		tn := newServedNode(t)
		in := reconcile.Intent{TxnID: ids.TxnID{1}, Kind: reconcile.AddBlock, Body: reconcile.Body{Block: testBlock, ToState: "Available"}}
		if err := tn.Ledger.Update(func(tx reconcile.Tx) error { return errors.Join(tx.WriteIntent(in), tx.Abandon(in.TxnID)) }); err != nil {
			t.Fatal(err)
		}
		eo := tn.record()
		eo.Spec.Retired = retired
		eo.Status.Generation, eo.Status.TxnID = 2, in.TxnID.String()
		tn.restore(eo)
		if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
			t.Errorf("retired %t: %v", retired, err)
		}
		if g, err := tn.gen(t); err != nil || g.LocalGen != 2 || g.AckedGen != 2 {
			t.Errorf("retired %t: generations %+v, %v; want both 2", retired, g, err)
		}
	}
}

// reboot moves tn to boot otherUID with nonce 10, after boot testUID with
// nonce 9, which wrote the record.
func (tn *testNode) reboot(t *testing.T) {
	t.Helper()
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return errors.Join(tx.AddBoot(testUID, state.Boot{Nonce: ids.Nonce{9}}), tx.AddBoot(otherUID, state.Boot{Nonce: ids.Nonce{10}}))
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.BootID = otherUID
	cfg := tn.Reconcile.Config
	cfg.BootNonce = ids.Nonce{10}
	tn.Reconcile = reconcile.New(cfg)
}

// A grant and a cooled block's relaxation of an earlier boot, whose CAS
// took effect without an answer, are abandoned at start with the grant's
// files, and the record gets this boot's nonce.
func TestReconcileStartEarlierBootRelaxation(t *testing.T) {
	for _, c := range []struct {
		name  string
		leave func(*testNode) error
		want  string
	}{
		{"grant", func(tn *testNode) error {
			_, err := tn.prepare(t)
			return errors.Join(err, os.Mkdir(filepath.Join(tn.Claims, testUID), 0o700),
				os.WriteFile(filepath.Join(tn.CDI, files.CDIFileName(testUID)), nil, 0o600))
		}, "Available"},
		{"cooled", func(tn *testNode) error {
			tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
			return tn.FinishCooling(t.Context())
		}, "Cooling"},
	} {
		tn := newStartNode(t)
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		if c.name == "cooled" {
			tn.cooling(t, 0)
		}
		tn.api.lostCAS = 1
		if err := c.leave(tn); !errors.Is(err, reconcile.ErrUnknown) {
			t.Fatalf("%s: %v, want an unknown CAS outcome", c.name, err)
		}
		tn.reboot(t)
		ext := tn.api.eo.DeepCopy()
		if err := tn.reconcileStart(t.Context(), ext); err != nil {
			t.Errorf("%s: reconcileStart: %v", c.name, err)
			continue
		}
		err := tn.Ledger.Update(func(tx reconcile.Tx) error {
			open, err := tx.Intents()
			if i := slices.IndexFunc(open, func(in reconcile.Intent) bool { return !in.Abandoned }); i >= 0 {
				t.Errorf("%s: intent %+v is open", c.name, open[i])
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		g, err := tn.gen(t)
		if want := uint64(ext.Status.Generation); err != nil || g.LocalGen != want || g.AckedGen != want {
			t.Errorf("%s: gens local %d acked %d, %v; want %d", c.name, g.LocalGen, g.AckedGen, err, want)
		}
		if b := tn.block(t); b.State != c.want || tn.api.eo.Status.BootNonce != (ids.Nonce{10}).String() {
			t.Errorf("%s: block %s, record's nonce %s; want %s and this boot's", c.name, b.State, tn.api.eo.Status.BootNonce, c.want)
		}
		_, cfgErr := os.Lstat(filepath.Join(tn.Claims, testUID))
		if _, err := os.Lstat(filepath.Join(tn.CDI, files.CDIFileName(testUID))); !errors.Is(err, fs.ErrNotExist) || !errors.Is(cfgErr, fs.ErrNotExist) {
			t.Errorf("%s: CDI spec %v, config directory %v; want both gone", c.name, err, cfgErr)
		}
	}
}

// A grant of an earlier boot is abandoned at start only once its files
// are gone: while its CDI spec cannot be removed, the grant stays open.
func TestReconcileStartEarlierBootGrantFilesFirst(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	tn.api.lostCAS = 1
	if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrUnknown) {
		t.Fatalf("prepare: %v, want an unknown CAS outcome", err)
	}
	// A directory that is not empty cannot be removed, even by root.
	spec := filepath.Join(tn.CDI, files.CDIFileName(testUID))
	if err := errors.Join(os.Mkdir(spec, 0o700), os.WriteFile(filepath.Join(spec, "x"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	tn.reboot(t)
	open := func() int {
		n := 0
		err := tn.Ledger.Update(func(tx reconcile.Tx) error {
			intents, err := tx.Intents()
			for _, in := range intents {
				if !in.Abandoned {
					n++
				}
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err == nil || open() != 1 {
		t.Fatalf("reconcileStart with the spec stuck: %v, %d intents open; want an error and the grant open", err, open())
	}
	if err := os.RemoveAll(spec); err != nil {
		t.Fatal(err)
	}
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil || open() != 0 {
		t.Errorf("reconcileStart: %v, %d intents open; want none", err, open())
	}
}

// An AuthorizeStart of an earlier boot, whose CAS took effect without an
// answer, is abandoned at start, and its block goes to Quarantined under
// the intent's epoch. After a failed Create of its BlockQuarantine, the
// next start goes on and a sync creates it.
func TestReconcileStartEarlierBootAuthorize(t *testing.T) {
	tn := newStartNode(t)
	in := tn.authorizeUnanswered(t)
	tn.reboot(t)
	tn.dumps = nil
	refused := errors.New("refused")
	tn.bqs.err = refused
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, refused) || !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("reconcileStart = %v, want %v as a retry", err, refused)
	}
	tn.bqs.err = nil
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatalf("reconcileStart again: %v", err)
	}
	tn.syncAcrossBoot(t, "Prepared", in.Body.Epoch)
	tn.quarantinedUnder(t, in)
}

// A start that finds state.db may have lost its last commit also
// quarantines the block of an earlier boot's AuthorizeStart under the
// intent's epoch.
func TestRow13EarlierBootAuthorize(t *testing.T) {
	tn := newStartNode(t)
	in := tn.authorizeUnanswered(t)
	tn.reboot(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {Complete: true}}
	tn.lostCommit = filepath.Join(t.TempDir(), "lost-commit")
	for range 2 {
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
			t.Fatalf("reconcileStart: %v", err)
		}
	}
	if len(tn.bqs.objs) != 1 {
		t.Errorf("%d BlockQuarantines, want 1", len(tn.bqs.objs))
	}
	for _, bq := range tn.bqs.objs {
		if s := bq.Spec; !slices.Equal(s.Epochs, []string{in.Body.Epoch.String()}) {
			t.Errorf("BlockQuarantine %s with epochs %v, want %v", s.Reason, s.Epochs, in.Body.Epoch)
		}
	}
	tn.quarantinedUnder(t, in)
}

// A round that isolates a block abandons an AuthorizeStart of this boot
// and stores no epoch for it.
func TestIsolateThisBootAuthorize(t *testing.T) {
	tn := newStartNode(t)
	in := tn.authorizeUnanswered(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {Complete: true}}
	st := tn.api.eo.Status
	st.Generation, st.TxnID, st.WriteID = st.Generation+3, ids.TxnID{8}.String(), ids.WriteID{6}.String()
	tn.api.put(st)
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Fatalf("round: %v", err)
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		_, stored, err := tx.Epoch(testRecord, in.Body.Epoch)
		abandoned, _ := tx.Abandoned(testRecord, in.TxnID)
		if b, _, _ := tx.Block(testRecord, testBlock); b.State != "Quarantined" || b.Epoch == in.Body.Epoch || stored || !abandoned {
			t.Errorf("block %s with epoch %v, epoch stored %v, intent abandoned %v; want Quarantined, no epoch %v, abandoned",
				b.State, b.Epoch, stored, abandoned, in.Body.Epoch)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// authorizeUnanswered starts tn and leaves an AuthorizeStart whose CAS
// took effect without an answer.
func (tn *testNode) authorizeUnanswered(t *testing.T) reconcile.Intent {
	t.Helper()
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	tn.api.lostCAS = 1
	if r := tn.authorize(t); r.Result != authority.Unavailable {
		t.Fatalf("reply %+v, want Unavailable", r)
	}
	var in reconcile.Intent
	err := tn.Ledger.Update(func(tx reconcile.Tx) error {
		open, err := tx.Intents()
		if len(open) == 1 {
			in = open[0]
		}
		return err
	})
	if err != nil || in.Kind != reconcile.AuthorizeStart {
		t.Fatalf("intent %+v, %v; want one AuthorizeStart", in, err)
	}
	return in
}

// quarantinedUnder checks that AuthorizeStart in is abandoned, its block
// Quarantined under its epoch, and the epoch kept and ended.
func (tn *testNode) quarantinedUnder(t *testing.T, in reconcile.Intent) {
	t.Helper()
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		e, ok, err := tx.Epoch(testRecord, in.Body.Epoch)
		if b, _, _ := tx.Block(testRecord, testBlock); b.State != "Quarantined" || b.Epoch != in.Body.Epoch || !ok || e.BootID != testUID {
			t.Errorf("block %s with epoch %v, epoch %+v stored %v; want Quarantined with %v of boot %s", b.State, b.Epoch, e, ok, in.Body.Epoch, testUID)
		}
		if abandoned, _ := tx.Abandoned(testRecord, in.TxnID); !abandoned {
			t.Error("the AuthorizeStart is not abandoned")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tn.rewatch(t.Context()); err != nil || tn.ended(t, in.Body.Epoch) == "" {
		t.Errorf("rewatch: %v, end %q; want the intent's epoch ended", err, tn.ended(t, in.Body.Epoch))
	}
}

// A relay authorized in an earlier boot ended with it: at start its epoch
// ends and its Starting block goes to Quarantined, since a Confirm may
// have started its RTPengine. A later sync creates the BlockQuarantine
// whose Create failed.
func TestRewatchEarlierBoot(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	tn.relays = nil
	tn.reboot(t)
	refused := errors.New("refused")
	tn.bqs.err = refused
	if err := tn.rewatch(t.Context()); !errors.Is(err, refused) || !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("rewatch = %v, want %v as a retry", err, refused)
	}
	if b, end := tn.block(t), tn.ended(t, epoch); b.State != "Quarantined" || b.Epoch != epoch || end != "RelayEnded" || len(tn.relays) != 0 {
		t.Errorf("block %s with epoch %v, end %q, %d relays watched; want Quarantined with %v, RelayEnded and none", b.State, b.Epoch, end, len(tn.relays), epoch)
	}
	tn.bqs.err = nil
	tn.syncAcrossBoot(t, "Starting", epoch)
}

// syncAcrossBoot syncs the BlockQuarantines and checks that the one made
// is for StartingAcrossBoot, from state from under epoch.
func (tn *testNode) syncAcrossBoot(t *testing.T, from string, epoch ids.EpochID) {
	t.Helper()
	if err := tn.SyncBlockQuarantines(t.Context()); err != nil || len(tn.bqs.objs) != 1 {
		t.Fatalf("sync = %v, %d BlockQuarantines; want 1", err, len(tn.bqs.objs))
	}
	for _, bq := range tn.bqs.objs {
		if s := bq.Spec; s.Reason != "StartingAcrossBoot" || s.BlockState != from || !slices.Equal(s.Epochs, []string{epoch.String()}) {
			t.Errorf("reason %s from %s with epochs %v, want StartingAcrossBoot from %s with %v", s.Reason, s.BlockState, s.Epochs, from, epoch)
		}
	}
}

// A record that carries an earlier boot's bootNonce, as after a restore
// of etcd to before the boot, gets this boot's back once the table finds
// it normal and no intent is open, also with a tightening to sync.
func TestWriteBackNonce(t *testing.T) {
	quarantine := reconcile.Change{Block: testBlock, ToState: "Quarantined", Reason: "StartingAcrossBoot"}
	for _, c := range []struct {
		name  string
		setup func(*testNode) error
		want  ids.Nonce
	}{
		{"earlier boot", func(*testNode) error { return nil }, ids.Nonce{10}},
		{"tightening not synced", func(tn *testNode) error {
			return tn.Ledger.Update(func(tx reconcile.Tx) error { return tn.Reconcile.Tighten(tx, quarantine) })
		}, ids.Nonce{10}},
		{"intent open", func(tn *testNode) error {
			return tn.Ledger.Update(func(tx reconcile.Tx) error {
				in := reconcile.Intent{TxnID: ids.TxnID{1}, Kind: reconcile.AddBlock, Body: reconcile.Body{Block: testBlock, ToState: "Available"}}
				return tx.WriteIntent(in)
			})
		}, ids.Nonce{9}},
		{"foreign bootNonce", func(tn *testNode) error {
			st := tn.api.eo.Status
			st.BootNonce = ids.Nonce{7}.String()
			tn.api.put(st)
			return nil
		}, ids.Nonce{7}},
	} {
		tn := newStartNode(t)
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		tn.reboot(t)
		if err := c.setup(tn); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if err := tn.writeBack(t.Context()); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if got := tn.api.eo.Status.BootNonce; got != c.want.String() {
			t.Errorf("%s: record's bootNonce %s, want %s", c.name, got, c.want)
		}
		if got := tn.nodeEvents(t, "RecordWrittenBack"); len(got) != 0 {
			t.Errorf("%s: RecordWrittenBack Events %q for a record as new as the node's state", c.name, got)
		}
		// Only this boot's bootNonce lets the tightening sync.
		if err := tn.Reconcile.SyncTightenings(t.Context()); c.want == (ids.Nonce{10}) && err != nil {
			t.Errorf("%s: sync after the write-back: %v", c.name, err)
		}
	}
}

// A row 3 start whose BlockQuarantine Create failed creates it at a later
// start: a refused record gets no round to sync it in.
func TestRow3StartQuarantineRetried(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	tn.api.eo.Spec.Owners[0].MachineUUID = testUID
	tn.bqs.err = errors.New("apiserver down")
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err == nil {
		t.Fatal("first row 3 start: no error")
	}
	tn.bqs.err = nil
	for range 2 {
		if _, ok := errors.AsType[*RowError](tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy())); !ok {
			t.Fatal("next row 3 start: not refused")
		}
	}
	if len(tn.bqs.objs) != 1 || len(tn.api.eo.Status.Conflicts) != 1 {
		t.Errorf("%d BlockQuarantines and %d conflicts, want 1 and 1", len(tn.bqs.objs), len(tn.api.eo.Status.Conflicts))
	}
}

// A row 3 start without a record kills the relay on the record's
// gateIngress.
func TestRow3StartKillsHolder(t *testing.T) {
	for _, unread := range []bool{false, true} {
		row3KillsHolder(t, unread)
	}
}

// row3KillsHolder is TestRow3StartKillsHolder, with a process beside the
// relay that cannot be read when unread.
func row3KillsHolder(t *testing.T, unread bool) {
	tn := newStartNode(t)
	relay, a := heldSocket(t)
	if unread {
		unreadableProc(t)
	}
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {Complete: true, Sockets: []sockdiag.Socket{
		{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort("10.77.0.11:25001"), Inode: a}}}}
	setVar(t, &podUIDs, func(int) ([]string, error) { return []string{"8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"}, nil })
	tn.api.eo.Spec.Owners[0].MachineUUID = testUID
	if _, ok := errors.AsType[*RowError](tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy())); !ok {
		t.Fatal("row 3 start: not refused")
	}
	err := waitKilled(relay)
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
		t.Errorf("unread %t: relay ended with %v, want SIGKILL", unread, err)
	}
}

// A row 9 start whose walk lists no process holds back its conflict, as
// an incomplete socket scan does, and the next start kills the relay.
func TestRow9ProcUnlisted(t *testing.T) {
	tn := newStartNode(t)
	relay, a := heldSocket(t)
	tn.api.eo.Status.Generation, tn.api.eo.Status.WriterIncarnation = 3, 1
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {Complete: true, Sockets: []sockdiag.Socket{
		{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort("10.77.0.11:25001"), Inode: a}}}}
	setVar(t, &podUIDs, func(int) ([]string, error) { return []string{"8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"}, nil })
	links := testProcs(t)
	procRoot = links + "/gone"
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, reconcile.ErrRetry) || len(tn.api.eo.Status.Conflicts) != 0 {
		t.Fatalf("start with /proc unlisted: %v, conflicts %+v; want ErrRetry and none", err, tn.api.eo.Status.Conflicts)
	}
	procRoot = links
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil || len(tn.api.eo.Status.Conflicts) != 1 {
		t.Errorf("second start: %v, conflicts %+v; want one", err, tn.api.eo.Status.Conflicts)
	}
	err := waitKilled(relay)
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
		t.Errorf("relay ended with %v, want SIGKILL", err)
	}
}

// Below row 4 and in row 13, a holder that cannot be read is only warned
// about (design L438): the start goes on, and row 13 keeps its note of a
// lost commit for a later start. Any other failure is returned, and row
// 13 keeps its note then too.
func TestIsolateUnreadGoesOn(t *testing.T) {
	for _, c := range []struct {
		name     string
		stale    bool // row 13; row 4 above row 9's conflict otherwise
		foreign  bool // row 10 under row 4, by another writeID; row 13 under it otherwise
		unread   bool
		complete bool
		bqErr    error // of the BlockQuarantines' Create
		wantErr  bool
	}{
		{name: "row 13 under row 4, a process not read", unread: true, complete: true},
		{name: "row 10 under row 4, a process not read", foreign: true, unread: true, complete: true},
		{name: "row 13, a process not read", stale: true, unread: true, complete: true},
		{name: "row 13, scan incomplete", stale: true, wantErr: true},
		{name: "row 13, a process not read and a BlockQuarantine not written", stale: true, unread: true, complete: true,
			bqErr: errors.New("etcdserver: request timed out"), wantErr: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn := newStartNode(t)
			if c.stale {
				if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
					t.Fatal(err)
				}
				tn.api.eo.Status.Generation = 5
			} else {
				tn.api.eo.Status.Generation, tn.api.eo.Status.WriterIncarnation = 3, 1
				if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil || len(tn.api.eo.Status.Conflicts) != 1 {
					t.Fatalf("row 9 start: %v, conflicts %+v", err, tn.api.eo.Status.Conflicts)
				}
				if c.foreign {
					tn.api.eo.Status.WriteID = ids.WriteID{7: 9, 8: 0xab}.String()
				}
			}
			// A note of a lost commit makes a start row 13, so only row 13
			// starts get one.
			note := filepath.Join(t.TempDir(), "lost-commit")
			if c.stale {
				if err := os.WriteFile(note, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				tn.lostCommit = note
			}
			tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {}}
			if c.complete {
				tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", 5)}
			}
			if c.unread {
				unreadableProc(t)
			}
			tn.bqs.err = c.bqErr
			if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); (err != nil) != c.wantErr {
				t.Errorf("start: %v, want an error: %t", err, c.wantErr)
			}
			if len(tn.api.eo.Status.Conflicts) > 1 {
				t.Errorf("conflicts %+v, want no new one", tn.api.eo.Status.Conflicts)
			}
			if _, serr := os.Stat(note); c.stale && (serr != nil || tn.lostCommit != note) {
				t.Errorf("note %v, lostCommit %q; want the note kept", serr, tn.lostCommit)
			}
		})
	}
}

// An incomplete socket scan holds back a row 9 conflict, so that the
// next start tries the kill again.
func TestRow9ScanIncomplete(t *testing.T) {
	tn := newStartNode(t)
	tn.api.eo.Status.Generation, tn.api.eo.Status.WriterIncarnation = 3, 1
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {}}
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, reconcile.ErrRetry) || len(tn.api.eo.Status.Conflicts) != 0 {
		t.Errorf("reconcileStart: %v, conflicts %+v; want ErrRetry and none", err, tn.api.eo.Status.Conflicts)
	}
}

// An incomplete socket scan does not keep the row 3 conflict out.
func TestRow3StartScanIncomplete(t *testing.T) {
	tn := newStartNode(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {}}
	tn.api.eo.Spec.Owners[0].MachineUUID = testUID
	for range 3 {
		if _, ok := errors.AsType[*RowError](tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy())); !ok {
			t.Fatal("row 3 start: not refused")
		}
	}
	if n := len(tn.api.eo.Status.Conflicts); n != 1 {
		t.Errorf("%d conflicts after three row 3 starts with an incomplete scan, want 1", n)
	}
}

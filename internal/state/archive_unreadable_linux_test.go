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
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// noMarker is a commit-error marker path that never exists.
const noMarker = "/nonexistent/dravoip-state-test/commit-error"

// The archive waits for no node: it fails while one holds the locks and
// leaves state.db alone, and archives it whole once they are free.
func TestArchiveUnreadable(t *testing.T) {
	dir := stateDir(t)
	if err := os.Remove(filepath.Join(dir, NewDBName)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, DBName)
	b, _ := os.ReadFile(path)
	old, _ := os.Stat(path)
	socket := socketName(t, "node")
	node, err := AcquireLock(socket, filepath.Join(dir, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ArchiveUnreadable(dir, noMarker, socket, testMeta.ProductUUID, testBootID, testNow); err == nil {
		t.Error("archived while a node holds the locks")
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, b) {
		t.Error("state.db changed under a node")
	}
	if err := node.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ArchiveUnreadable(dir, noMarker, socket, testMeta.ProductUUID, testBootID, testNow); err == nil {
		t.Error("archived in a directory of mode 0755")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	arch, err := ArchiveUnreadable(dir, noMarker, socket, testMeta.ProductUUID, testBootID, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(arch, DBName)); !bytes.Equal(got, b) {
		t.Error("the archived file differs")
	}
	archived(t, dir, old)

	// Run again on the new database: archived already, and a commit-error
	// marker is the new database's.
	marker := filepath.Join(t.TempDir(), "commit-error")
	if err := NoteCommitError(marker, testBootID, &CommitError{TxID: 2, Unknown: true}, testNow); err != nil {
		t.Fatal(err)
	}
	again, err := ArchiveUnreadable(dir, marker, socket, testMeta.ProductUUID, testBootID, testNow)
	if _, merr := os.Lstat(marker); err != nil || again != arch || merr != nil {
		t.Errorf("a run on the new database: %q, %v, marker %v; want %q and the marker kept", again, err, merr, arch)
	}
}

// An archive of a database this binary does not read, stopped before or
// after its exchange, is finished by the next run, which archives the
// file once.
func TestArchiveUnreadableInterrupted(t *testing.T) {
	for _, swapped := range []bool{false, true} {
		dir := stateDir(t)
		if err := os.Remove(filepath.Join(dir, NewDBName)); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, DBName)
		b, _ := os.ReadFile(path)
		b = newerSchema(t, path, b)
		old, _ := os.Stat(path)
		socket := socketName(t, "run")
		exchangeOnce := renameExchange
		renameExchange = func(string) error { return syscall.EINVAL }
		if swapped {
			// Exchange, then stop before the archive rename.
			renameExchange = func(dir string) error { return errors.Join(exchangeOnce(dir), syscall.EIO) }
		}
		_, err := ArchiveUnreadable(dir, noMarker, socket, testMeta.ProductUUID, testBootID, testNow)
		renameExchange = exchangeOnce
		if err == nil {
			t.Fatalf("swapped %t: the run did not stop", swapped)
		}
		arch, err := ArchiveUnreadable(dir, noMarker, socket, testMeta.ProductUUID, testBootID, testNow.Add(time.Second))
		if err != nil {
			t.Fatalf("swapped %t: the next run: %v", swapped, err)
		}
		if got, _ := os.ReadFile(filepath.Join(arch, DBName)); !bytes.Equal(got, b) {
			t.Errorf("swapped %t: the archived file differs", swapped)
		}
		archived(t, dir, old)
		if es, _ := os.ReadDir(filepath.Join(dir, "archive")); len(es) != 1 {
			t.Errorf("swapped %t: %d archive directories, want the run's only", swapped, len(es))
		}
	}
}

// `dra-voip-node state archive-unreadable` archives the node's state.db,
// here another machine's, which a start refuses, and writes where to. A
// commit-error marker names a transaction of the archived file: it goes.
func TestArchiveUnreadableCommand(t *testing.T) {
	dir := stateDir(t)
	path := filepath.Join(dir, DBName)
	for _, f := range []string{NewDBName, DBName} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	if err := CreateDB(dir, "0b8e1c55-6f8e-4a53-9a0d-1f2e3d4c5b6a"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	old, _ := os.Stat(path)
	// A commit-error marker of the file it archives.
	marker := filepath.Join(t.TempDir(), "commit-error")
	if err := NoteCommitError(marker, testBootID, &CommitError{TxID: 7, Unknown: true}, testNow); err != nil {
		t.Fatal(err)
	}
	host := archiveHost
	archiveHost = func() (string, string, string, string, string, error) {
		return dir, marker, socketName(t, "command"), testMeta.ProductUUID, testBootID, nil
	}
	t.Cleanup(func() { archiveHost = host })
	var stdout, stderr bytes.Buffer
	if code := Command([]string{"archive-unreadable"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit status %d: %s", code, stderr.String())
	}
	arch := strings.TrimSuffix(stdout.String(), "\n")
	if got, _ := os.ReadFile(filepath.Join(arch, DBName)); !bytes.Equal(got, b) {
		t.Errorf("%s does not hold the archived file", arch)
	}
	archived(t, dir, old)
	if _, err := os.Lstat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the commit-error marker of the archived file is left: %v", err)
	}
}

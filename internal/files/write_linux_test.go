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

package files

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/thc1006/dra-voip/internal/events"
)

// discard records events nowhere.
var discard = events.New(io.Discard, "", 0, func() (int64, int64) { return 0, 0 })

// fixedRand makes the temporary file's name known.
func fixedRand(t *testing.T, s string) {
	t.Helper()
	old := randText
	randText = func() string { return s }
	t.Cleanup(func() { randText = old })
}

// failSync makes the sync of dir fail with EIO.
func failSync(t *testing.T, dir string) {
	t.Helper()
	old := syncDir
	syncDir = func(d string) error {
		if d == dir {
			return syscall.EIO
		}
		return old(d)
	}
	t.Cleanup(func() { syncDir = old })
}

// entries lists dir's names.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func TestWriteFileReplaces(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	dir := t.TempDir()
	name := CDIFileName(testUID)
	for _, data := range []string{"first\n", "second\n"} {
		if _, err := WriteFile(discard, dir, name, CDITempPrefix(testUID), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, name)); string(got) != data || fi.Mode() != 0o644 {
			t.Errorf("file %q mode %v, want %q mode 0644", got, fi.Mode(), data)
		}
		if es := entries(t, dir); len(es) != 1 {
			t.Errorf("dir holds %q", es)
		}
	}
}

func TestTempNoFollow(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	fixedRand(t, "R")
	target := filepath.Join(outside, "target")
	temp := filepath.Join(dir, CDITempPrefix(testUID)+".R.tmp")
	if err := os.Symlink(target, temp); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFile(discard, dir, CDIFileName(testUID), CDITempPrefix(testUID), []byte("x"), 0o644); !errors.Is(err, os.ErrExist) {
		t.Errorf("WriteFile over a symlink = %v, want ErrExist", err)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("symlink target written: %v", err)
	}
	// The temporary name was not ours, so it stays.
	if fi, err := os.Lstat(temp); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("symlink removed: %v", err)
	}
}

func TestRemoveFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 { // a missing file is already removed
		if err := RemoveFile(dir, "a"); err != nil {
			t.Fatal(err)
		}
	}
	if es := entries(t, dir); len(es) != 0 {
		t.Errorf("dir holds %q", es)
	}
}

// A removed CDI spec or config directory is gone when its parent is
// synced, and the error of that sync is returned.
func TestRemoveSyncsParent(t *testing.T) {
	old := syncDir
	t.Cleanup(func() { syncDir = old })
	for name, remove := range map[string]func(dir, name string) error{"RemoveFile": RemoveFile, "RemoveConfigDir": RemoveConfigDir} {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, testUID), 0o700); err != nil {
			t.Fatal(err)
		}
		var calls []string
		syncDir = func(d string) error {
			calls = append(calls, fmt.Sprintf("%s with %q", d, entries(t, d)))
			return syscall.EIO
		}
		if err := remove(dir, testUID); !errors.Is(err, syscall.EIO) {
			t.Errorf("%s = %v, want the sync's error", name, err)
		}
		if want := []string{dir + " with []"}; !slices.Equal(calls, want) {
			t.Errorf("%s: syncs %q, want %q", name, calls, want)
		}
	}
}

// syncDir calls fsync, which procfs refuses, and returns its error.
func TestSyncDir(t *testing.T) {
	dir := t.TempDir()
	for name, want := range map[string]error{dir: nil, "/proc": syscall.EINVAL, filepath.Join(dir, "none"): os.ErrNotExist} {
		if err := syncDir(name); !errors.Is(err, want) {
			t.Errorf("syncDir(%q) = %v, want %v", name, err, want)
		}
	}
}

// The bytes of a new file are synced before it gets its name; when that
// fails, no file is left.
func TestWriteFileSyncsBeforeRename(t *testing.T) {
	dir := t.TempDir()
	old := fsync
	t.Cleanup(func() { fsync = old })
	fsync = func(f *os.File) error {
		if got, err := os.ReadFile(f.Name()); string(got) != "x\n" || filepath.Base(f.Name()) == EndpointName {
			t.Errorf("synced %s with %q, %v; want a temporary file with the bytes", f.Name(), got, err)
		}
		return syscall.EIO
	}
	if _, err := WriteFile(discard, dir, EndpointName, EndpointName, []byte("x\n"), EndpointMode); !errors.Is(err, syscall.EIO) {
		t.Errorf("WriteFile = %v, want the sync's error", err)
	}
	if es := entries(t, dir); len(es) != 0 {
		t.Errorf("dir holds %q", es)
	}
}

func TestWriteFileEvents(t *testing.T) {
	dir := t.TempDir()
	var log bytes.Buffer
	rec := events.New(&log, "", 0, func() (int64, int64) { return 0, 0 })
	if _, err := WriteFile(rec, dir, EndpointName, EndpointName, []byte("x\n"), EndpointMode); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, EndpointName)
	want := []string{
		`"kind":"rename","data":{"path":"` + path + `"}`,
		`"kind":"dir-fsync","data":{"dir":"` + dir + `"}`,
		// sha256 of "x\n"
		`"kind":"read-back","data":{"path":"` + path + `","sha256":"73cb3858a687a8494ca3323053016282f3dad39d42cf62ca4e79dda2aac7d9ac"}`,
	}
	lines := strings.Split(strings.TrimSuffix(log.String(), "\n"), "\n")
	if len(lines) != len(want) {
		t.Fatalf("events\n%s\nwant %d", log.String(), len(want))
	}
	for i, w := range want {
		if !strings.Contains(lines[i], w) {
			t.Errorf("event %d is %s, want %s", i+1, lines[i], w)
		}
	}
}

// A file that holds the stored bytes stays: a relay has it mounted. One
// that holds other bytes is replaced, and both SHA-256 are recorded.
func TestWriteFileKeepsSameBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, EndpointName)
	if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := lstatFile(t, path)
	var log bytes.Buffer
	rec := events.New(&log, "", 0, func() (int64, int64) { return 0, 0 })
	if _, err := WriteFile(rec, dir, EndpointName, EndpointName, []byte("x\n"), EndpointMode); err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, lstatFile(t, path)) || strings.Contains(log.String(), "rename") {
		t.Errorf("same bytes written again; events\n%s", log.String())
	}
	log.Reset()
	if _, err := WriteFile(rec, dir, EndpointName, EndpointName, []byte("y\n"), EndpointMode); err != nil {
		t.Fatal(err)
	}
	// sha256 of "x\n" and "y\n"
	want := `"kind":"differs","data":{"found":"73cb3858a687a8494ca3323053016282f3dad39d42cf62ca4e79dda2aac7d9ac",` +
		`"path":"` + path + `","stored":"3bb2abb69ebb27fbfe63c7639624c6ec5e331b841a5bc8c3ebc10b9285e90877"}`
	if got, _ := os.ReadFile(path); string(got) != "y\n" || !strings.Contains(log.String(), want) {
		t.Errorf("file %q; events\n%s\nwant %s", got, log.String(), want)
	}
}

// A retry after a failed directory sync finds the bytes in place; it syncs
// the directory before it reports them written, and keeps the file.
func TestWriteFileRetrySyncsDir(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, EndpointName)
	failed := errors.New("sync failed")
	syncs := 0
	old := syncDir
	syncDir = func(string) error { syncs++; return failed }
	t.Cleanup(func() { syncDir = old })
	if _, err := WriteFile(discard, dir, EndpointName, EndpointName, []byte("x\n"), EndpointMode); !errors.Is(err, failed) {
		t.Fatalf("first call = %v, want %v", err, failed)
	}
	before := lstatFile(t, path)
	if _, err := WriteFile(discard, dir, EndpointName, EndpointName, []byte("x\n"), EndpointMode); !errors.Is(err, failed) || syncs != 2 {
		t.Errorf("retry while the sync fails = %v after %d syncs, want %v after 2", err, syncs, failed)
	}
	syncDir = func(d string) error { syncs++; return old(d) }
	if _, err := WriteFile(discard, dir, EndpointName, EndpointName, []byte("x\n"), EndpointMode); err != nil || syncs != 3 {
		t.Errorf("retry = %v after %d syncs, want nil after 3", err, syncs)
	}
	if !os.SameFile(before, lstatFile(t, path)) {
		t.Error("the retry replaced the file")
	}
}

func lstatFile(t *testing.T, path string) os.FileInfo {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

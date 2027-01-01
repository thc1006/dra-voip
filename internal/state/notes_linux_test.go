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
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A file on tmpfs that cannot be read is an error, not a missing note.
func TestNotesUnreadable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, testRecord)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := MirrorAhead(dir, testRecord, testGen); err == nil {
		t.Error("read the mirror of a directory")
	}
	if _, err := LostCommitNoted(path, testBootID); err == nil {
		t.Error("read the lost commit of a directory")
	}
	if _, err := Unstored(path, testBootID); err == nil {
		t.Error("read the unstored quarantines of a directory")
	}
}

// Each file on tmpfs returns the error of its write and of its rename.
func TestNotesReturnErrors(t *testing.T) {
	for name, note := range map[string]func(path string) error{
		"commit error": func(p string) error { return NoteCommitError(p, testBootID, &CommitError{TxID: 7}, testNow) },
		"lost commit":  func(p string) error { return NoteLostCommit(p, testBootID) },
		"unstored": func(p string) error {
			return NoteUnstored(p, testBootID, map[string]string{testDevice: "ForeignSocket"})
		},
		"exclusion": func(p string) error { _, err := NoteExclusion(p, testBootID, testNow); return err },
		"mirror":    func(p string) error { return WriteMirror(filepath.Dir(p), filepath.Base(p), testGen) },
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, testRecord)
		if err := note(path); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if err := note(filepath.Join(dir, "none", testRecord)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s in no directory: %v", name, err)
		}
		// The rename fails on a directory, and the write on one at its path.
		if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o700)); err != nil {
			t.Fatal(err)
		}
		if err := note(path); err == nil {
			t.Errorf("%s: no error with a directory at its path", name)
		}
	}
}

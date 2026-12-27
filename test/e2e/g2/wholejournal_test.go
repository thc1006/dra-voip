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

package g2

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
)

// writeJournal makes a gate's journal of records at path, at its full
// size but with holes.
func writeJournal(t *testing.T, path string, records ...journal.Record) {
	t.Helper()
	j, err := journal.Create(path, 1<<16)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Reserve(len(records)); err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if err := j.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := j.Sync(); err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
	if err := os.Truncate(path, journal.Size); err != nil {
		t.Fatal(err)
	}
}

// journalCuts are what a read of a journal can leave that was cut after
// its records, after its first line, before any byte, or that failed.
var journalCuts = map[string]func(path string) error{
	"cut after its records": func(p string) error { return os.Truncate(p, 1<<16) },
	"only its first line":   func(p string) error { return os.Truncate(p, 16) },
	"empty":                 func(p string) error { return os.Truncate(p, 0) },
	"missing":               os.Remove,
}

// A journal that cannot be opened is named without its directory.
func TestWholeJournalNoPath(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "ng.journal")
	writeJournal(t, filepath.Join(dir, "real"))
	if err := os.Symlink("real", file); err != nil {
		t.Fatal(err)
	}
	if _, err := WholeJournal(file); err == nil || !strings.HasPrefix(err.Error(), "ng.journal") || strings.Contains(err.Error(), dir) {
		t.Errorf("WholeJournal of a link = %v, want an error without %s", err, dir)
	}
}

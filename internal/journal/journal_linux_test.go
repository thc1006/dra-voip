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

package journal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// records reads the records of the journal at path, which must start with
// magic and have only zeros after its last record.
func records(t *testing.T, path string) []Record {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(b, []byte(magic)) {
		t.Fatalf("journal starts %.20q, %v", b, err)
	}
	var rs []Record
	for b = b[len(magic):]; len(b) >= 4 && binary.BigEndian.Uint32(b) != 0; {
		r, n, err := readRecord(b)
		if err != nil {
			t.Fatalf("record %d: %v", len(rs)+1, err)
		}
		rs, b = append(rs, r), b[n:]
	}
	if len(bytes.Trim(b, "\x00")) != 0 {
		t.Fatal("bytes after the last record")
	}
	return rs
}

func TestJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j")
	j, err := Create(path, 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	if fi, err := os.Stat(path); err != nil || fi.Size() != 4096 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file %v, %v; want 4096 bytes, mode 0600", fi, err)
	}
	want := []Record{{Kind: Request, ID: "r1", CallID: "c1"}, {Kind: Unknown, ID: "r1"}, {Kind: Reply, ID: "r1", Result: "ok"}}
	for i := range want {
		if err := j.Append(want[i]); err != nil {
			t.Fatal(err)
		}
		want[i].Seq = uint64(i + 1)
	}
	if err := j.Sync(); err != nil {
		t.Fatal(err)
	}
	if got := records(t, path); !slices.Equal(got, want) {
		t.Errorf("journal holds %+v, want %+v", got, want)
	}
	// A record that does not fit is refused.
	for err == nil {
		err = j.Append(want[0])
	}
	if !errors.Is(err, ErrFull) {
		t.Errorf("append to a full journal: %v", err)
	}
	if _, err := Create(path, 4096); !errors.Is(err, fs.ErrExist) {
		t.Errorf("second Create: %v", err)
	}
}

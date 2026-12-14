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
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"
)

// fixtureFiles are the files of a state fixture directory, SHA256SUMS
// last.
var fixtureFiles = []string{DBName, "export.jsonl", "SHA256SUMS"}

// writeFixture writes the scenario to a new state.db in dir, its export
// and their SHA256SUMS.
func writeFixture(dir string) error {
	path := filepath.Join(dir, DBName)
	db, err := bolt.Open(path, 0o600, &bolt.Options{PageSize: 4096})
	if err != nil {
		return err
	}
	if err := errors.Join(db.Update(scenario), db.Close()); err != nil {
		return err
	}
	var export bytes.Buffer
	if err := Export(context.Background(), &export, path, testMeta.ProductUUID); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, fixtureFiles[1]), export.Bytes(), 0o644); err != nil {
		return err
	}
	var sums strings.Builder
	for _, name := range fixtureFiles[:2] {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(b), name)
	}
	return os.WriteFile(filepath.Join(dir, fixtureFiles[2]), []byte(sums.String()), 0o644)
}

// TestHeadFixture checks that this code exports what testdata/state/HEAD
// holds, whose state.db TestReleaseFixtures reads. bbolt writes nested
// buckets in map order, so a new state.db has other bytes each time; -update
// replaces the directory only when the export changes. A release copies the
// directory to its own name.
func TestHeadFixture(t *testing.T) {
	dir := t.TempDir()
	if err := writeFixture(dir); err != nil {
		t.Fatal(err)
	}
	head := filepath.Dir(goldenFile)
	got, err := os.ReadFile(filepath.Join(dir, fixtureFiles[1]))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := os.ReadFile(filepath.Join(head, fixtureFiles[1]))
	if *update && !bytes.Equal(got, want) {
		for _, name := range fixtureFiles {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err == nil {
				err = os.WriteFile(filepath.Join(head, name), b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		want = got
	}
	if !bytes.Equal(got, want) {
		t.Errorf("this code exports\n%s\nbut %s holds\n%s\nrerun with -update", got, filepath.Join(head, fixtureFiles[1]), want)
	}
}

// TestReleaseFixtures checks that this code reads the state.db of each
// fixture directory as the code that wrote it did: a usable database
// whose export, once migrated, equals the stored one.
func TestReleaseFixtures(t *testing.T) {
	dirs, err := filepath.Glob("testdata/state/*/SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	for _, sums := range dirs {
		dir := filepath.Dir(sums)
		if err := checkFixture(dir, t.TempDir()); err != nil {
			t.Errorf("%s: %v", dir, err)
		}
	}
}

// TestCheckFixtureRefuses checks that checkFixture refuses a changed
// fixture.
func TestCheckFixtureRefuses(t *testing.T) {
	for _, c := range []struct {
		name, file string
		change     func([]byte) []byte
		resum      bool
		want       string
	}{
		{"export changed", "export.jsonl", func(b []byte) []byte { return bytes.Replace(b, []byte(`"verdict":0`), []byte(`"verdict":1`), 1) }, false, "SHA256SUMS lists"},
		{"export changed and summed", "export.jsonl", func(b []byte) []byte { return append(b, '\n') }, true, "the export after migration differs"},
		{"state.db changed and summed", DBName, func(b []byte) []byte { return bytes.Replace(b, []byte("lab.10.77.0.11"), []byte("lab.10.77.0.19"), 1) }, true, "verify: {Verdict:corrupt"},
		{"SHA256SUMS without its first line", "SHA256SUMS", func(b []byte) []byte { _, rest, _ := bytes.Cut(b, []byte("\n")); return rest }, false, `SHA256SUMS lists ["export.jsonl"]`},
	} {
		dir := t.TempDir()
		if err := writeFixture(dir); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, c.file))
		if err != nil {
			t.Fatal(err)
		}
		changed := c.change(b)
		if bytes.Equal(changed, b) {
			t.Fatalf("%s: nothing changed", c.name)
		}
		if err := os.WriteFile(filepath.Join(dir, c.file), changed, 0o644); err != nil {
			t.Fatal(err)
		}
		if c.resum {
			sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
			if err != nil {
				t.Fatal(err)
			}
			sums = bytes.Replace(sums, fmt.Appendf(nil, "%x", sha256.Sum256(b)), fmt.Appendf(nil, "%x", sha256.Sum256(changed)), 1)
			if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), sums, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := checkFixture(dir, t.TempDir()); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: checkFixture = %v, want an error with %q", c.name, err, c.want)
		}
	}
}

// checkFixture checks the fixture directory dir on a copy of its
// state.db in work.
func checkFixture(dir, work string) error {
	sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		return err
	}
	var listed []string
	for line := range strings.Lines(string(sums)) {
		sum, name, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "  ")
		if !ok {
			return fmt.Errorf("SHA256SUMS line %q", line)
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(b)); got != sum {
			return fmt.Errorf("%s has sha256 %s, SHA256SUMS lists %s", name, got, sum)
		}
		listed = append(listed, name)
	}
	if !slices.Equal(listed, fixtureFiles[:2]) {
		return fmt.Errorf("SHA256SUMS lists %q, not %q", listed, fixtureFiles[:2])
	}
	b, err := os.ReadFile(filepath.Join(dir, DBName))
	if err != nil {
		return err
	}
	// OpenDB wants a file of this user with mode 0600.
	path := filepath.Join(work, DBName)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return err
	}
	db, err := OpenDB(path)
	if err != nil {
		return err
	}
	var m Meta
	err = db.View(func(tx *bolt.Tx) (err error) { m, err = readMeta(tx); return err })
	if err == nil {
		err = Migrate(db, 1)
	}
	if err := errors.Join(err, db.Close()); err != nil {
		return err
	}
	if r := Verify(context.Background(), path, m.ProductUUID, 0); r.Verdict != 0 {
		return fmt.Errorf("verify: %+v", r)
	}
	var got bytes.Buffer
	if err := Export(context.Background(), &got, path, m.ProductUUID); err != nil {
		return err
	}
	want, err := os.ReadFile(filepath.Join(dir, fixtureFiles[1]))
	if err != nil {
		return err
	}
	if !bytes.Equal(got.Bytes(), want) {
		return fmt.Errorf("the export after migration differs from %s:\n%s", fixtureFiles[1], got.Bytes())
	}
	return nil
}

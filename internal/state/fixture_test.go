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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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
	db, err := bolt.Open(filepath.Join(dir, DBName), 0o600, &bolt.Options{PageSize: 4096})
	if err != nil {
		return err
	}
	if err := errors.Join(db.Update(scenario), db.Close()); err != nil {
		return err
	}
	return exportFixture(dir)
}

// exportFixture writes the export of dir's state.db and their SHA256SUMS.
func exportFixture(dir string) error {
	var export bytes.Buffer
	if err := Export(context.Background(), &export, filepath.Join(dir, DBName), testMeta.ProductUUID); err != nil {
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

// TestHeadFixtureCovers checks that testdata/state/HEAD, which each release
// keeps, holds a block in every state, an intent of every kind and more
// than one chunk of writeIDs.
func TestHeadFixtureCovers(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(filepath.Dir(goldenFile), fixtureFiles[1]))
	if err != nil {
		t.Fatal(err)
	}
	var states, kinds []string
	chunks := 0
	for l := range strings.Lines(string(b)) {
		var v struct {
			Kind    Kind
			Decoded struct{ State, Kind string }
		}
		if err := json.Unmarshal([]byte(l), &v); err != nil {
			t.Fatal(err)
		}
		switch v.Kind {
		case KindBlock:
			states = append(states, v.Decoded.State)
		case KindIntent:
			kinds = append(kinds, v.Decoded.Kind)
		case KindWID:
			chunks++
		}
	}
	for _, c := range []struct {
		what      string
		got, want []string
	}{
		{"block states", states, BlockStates},
		{"intent kinds", kinds, IntentKinds},
	} {
		slices.Sort(c.got)
		if want := slices.Sorted(slices.Values(c.want)); !slices.Equal(c.got, want) {
			t.Errorf("%s: got %q, want %q", c.what, c.got, want)
		}
	}
	if chunks < 2 {
		t.Errorf("%d chunks of writeIDs, want 2 or more", chunks)
	}
}

// migratedDir holds <fixture>.export.jsonl, the export after Migrate.
const migratedDir = "testdata/state/migrated"

// TestReleaseFixtures checks that this code reads the state.db of each
// fixture directory as the code that wrote it did: a usable database
// whose export, once migrated, equals the stored one, or the one in
// migratedDir. schema2 is HEAD as the last code of schema 2 wrote it,
// before any release. It leaves each migrated state.db in
// $DRAVOIP_MIGRATED_DIR/<fixture>/ when that is set, for the release's
// own binary to read.
func TestReleaseFixtures(t *testing.T) {
	dirs, err := filepath.Glob("testdata/state/*/SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	for _, sums := range dirs {
		dir := filepath.Dir(sums)
		migrated := filepath.Join(migratedDir, filepath.Base(dir)+".export.jsonl")
		work := t.TempDir()
		if keep := os.Getenv("DRAVOIP_MIGRATED_DIR"); keep != "" {
			work = filepath.Join(keep, filepath.Base(dir))
			if err := os.MkdirAll(work, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := checkFixture(dir, work, migrated, *update); err != nil {
			t.Errorf("%s: %v", dir, err)
		}
	}
	// -update does not remove the export of a fixture that is gone.
	exports, err := filepath.Glob(filepath.Join(migratedDir, "*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range exports {
		name := strings.TrimSuffix(filepath.Base(e), ".export.jsonl")
		if !slices.Contains(dirs, filepath.Join("testdata/state", name, "SHA256SUMS")) {
			t.Errorf("%s has no fixture: remove it", e)
		}
	}
}

// TestReleaseFixturesKeepMigrated checks that TestReleaseFixtures leaves
// each fixture's migrated state.db in $DRAVOIP_MIGRATED_DIR, where
// state-compat.sh gives it to the previous release's binary.
func TestReleaseFixturesKeepMigrated(t *testing.T) {
	keep := t.TempDir()
	t.Setenv("DRAVOIP_MIGRATED_DIR", keep)
	TestReleaseFixtures(t)
	dirs, err := filepath.Glob("testdata/state/*/SHA256SUMS")
	if err != nil || len(dirs) == 0 {
		t.Fatalf("fixtures %q: %v", dirs, err)
	}
	for _, sums := range dirs {
		path := filepath.Join(keep, filepath.Base(filepath.Dir(sums)), DBName)
		db, err := bolt.Open(path, 0o600, &bolt.Options{ReadOnly: true})
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		var m Meta
		err = db.View(func(tx *bolt.Tx) (err error) { m, err = readMeta(tx); return err })
		if err := errors.Join(err, db.Close()); err != nil || m.Schema != TargetSchema {
			t.Errorf("%s: schema %d, %v; want %d", path, m.Schema, err, TargetSchema)
		}
	}
}

// TestCheckFixtureMigrated checks a fixture that Migrate changes, one of
// schema 1: its export after the migration must equal the migrated one.
func TestCheckFixtureMigrated(t *testing.T) {
	dir := t.TempDir()
	if err := writeFixture(dir); err != nil {
		t.Fatal(err)
	}
	db, err := bolt.Open(filepath.Join(dir, DBName), 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	old := testMeta
	old.Schema, old.WriterMaxSchema = 1, 1
	err = db.Update(func(tx *bolt.Tx) error { return putMeta(tx, old) })
	if err := errors.Join(err, db.Close(), exportFixture(dir)); err != nil {
		t.Fatal(err)
	}
	migrated := filepath.Join(t.TempDir(), "migrated", "old.export.jsonl")
	if err := checkFixture(dir, t.TempDir(), migrated, false); err == nil || !strings.Contains(err.Error(), "the export after migration differs from export.jsonl") {
		t.Errorf("no migrated export: checkFixture = %v, want a difference from export.jsonl", err)
	}
	if err := checkFixture(dir, t.TempDir(), migrated, true); err != nil {
		t.Fatalf("writing the migrated export: %v", err)
	}
	if err := checkFixture(dir, t.TempDir(), migrated, false); err != nil {
		t.Errorf("with the migrated export: checkFixture = %v", err)
	}
	b, err := os.ReadFile(migrated)
	if err != nil || !bytes.Contains(b, fmt.Appendf(nil, `"schema":%d`, TargetSchema)) {
		t.Fatalf("migrated export %q, %v; want schema %d", b, err, TargetSchema)
	}
	if err := os.WriteFile(migrated, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkFixture(dir, t.TempDir(), migrated, false); err == nil || !strings.Contains(err.Error(), "differs from "+migrated) {
		t.Errorf("another migrated export: checkFixture = %v, want a difference from it", err)
	}
}

// TestCheckFixtureVerifiesFirst checks that checkFixture verifies a
// fixture before it migrates it, as a start does: once a release of
// schema 2 is tagged, the schema 2 fixture skips a transitional release.
func TestCheckFixtureVerifiesFirst(t *testing.T) {
	defer func(s uint32) { firstReleaseSchema = s }(firstReleaseSchema)
	firstReleaseSchema = 2
	err := checkFixture("testdata/state/schema2", t.TempDir(), "testdata/state/migrated/schema2.export.jsonl", false)
	if err == nil || !strings.Contains(err.Error(), "skips a transitional release") {
		t.Errorf("checkFixture = %v, want it refused for a skipped transitional release", err)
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
		{"state.db changed and summed", DBName, func(b []byte) []byte { return bytes.Replace(b, []byte("lab.10.77.0.11"), []byte("lab.10.77.0.19"), 1) }, true, "verify before Migrate: {Verdict:corrupt"},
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
		if err := checkFixture(dir, t.TempDir(), filepath.Join(dir, "none"), false); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: checkFixture = %v, want an error with %q", c.name, err, c.want)
		}
	}
}

// checkFixture checks the fixture directory dir on a copy of its
// state.db in work. Its export after the migration must equal the file
// migrated, or without one its own export. With write, a migration that
// changes the export writes migrated.
func checkFixture(dir, work, migrated string, write bool) error {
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
	if err := errors.Join(err, db.Close()); err != nil {
		return err
	}
	// A start verifies the file before it migrates it.
	if r := verifyFile(path, m.ProductUUID, 0); r.Verdict != 0 {
		return fmt.Errorf("verify before Migrate: %+v", r)
	}
	if db, err = OpenDB(path); err != nil {
		return err
	}
	if err := errors.Join(Migrate(db, 1), db.Close()); err != nil {
		return err
	}
	if r := Verify(context.Background(), path, m.ProductUUID, 0); r.Verdict != 0 {
		return fmt.Errorf("verify: %+v", r)
	}
	var got bytes.Buffer
	if err := Export(context.Background(), &got, path, m.ProductUUID); err != nil {
		return err
	}
	name := filepath.Join(dir, fixtureFiles[1])
	want, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	if write && !bytes.Equal(got.Bytes(), want) {
		if err := os.MkdirAll(filepath.Dir(migrated), 0o755); err != nil {
			return err
		}
		return os.WriteFile(migrated, got.Bytes(), 0o644)
	}
	if b, err := os.ReadFile(migrated); err == nil {
		name, want = migrated, b
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if !bytes.Equal(got.Bytes(), want) {
		return fmt.Errorf("the export after migration differs from %s:\n%s", strings.TrimPrefix(name, dir+"/"), got.Bytes())
	}
	return nil
}

// releaseSchema is the lowest schema of the release fixtures root/v*, and
// TargetSchema without one.
func releaseSchema(root string) (uint32, error) {
	exports, err := filepath.Glob(filepath.Join(root, "v*", "export.jsonl"))
	lowest := uint32(TargetSchema)
	for _, name := range exports {
		b, err := os.ReadFile(name)
		if err != nil {
			return 0, err
		}
		line, _, _ := bytes.Cut(b, []byte("\n"))
		var head exportHead
		if err := json.Unmarshal(line, &head); err != nil {
			return 0, fmt.Errorf("%s: %w", name, err)
		}
		lowest = min(lowest, head.Verify.Schema)
	}
	return lowest, err
}

// TestFirstReleaseSchema checks that firstReleaseSchema is the target
// schema until a release leaves its fixture in testdata/state, and the
// oldest release's schema from then on. A schema change that leaves the
// number behind fails here.
func TestFirstReleaseSchema(t *testing.T) {
	if want, err := releaseSchema("testdata/state"); err != nil || firstReleaseSchema != want {
		t.Errorf("firstReleaseSchema = %d, the fixtures of testdata/state give %d, %v", firstReleaseSchema, want, err)
	}
	root := t.TempDir()
	for name, schema := range map[string]uint32{"v0.1.0": TargetSchema - 1, "v0.2.0": TargetSchema, "HEAD": 0} {
		head := fmt.Sprintf(`{"verify":{"schema":%d}}`+"\n{}\n", schema)
		if err := errors.Join(os.Mkdir(filepath.Join(root, name), 0o755), os.WriteFile(filepath.Join(root, name, "export.jsonl"), []byte(head), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := releaseSchema(root); got != TargetSchema-1 || err != nil {
		t.Errorf("releaseSchema of releases of schemas %d and %d = %d, %v; want the older", TargetSchema-1, TargetSchema, got, err)
	}
}

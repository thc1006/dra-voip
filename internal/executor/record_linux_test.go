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

package executor

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func open(t *testing.T) *Executor {
	t.Helper()
	e, err := Open(t.TempDir(), nil, nil, Kube{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

// store saves r as e's record under its lock, as the executor does.
func store(t *testing.T, e *Executor, r Record) {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.save(r); err != nil {
		t.Fatal(err)
	}
}

func TestRecordRoundTrip(t *testing.T) {
	e := open(t)
	want := Record{Term: 3, Incarnation: "tok-1", Sets: map[int32]Applied{7: {Term: 3, Revision: 9, Content: "c"}}}
	for _, term := range []int64{3, 4} {
		want.Term = term
		store(t, e, want)
		got, err := e.Load()
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("Load at term %d: %+v, %v; want %+v", term, got, err, want)
		}
	}
	// No temporary file is left beside the record and the lock.
	names, err := os.ReadDir(e.dir)
	if err != nil || len(names) != 2 {
		t.Errorf("directory holds %v, %v; want lock and %s", names, err, recordFile)
	}
}

func TestRecordLost(t *testing.T) {
	for name, data := range map[string][]byte{"missing": nil, "not JSON": []byte("{"), "wrong type": []byte(`{"term":"x"}`)} {
		e := open(t)
		if data != nil {
			if err := os.WriteFile(filepath.Join(e.dir, recordFile), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if r, err := e.Load(); !errors.Is(err, ErrRecordLost) {
			t.Errorf("%s: Load %+v, %v; want ErrRecordLost", name, r, err)
		}
	}
}

func TestSaveReplacesFile(t *testing.T) {
	e := open(t)
	name := filepath.Join(e.dir, recordFile)
	var files []os.FileInfo
	for term := range int64(2) {
		store(t, e, Record{Term: term})
		fi, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, fi)
	}
	// A rename puts a new file in place; a write in place keeps the inode.
	if os.SameFile(files[0], files[1]) {
		t.Error("the second Save wrote into the first file")
	}
	// Executors of other charts run as other users and read it.
	if m := files[1].Mode().Perm(); m != 0o644 {
		t.Errorf("the record has mode %o, want 644", m)
	}
}

// A record that cannot take the place of the old one is an error, and
// leaves no temporary file.
func TestSaveNotRenamed(t *testing.T) {
	e := open(t)
	if err := os.Mkdir(filepath.Join(e.dir, recordFile), 0o700); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	err := e.save(Record{Term: 3})
	e.mu.Unlock()
	tmps, _ := filepath.Glob(filepath.Join(e.dir, "*.tmp"))
	if err == nil || len(tmps) != 0 {
		t.Errorf("save: %v, temporary files %q; want an error and none", err, tmps)
	}
}

func TestLoadRemovesTemporaryFile(t *testing.T) {
	e := open(t)
	tmp := filepath.Join(e.dir, recordFile+".123.tmp")
	if err := os.WriteFile(tmp, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Load(); !errors.Is(err, ErrRecordLost) {
		t.Errorf("Load: %v, want ErrRecordLost", err)
	}
	if _, err := os.Stat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s after Load: %v, want it removed", tmp, err)
	}

	// One that cannot be removed does not keep the record from being read.
	store(t, e, Record{Term: 3})
	if err := os.MkdirAll(filepath.Join(tmp, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if r, err := e.Load(); err != nil || r.Term != 3 {
		t.Errorf("Load with %s left: %+v, %v; want term 3", tmp, r, err)
	}
}

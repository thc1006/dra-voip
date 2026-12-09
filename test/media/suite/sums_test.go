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

package suite

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAppendSumsOnlyAppends(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "r1/run.json", "a")
	writeFile(t, dir, "r2/run.json", "b")
	if err := AppendSums(dir, "r1/run.json"); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(filepath.Join(dir, SumsFile))
	if err := AppendSums(dir, "r1/run.json", "r2/run.json"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, SumsFile))
	want := string(first) + "3e23e8160039594a33894f6564e1b1348bbd7a0088d42c4acb73eeaed59c009d  r2/run.json\n"
	if string(got) != want {
		t.Errorf("SHA256SUMS = %q, want %q", got, want)
	}
}

func TestAppendSumsRefusesChangedFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "r1/run.json", "a")
	if err := AppendSums(dir, "r1/run.json"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, SumsFile))
	writeFile(t, dir, "r1/run.json", "changed")
	err := AppendSums(dir, "r1/run.json")
	after, _ := os.ReadFile(filepath.Join(dir, SumsFile))
	if err == nil || string(after) != string(before) {
		t.Errorf("AppendSums of a changed file = %v, SHA256SUMS %q; want an error and %q", err, after, before)
	}
}

func TestAppendSumsRefusesOutsidePath(t *testing.T) {
	dir := t.TempDir()
	err := AppendSums(dir, "../x")
	if err == nil || !strings.Contains(err.Error(), "not a path inside") {
		t.Errorf("AppendSums(../x) = %v, want an error", err)
	}
}

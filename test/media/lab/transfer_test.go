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

package lab

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// tree writes files, by relative path, under a new directory.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

var testFiles = map[string]string{"labctl": "bin\n", "ua-a/out/rec.wav": "RIFF", "ua-a/out/a.txt": "", "z/1.log": "1\n"}

func checkManifest(t *testing.T, m Manifest) {
	t.Helper()
	var rels []string
	for _, f := range m {
		rels = append(rels, f.Rel)
		want := testFiles[f.Rel]
		sum := sha256Hex([]byte(want))
		if f.Size != int64(len(want)) || f.SHA256 != sum {
			t.Errorf("%s: size %d sha256 %s, want %d %s", f.Rel, f.Size, f.SHA256, len(want), sum)
		}
	}
	if want := []string{"labctl", "ua-a/out/a.txt", "ua-a/out/rec.wav", "z/1.log"}; !slices.Equal(rels, want) {
		t.Errorf("files %q, want %q", rels, want)
	}
}

func TestLocalManifest(t *testing.T) {
	m, err := LocalManifest(tree(t, testFiles))
	if err != nil {
		t.Fatal(err)
	}
	checkManifest(t, m)
	// WalkDir does not follow a symlink as its root and lists a file root
	// alone: both would give an empty manifest.
	dir := tree(t, testFiles)
	root := t.TempDir()
	if err := os.Symlink(dir, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{"symlink root": filepath.Join(root, "link"), "file root": filepath.Join(dir, "labctl"), "missing root": filepath.Join(root, "none")} {
		if m, err := LocalManifest(p); err == nil {
			t.Errorf("%s gave %v", name, m)
		}
	}
	for name, setup := range map[string]func(dir string) error{
		"symlink":       func(dir string) error { return os.Symlink("labctl", filepath.Join(dir, "link")) },
		"dir symlink":   func(dir string) error { return os.Symlink("z", filepath.Join(dir, "zz")) },
		"fifo":          func(dir string) error { return exec.Command("mkfifo", filepath.Join(dir, "fifo")).Run() },
		"uppercase":     func(dir string) error { return os.WriteFile(filepath.Join(dir, "Rec.wav"), nil, 0o644) },
		"space":         func(dir string) error { return os.WriteFile(filepath.Join(dir, "a b"), nil, 0o644) },
		"leading dot":   func(dir string) error { return os.WriteFile(filepath.Join(dir, ".hidden"), nil, 0o644) },
		"bad directory": func(dir string) error { return os.Mkdir(filepath.Join(dir, "Out"), 0o755) },
		"empty dir":     func(dir string) error { return os.Mkdir(filepath.Join(dir, "empty"), 0o755) },
		"nested empty":  func(dir string) error { return os.Mkdir(filepath.Join(dir, "z", "empty"), 0o755) },
	} {
		dir := tree(t, testFiles)
		if err := setup(dir); err != nil {
			t.Fatal(err)
		}
		if _, err := LocalManifest(dir); err == nil {
			t.Errorf("%s did not fail", name)
		}
	}
}

func TestCheckRel(t *testing.T) {
	for _, rel := range []string{"labctl", "ua-a/out/rec.wav", "z/1.log", "a_b.c-d"} {
		if err := checkRel(rel); err != nil {
			t.Errorf("checkRel(%q): %v", rel, err)
		}
	}
	for _, rel := range []string{"", "Rec.wav", "a b", ".hidden", "a/../b", "a//b", "/a", "a/", "-x", "ua-a/Out/rec.wav"} {
		if err := checkRel(rel); err == nil {
			t.Errorf("checkRel(%q) did not fail", rel)
		}
	}
}

func TestCheckNoEmptyDir(t *testing.T) {
	m := Manifest{{Rel: "labctl"}, {Rel: "ua-a/out/rec.wav"}}
	if err := checkNoEmptyDir([]string{"ua-a", "ua-a/out"}, m); err != nil {
		t.Error(err)
	}
	for _, dirs := range [][]string{{"z"}, {"ua-a", "ua-a/in"}, {"ua"}, {"labctl"}} {
		if err := checkNoEmptyDir(dirs, m); err == nil {
			t.Errorf("directories %q did not fail", dirs)
		}
	}
}

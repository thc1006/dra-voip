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
	"context"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// loopback runs ssh argvs' remote commands with the local sh, as if this
// machine were the remote host.
func loopback(t *testing.T) Exec {
	local := LocalExec()
	return func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if argv[0] == "ssh" {
			return local(ctx, []string{"sh", "-c", argv[len(argv)-1]}, stdin)
		}
		t.Fatalf("loopback cannot run %q", argv)
		return nil, nil, nil
	}
}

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

func TestRemoteManifest(t *testing.T) {
	s := testSSH(t)
	host := netip.MustParseAddr("10.78.0.21")
	dir := tree(t, testFiles)
	m, err := RemoteManifest(t.Context(), loopback(t), s, host, dir)
	if err != nil {
		t.Fatal(err)
	}
	checkManifest(t, m)
	if err := os.WriteFile(filepath.Join(dir, "a b"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoteManifest(t.Context(), loopback(t), s, host, dir); err == nil {
		t.Error("a remote name with a space did not fail")
	}
	_, err = RemoteManifest(t.Context(), loopback(t), s, host, filepath.Join(dir, "none"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing directory: %v, want fs.ErrNotExist", err)
	}
	closed := filepath.Join(t.TempDir(), "closed")
	if err := os.MkdirAll(filepath.Join(closed, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(closed, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	for name, p := range map[string]string{"a file": filepath.Join(dir, "labctl"), "under a closed directory": filepath.Join(closed, "out")} {
		if _, err := RemoteManifest(t.Context(), loopback(t), s, host, p); err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: %v, want an error other than fs.ErrNotExist", name, err)
		}
	}
	failing := func(context.Context, []string, []byte) ([]byte, []byte, error) {
		return nil, nil, &ExitError{Code: 255, Stderr: "Connection refused"}
	}
	_, err = RemoteManifest(t.Context(), failing, s, host, dir)
	if err == nil || errors.Is(err, fs.ErrNotExist) || !errors.Is(err, ErrTransport) {
		t.Errorf("failed ssh: %v, want ErrTransport and not fs.ErrNotExist", err)
	}
	for name, out := range map[string]string{
		"bad name":     "f 1 A\n" + strings.Repeat("0", 64) + "  ./A\n",
		"no hash":      "f 1 a\n",
		"extra hash":   strings.Repeat("0", 64) + "  ./a\n",
		"symlink":      "l 1 a\n",
		"bad size":     "f x a\n" + strings.Repeat("0", 64) + "  ./a\n",
		"garbage line": "f 1 a\nhello\n" + strings.Repeat("0", 64) + "  ./a\n",
		"empty dir":    "d 0 e\nf 1 a\n" + strings.Repeat("0", 64) + "  ./a\n",
		"nested empty": "d 0 e\nd 0 e/f\nf 1 e/a\n" + strings.Repeat("0", 64) + "  ./e/a\n",
	} {
		canned := func(context.Context, []string, []byte) ([]byte, []byte, error) { return []byte(out), nil, nil }
		if _, err := RemoteManifest(t.Context(), canned, s, host, "/x"); err == nil {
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

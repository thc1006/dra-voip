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

// fakeCopy is loopback plus scp done with cp, failing the scp numbered
// failAt (from 1), and logs every argv.
func fakeCopy(t *testing.T, log *[][]string, failAt int) Exec {
	ssh := loopback(t)
	n := 0
	return func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		*log = append(*log, argv)
		if argv[0] == "ssh" {
			return ssh(ctx, argv, stdin)
		}
		if n++; n == failAt {
			return nil, nil, &ExitError{Code: 1, Stderr: "scp failed"}
		}
		src, dst := argv[len(argv)-2], argv[len(argv)-1]
		for _, p := range []*string{&src, &dst} {
			if _, path, remote := strings.Cut(*p, "@10.78.0.21:"); remote {
				*p = path
			}
		}
		b, err := os.ReadFile(src)
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, os.WriteFile(dst, b, 0o644)
	}
}

var testHost = netip.MustParseAddr("10.78.0.21")

// fixedID makes pushes use the partial directory <remote>.partial-id.
func fixedID(t *testing.T) {
	saved := newTransferID
	newTransferID = func() (string, error) { return "id", nil }
	t.Cleanup(func() { newTransferID = saved })
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestPushFiles(t *testing.T) {
	fixedID(t)
	s, local, remote := testSSH(t), tree(t, testFiles), filepath.Join(t.TempDir(), "run")
	partial := remote + ".partial-id"
	var log [][]string
	m, err := PushFiles(t.Context(), fakeCopy(t, &log, 0), s, testHost, local, remote)
	if err != nil {
		t.Fatal(err)
	}
	checkManifest(t, m)
	if got, err := LocalManifest(remote); err != nil || !slices.Equal(got, m) {
		t.Errorf("final directory holds %v, %v", got, err)
	}
	if exists(partial) {
		t.Errorf("%s is left", partial)
	}
	// scp would expand a glob in the remote directory.
	for _, p := range []string{remote + "x/u*", remote + "x/[uz]"} {
		if _, err := PushFiles(t.Context(), fakeCopy(t, &log, 0), s, testHost, local, p); err == nil {
			t.Errorf("pushing to %q did not fail", p)
		}
	}
	last := func(argv []string) string { return argv[len(argv)-1] }
	if got := last(log[0]); !strings.Contains(got, `mkdir -- "$1"`) || !strings.HasSuffix(got, "'"+partial+"' '"+remote+"'") {
		t.Errorf("first command %s, want a check of %s and a mkdir of %s", got, remote, partial)
	}
	if got, want := last(log[1]), "'mkdir' '--' '"+partial+"/ua-a' '"+partial+"/ua-a/out' '"+partial+"/z'"; got != want {
		t.Errorf("second command %s, want %s", got, want)
	}
	if got := last(log[len(log)-1]); !strings.Contains(got, `mv -T -- "$1" "$2"`) || !strings.HasSuffix(got, "'"+partial+"' '"+remote+"'") {
		t.Errorf("last command %s, want a rename of %s to %s", got, partial, remote)
	}
	var dsts []string
	for _, argv := range log {
		if argv[0] == "scp" {
			if slices.Contains(argv, "-r") {
				t.Errorf("scp with -r: %q", argv)
			}
			dsts = append(dsts, last(argv))
		}
	}
	if want := []string{"dravoip@10.78.0.21:" + partial + "/labctl", "dravoip@10.78.0.21:" + partial + "/ua-a/out/a.txt",
		"dravoip@10.78.0.21:" + partial + "/ua-a/out/rec.wav", "dravoip@10.78.0.21:" + partial + "/z/1.log"}; !slices.Equal(dsts, want) {
		t.Errorf("scp destinations %q, want %q", dsts, want)
	}

	log = nil
	if _, err := PushFiles(t.Context(), fakeCopy(t, &log, 0), s, testHost, local, remote); err == nil || len(log) != 1 || exists(partial) {
		t.Errorf("pushing to an existing directory: %v after %d commands, partial left %v", err, len(log), exists(partial))
	}
	empty := t.TempDir()
	if _, err := PushFiles(t.Context(), fakeCopy(t, &log, 0), s, testHost, empty, remote+"2"); err == nil {
		t.Error("pushing an empty directory did not fail")
	}

	run3 := filepath.Join(filepath.Dir(remote), "run3")
	extra := func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if argv[0] == "scp" {
			_ = os.WriteFile(run3+".partial-id/extra", nil, 0o644)
		}
		return fakeCopy(t, &log, 0)(ctx, argv, stdin)
	}
	_, err = PushFiles(t.Context(), extra, s, testHost, local, run3)
	if err == nil || exists(run3) || exists(run3+".partial-id") {
		t.Errorf("an extra remote file: %v, final directory made %v, partial left %v", err, exists(run3), exists(run3+".partial-id"))
	}

	run4 := filepath.Join(filepath.Dir(remote), "run4")
	late := func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if argv[0] == "ssh" && strings.Contains(last(argv), "mv -T") {
			_ = os.Mkdir(run4, 0o755)
		}
		return fakeCopy(t, &log, 0)(ctx, argv, stdin)
	}
	_, err = PushFiles(t.Context(), late, s, testHost, local, run4)
	if entries, _ := os.ReadDir(run4); err == nil || len(entries) != 0 || exists(run4+".partial-id") {
		t.Errorf("a final directory made before the rename: %v, it holds %d entries, partial left %v", err, len(entries), exists(run4+".partial-id"))
	}
}

func TestPushFilesPartial(t *testing.T) {
	fixedID(t)
	local, remote := tree(t, testFiles), filepath.Join(t.TempDir(), "run")
	partial := remote + ".partial-id"
	var log [][]string
	_, err := PushFiles(t.Context(), fakeCopy(t, &log, 2), testSSH(t), testHost, local, remote)
	if err == nil || !strings.Contains(err.Error(), "copying ua-a/out/a.txt: exit status 1: scp failed") || exists(partial) || exists(remote) {
		t.Errorf("err = %v, partial left %v; want the failed copy and neither %s nor %s", err, exists(partial), partial, remote)
	}

	// A push its context ends removes the partial directory too.
	ctx, cancel := context.WithCancel(t.Context())
	copied := fakeCopy(t, &log, 0)
	canceled := func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if argv[0] == "scp" {
			cancel()
			return nil, nil, ctx.Err()
		}
		return copied(ctx, argv, stdin)
	}
	if _, err := PushFiles(ctx, canceled, testSSH(t), testHost, local, remote); !errors.Is(err, context.Canceled) || exists(partial) {
		t.Errorf("canceled push: %v, partial left %v; want context.Canceled and no %s", err, exists(partial), partial)
	}

	// One it cannot remove is named.
	failed := fakeCopy(t, &log, 2)
	kept := func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if argv[0] == "ssh" && strings.HasPrefix(argv[len(argv)-1], "'rm' ") {
			return nil, nil, &ExitError{Code: 1, Stderr: "rm failed"}
		}
		return failed(ctx, argv, stdin)
	}
	if _, err := PushFiles(t.Context(), kept, testSSH(t), testHost, local, remote); err == nil || !strings.Contains(err.Error(), partial+" is left: exit status 1: rm failed") {
		t.Errorf("err = %v, want one naming %s", err, partial)
	}
}

func TestPullFiles(t *testing.T) {
	s, remote, local := testSSH(t), tree(t, testFiles), t.TempDir()
	var log [][]string
	m, err := PullFiles(t.Context(), fakeCopy(t, &log, 0), s, testHost, remote, local)
	if err != nil {
		t.Fatal(err)
	}
	checkManifest(t, m)
	if lm, err := LocalManifest(local); err != nil || !slices.Equal(lm, m) {
		t.Errorf("local manifest %v, %v", lm, err)
	}
	if _, err := PullFiles(t.Context(), fakeCopy(t, &log, 0), s, testHost, remote, local); err == nil {
		t.Error("pulling into a directory that is not empty did not fail")
	}
	if _, err := PullFiles(t.Context(), fakeCopy(t, &log, 0), s, testHost, remote, filepath.Join(local, "none")); err == nil {
		t.Error("pulling into a missing directory did not fail")
	}
	if fi, err := os.Stat(filepath.Join(local, "ua-a", "out")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("pulled subdirectory: %v, %v; want mode 0700", fi, err)
	}
	// scp would expand a glob in the remote directory.
	for _, p := range []string{remote + "/u*", remote + "/[uz]"} {
		if _, err := PullFiles(t.Context(), fakeCopy(t, &log, 0), s, testHost, p, t.TempDir()); err == nil {
			t.Errorf("pulling %q did not fail", p)
		}
	}
}

// TestTransferRealSCP runs the real scp against the local sftp-server, no
// network: files land at their final paths, never one level deeper.
func TestTransferRealSCP(t *testing.T) {
	var server string
	for _, p := range []string{"/usr/lib/openssh/sftp-server", "/usr/libexec/sftp-server", "/usr/lib/ssh/sftp-server"} {
		if _, err := os.Stat(p); err == nil {
			server = p
			break
		}
	}
	if server == "" {
		t.Fatal("no sftp-server; install openssh-sftp-server")
	}
	s := testSSH(t)
	ssh, local := loopback(t), LocalExec()
	e := func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if argv[0] == "scp" {
			argv = append([]string{"scp", "-D", server}, argv[1:]...)
			return local(ctx, argv, stdin)
		}
		return ssh(ctx, argv, stdin)
	}
	// Push to bin/COMMIT, which does not exist: no bin/COMMIT/bin.
	build := tree(t, map[string]string{"labctl": "bin\n"})
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := PushFiles(t.Context(), e, s, testHost, build, filepath.Join(root, "bin", "commit")); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "bin", "commit", "labctl")); err != nil || string(b) != "bin\n" {
		t.Errorf("pushed labctl: %q, %v", b, err)
	}
	if entries, err := os.ReadDir(filepath.Join(root, "bin")); err != nil || len(entries) != 1 {
		t.Errorf("bin holds %v, %v; want only commit", entries, err)
	}
	// Pull out into an ua-a/out that exists: no ua-a/out/out.
	vm := tree(t, map[string]string{"out/rec.wav": "RIFF"})
	run := t.TempDir()
	out := filepath.Join(run, "ua-a", "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := PullFiles(t.Context(), e, s, testHost, filepath.Join(vm, "out"), out); err != nil {
		t.Fatal(err)
	}
	if m, err := LocalManifest(run); err != nil || len(m) != 1 || m[0].Rel != "ua-a/out/rec.wav" {
		t.Errorf("pulled files %v, %v", m, err)
	}
	// An out with a stale file from an earlier round is refused, not mixed.
	if err := os.WriteFile(filepath.Join(out, "rec.wav"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "stale.wav"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PullFiles(t.Context(), e, s, testHost, filepath.Join(vm, "out"), out); err == nil {
		t.Error("pulling over an earlier round did not fail")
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

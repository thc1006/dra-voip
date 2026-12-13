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
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// FileEntry is one regular file of a transfer: its path relative to the
// transferred directory, with / between parts, its size and its SHA-256.
type FileEntry struct {
	Rel    string
	Size   int64
	SHA256 string
}

// Manifest lists the regular files of a directory, sorted by path byte by
// byte. Transfers compare the manifests of both ends, so a missing, extra
// or changed file shows. A directory below the top one with no file in it
// is an error, as the manifest would not show it.
type Manifest []FileEntry

var transferName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// checkRel refuses a relative path with a part that is not a plain name.
func checkRel(rel string) error {
	for part := range strings.SplitSeq(rel, "/") {
		if !transferName.MatchString(part) {
			return fmt.Errorf("transfer path %q has a part outside [a-z0-9][a-z0-9._-]*", rel)
		}
	}
	return nil
}

// checkNoEmptyDir refuses a directory of dirs, by relative path, that has
// no file of m under it.
func checkNoEmptyDir(dirs []string, m Manifest) error {
	for _, d := range dirs {
		if !slices.ContainsFunc(m, func(f FileEntry) bool { return strings.HasPrefix(f.Rel, d+"/") }) {
			return fmt.Errorf("transfer path %s is a directory without files", d)
		}
	}
	return nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// LocalManifest lists the files under dir, which must be a directory, not
// a symlink to one. Symlinks, anything that is not a directory or a regular
// file, and names outside [a-z0-9][a-z0-9._-]* are errors.
func LocalManifest(dir string) (Manifest, error) {
	if fi, err := os.Lstat(dir); err != nil {
		return nil, err
	} else if !fi.IsDir() {
		return nil, fmt.Errorf("transfer directory %s is not a directory", dir)
	}
	var m Manifest
	var dirs []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if err := checkRel(rel); err != nil {
			return err
		}
		switch {
		case d.IsDir():
			dirs = append(dirs, rel)
			return nil
		case !d.Type().IsRegular():
			return fmt.Errorf("transfer path %s is not a regular file", rel)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		m = append(m, FileEntry{rel, int64(len(b)), sha256Hex(b)})
		return nil
	})
	if err == nil {
		err = checkNoEmptyDir(dirs, m)
	}
	if err != nil {
		return nil, err
	}
	slices.SortFunc(m, func(a, b FileEntry) int { return strings.Compare(a.Rel, b.Rel) })
	return m, nil
}

// listDir is the remote command that lists dir: one "<type> <size> <path>"
// line per entry, then sha256sum of every regular file. Exit status 3 means
// that dir is not there, 6 that it is no directory and 4 that it could not
// be listed, which includes an ancestor that cannot be searched.
func listDir(dir string) []string {
	return []string{"sh", "-c", missing + `[ -d "$1" ] || exit 6
cd -- "$1" 2>/dev/null || exit 4
find . -mindepth 1 -printf '%y %s %P\n' || exit 4
find . -type f -exec sha256sum -- {} + || exit 4`, "sh", dir}
}

var hashLine = regexp.MustCompile(`^([0-9a-f]{64})  \./(.+)$`)

// RemoteManifest lists the files under dir on host, by the same rules as
// LocalManifest. A dir that is not there wraps fs.ErrNotExist; a failed
// ssh wraps ErrTransport.
func RemoteManifest(ctx context.Context, e Exec, s SSH, host netip.Addr, dir string) (Manifest, error) {
	argv, err := s.Argv(host, listDir(dir))
	if err != nil {
		return nil, err
	}
	out, _, err := e(ctx, argv, nil)
	if exit, ok := errors.AsType[*ExitError](err); ok && exit.Code == 3 {
		return nil, fmt.Errorf("%s on %s: %w", dir, host, fs.ErrNotExist)
	} else if ok && exit.Code == 6 {
		return nil, fmt.Errorf("%s on %s is not a directory", dir, host)
	} else if ok && exit.Code == 255 {
		return nil, fmt.Errorf("listing %s on %s: %w: %s", dir, host, ErrTransport, strings.TrimSpace(exit.Stderr))
	} else if err != nil {
		return nil, fmt.Errorf("listing %s on %s: %w", dir, host, err)
	}
	var m Manifest
	var dirs []string
	hashes := map[string]string{}
	for line := range strings.Lines(string(out)) {
		line = strings.TrimSuffix(line, "\n")
		if h := hashLine.FindStringSubmatch(line); h != nil {
			if _, dup := hashes[h[2]]; dup {
				return nil, fmt.Errorf("listing %s on %s: two hashes of %s", dir, host, h[2])
			}
			hashes[h[2]] = h[1]
			continue
		}
		f := strings.SplitN(line, " ", 3)
		if len(f) != 3 {
			return nil, fmt.Errorf("listing %s on %s: bad line %q", dir, host, line)
		}
		if err := checkRel(f[2]); err != nil {
			return nil, err
		}
		size, err := strconv.ParseInt(f[1], 10, 64)
		switch {
		case err != nil:
			return nil, fmt.Errorf("listing %s on %s: bad size in %q", dir, host, line)
		case f[0] == "f":
			m = append(m, FileEntry{Rel: f[2], Size: size})
		case f[0] == "d":
			dirs = append(dirs, f[2])
		default:
			return nil, fmt.Errorf("transfer path %s on %s is not a regular file", f[2], host)
		}
	}
	if len(hashes) != len(m) {
		return nil, fmt.Errorf("listing %s on %s: %d files but %d hashes", dir, host, len(m), len(hashes))
	}
	for i := range m {
		if m[i].SHA256 = hashes[m[i].Rel]; m[i].SHA256 == "" {
			return nil, fmt.Errorf("listing %s on %s: no hash of %s", dir, host, m[i].Rel)
		}
	}
	if err := checkNoEmptyDir(dirs, m); err != nil {
		return nil, fmt.Errorf("listing %s on %s: %w", dir, host, err)
	}
	slices.SortFunc(m, func(a, b FileEntry) int { return strings.Compare(a.Rel, b.Rel) })
	return m, nil
}

// newTransferID names the partial directory of a push; tests replace it.
var newTransferID = func() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// teardownTimeout bounds the removal of a failed push's partial directory.
const teardownTimeout = 2 * time.Minute

// freeThen is a remote command that exits 3 when "$2" exists, a dangling
// symlink too, and runs the rest otherwise.
const freeThen = `if [ -e "$2" ] || [ -L "$2" ]; then exit 3; fi; `

// PushFiles copies the files under localDir, at least one, to remoteDir on
// host, which must not exist. It first makes <remoteDir>.partial-<id> next
// to it and copies each file there to its final path with its own scp.
// Only when the manifest of that directory equals the local one, with no
// file more or less, is it renamed to remoteDir, after checking again that
// remoteDir does not exist: mv -T would replace an empty directory. So
// remoteDir never holds part of a copy. Between that check and the rename
// another writer is not detected. On failure it removes the partial
// directory, and the error names it if that failed too.
func PushFiles(ctx context.Context, e Exec, s SSH, host netip.Addr, localDir, remoteDir string) (Manifest, error) {
	if err := RemotePath("remote directory", remoteDir); err != nil {
		return nil, err
	}
	m, err := LocalManifest(localDir)
	if err != nil {
		return nil, err
	}
	if len(m) == 0 {
		return nil, fmt.Errorf("pushing %s: no files", localDir)
	}
	id, err := newTransferID()
	if err != nil {
		return nil, err
	}
	partial := remoteDir + ".partial-" + id
	made := false
	fail := func(err error) (Manifest, error) {
		err = fmt.Errorf("pushing %s to %s:%s: %w", localDir, host, remoteDir, err)
		if !made {
			return nil, err
		}
		// Its own context, so a canceled push removes it too.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), teardownTimeout)
		defer cancel()
		argv, rerr := s.Argv(host, []string{"rm", "-rf", "--", partial})
		if rerr == nil {
			_, _, rerr = e(rctx, argv, nil)
		}
		if rerr != nil {
			return nil, errors.Join(err, fmt.Errorf("%s is left: %w", partial, rerr))
		}
		return nil, err
	}
	run := func(remote ...string) error {
		argv, err := s.Argv(host, remote)
		if err != nil {
			return err
		}
		_, _, err = e(ctx, argv, nil)
		if exit, ok := errors.AsType[*ExitError](err); ok && exit.Code == 3 {
			return fmt.Errorf("%s already exists", remoteDir)
		}
		return err
	}
	if err := run("sh", "-c", freeThen+`mkdir -- "$1"`, "sh", partial, remoteDir); err != nil {
		return fail(err)
	}
	made = true
	var dirs []string
	for _, f := range m {
		for d := path.Dir(f.Rel); d != "."; d = path.Dir(d) {
			if p := partial + "/" + d; !slices.Contains(dirs, p) {
				dirs = append(dirs, p)
			}
		}
	}
	if len(dirs) > 0 {
		slices.Sort(dirs) // a parent sorts before its children
		if err := run(append([]string{"mkdir", "--"}, dirs...)...); err != nil {
			return fail(fmt.Errorf("making the subdirectories: %w", err))
		}
	}
	for _, f := range m {
		dst := partial + "/" + f.Rel
		argv, err := s.CopyTo(host, filepath.Join(localDir, f.Rel), dst)
		if err != nil {
			return fail(err)
		}
		if _, _, err := e(ctx, argv, nil); err != nil {
			return fail(fmt.Errorf("copying %s: %w", f.Rel, err))
		}
	}
	got, err := RemoteManifest(ctx, e, s, host, partial)
	if err != nil {
		return fail(err)
	}
	if !slices.Equal(got, m) {
		return fail(fmt.Errorf("remote files %v differ from local %v", got, m))
	}
	if err := run("sh", "-c", freeThen+`mv -T -- "$1" "$2"`, "sh", partial, remoteDir); err != nil {
		return fail(err)
	}
	return m, nil
}

// PullFiles copies the files under remoteDir on host to localDir, which
// must exist and be empty, each to its final path with its own scp. The
// local manifest must then equal the remote one.
func PullFiles(ctx context.Context, e Exec, s SSH, host netip.Addr, remoteDir, localDir string) (Manifest, error) {
	if err := RemotePath("remote directory", remoteDir); err != nil {
		return nil, err
	}
	if entries, err := os.ReadDir(localDir); err != nil || len(entries) != 0 {
		return nil, fmt.Errorf("pulling to %s: want an empty directory: %d entries, %v", localDir, len(entries), err)
	}
	m, err := RemoteManifest(ctx, e, s, host, remoteDir)
	if err != nil {
		return nil, err
	}
	for _, f := range m {
		dst := filepath.Join(localDir, filepath.FromSlash(f.Rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return nil, err
		}
		argv, err := s.CopyFrom(host, remoteDir+"/"+f.Rel, dst)
		if err != nil {
			return nil, err
		}
		if _, _, err := e(ctx, argv, nil); err != nil {
			return nil, fmt.Errorf("pulling %s from %s: %w", f.Rel, host, err)
		}
	}
	got, err := LocalManifest(localDir)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(got, m) {
		return nil, fmt.Errorf("pulled files %v differ from remote %v", got, m)
	}
	return m, nil
}

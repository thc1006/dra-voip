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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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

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
	"fmt"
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

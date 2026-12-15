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
	"bufio"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SumsFile lists the SHA-256 of each file a suite keeps, as sha256sum.
const SumsFile = "SHA256SUMS"

// AppendSums appends to dir's SumsFile the hash of each of names, paths
// inside dir. The file is only ever appended to: a name it lists already
// must still have the hash it lists, and is not listed again.
func AppendSums(dir string, names ...string) error {
	listed, err := readSums(filepath.Join(dir, SumsFile))
	if err != nil {
		return err
	}
	var add []byte
	for _, n := range names {
		if !filepath.IsLocal(n) {
			return fmt.Errorf("%s is not a path inside %s", n, dir)
		}
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return err
		}
		sum := fmt.Sprintf("%x", sha256.Sum256(b))
		switch old, ok := listed[n]; {
		case ok && old != sum:
			return fmt.Errorf("%s has sha256 %s, but %s lists %s", n, sum, SumsFile, old)
		case !ok:
			listed[n] = sum
			add = fmt.Appendf(add, "%s  %s\n", sum, n)
		}
	}
	if len(add) == 0 {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(dir, SumsFile), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(add)
	return errors.Join(err, f.Sync(), f.Close())
}

// WriteSum writes b to dir's file name and lists it in SumsFile. A name
// listed with another hash is an error, and its file stays as listed.
func WriteSum(dir, name string, b []byte) error {
	listed, err := readSums(filepath.Join(dir, SumsFile))
	if err != nil {
		return err
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(b))
	if old, ok := listed[name]; ok && old != sum {
		return fmt.Errorf("%s would have sha256 %s, but %s lists %s", name, sum, SumsFile, old)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
		return err
	}
	return AppendSums(dir, name)
}

// readSums returns the hash of each name the file at path lists; none if
// there is no file.
func readSums(path string) (map[string]string, error) {
	listed := map[string]string{}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return listed, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only
	s := bufio.NewScanner(f)
	for s.Scan() {
		sum, name, ok := strings.Cut(s.Text(), "  ")
		if !ok || len(sum) != 64 {
			return nil, fmt.Errorf("%s: line %q is not of sha256sum", path, s.Text())
		}
		listed[name] = sum
	}
	return listed, s.Err()
}

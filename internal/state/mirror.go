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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// WriteMirror writes record r's incarnation and localGen of g to dir/r,
// on tmpfs, as one line "v1 <incarnation> <localGen>".
func WriteMirror(dir, r string, g Gen) error {
	if !RecordName(r) {
		return fmt.Errorf("record name %q", r)
	}
	path := filepath.Join(dir, r)
	line := fmt.Sprintf("v1 %d %d\n", g.Incarnation, g.LocalGen)
	if err := os.WriteFile(path+".tmp", []byte(line), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// MirrorAhead reports whether dir/r, written earlier in this boot, is
// newer than g, record r's gen in state.db: the database went back in
// time, reconcile row 13. A line it cannot read counts as newer.
func MirrorAhead(dir, r string, g Gen) (bool, error) {
	if !RecordName(r) {
		return false, fmt.Errorf("record name %q", r)
	}
	b, err := os.ReadFile(filepath.Join(dir, r))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var inc, gen uint64
	if _, err := fmt.Sscanf(string(b), "v1 %d %d\n", &inc, &gen); err != nil || fmt.Sprintf("v1 %d %d\n", inc, gen) != string(b) {
		return true, nil
	}
	return inc > g.Incarnation || inc == g.Incarnation && gen > g.LocalGen, nil
}

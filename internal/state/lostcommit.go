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
)

// LostCommitPath notes, on tmpfs, that a start of this boot found
// state.db may have lost its last commit, until row 13 isolates the
// record: the next commit writes over the meta page that showed it.
const LostCommitPath = "/run/dra-voip/lost-commit"

// NoteLostCommit writes the note of boot bootID to the file at path, one
// line "v1 <boot_id>".
func NoteLostCommit(path, bootID string) error {
	if err := os.WriteFile(path+".tmp", []byte("v1 "+bootID+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// LostCommitNoted reports whether the file at path notes a lost commit of
// boot bootID. A line it cannot read counts as one.
func LostCommitNoted(path, bootID string) (bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var boot string
	if _, err := fmt.Sscanf(string(b), "v1 %s\n", &boot); err != nil || "v1 "+boot+"\n" != string(b) {
		return true, nil
	}
	return boot == bootID, nil
}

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

package labctl

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// NeedsRevert is builds/<buildID>/needs-revert: a run that changed the
// lab, or may have, left it. While it is there no run starts until a
// clean revert removes it.
type NeedsRevert struct {
	Schema int       `json:"schema"`
	RunID  string    `json:"runID"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

func needsRevertPath(stateDir, buildID string) string {
	return filepath.Join(buildDir(stateDir, buildID), "needs-revert")
}

// MarkNeedsRevert records that the lab must be reverted before another run.
func MarkNeedsRevert(stateDir, buildID string, n NeedsRevert) error {
	if n.Schema != schema || n.RunID == "" || n.Reason == "" {
		return fmt.Errorf("needs-revert %+v lacks its schema, run or reason", n)
	}
	b, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(needsRevertPath(stateDir, buildID), append(b, '\n'))
}

// ReadNeedsRevert returns the mark, or nil if there is none. A mark it
// cannot read is an error, which a caller must take as a revert to do.
func ReadNeedsRevert(stateDir, buildID string) (*NeedsRevert, error) {
	var n NeedsRevert
	err := readJSON(needsRevertPath(stateDir, buildID), &n)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &n, nil
}

// ClearNeedsRevert removes the mark of run runID, which ended cleanly. The
// mark of another run stays, and is an error.
func ClearNeedsRevert(stateDir, buildID, runID string) error {
	n, err := ReadNeedsRevert(stateDir, buildID)
	switch {
	case err != nil:
		return err
	case n == nil:
		return nil
	case n.RunID != runID:
		return fmt.Errorf("needs-revert is of run %s, not %s", n.RunID, runID)
	}
	return removeNeedsRevert(stateDir, buildID)
}

// removeNeedsRevert removes any mark; a clean revert does.
func removeNeedsRevert(stateDir, buildID string) error {
	err := os.Remove(needsRevertPath(stateDir, buildID))
	if err == nil {
		err = syncDir(buildDir(stateDir, buildID))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

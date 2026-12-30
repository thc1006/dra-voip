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
	"strings"
)

// UnstoredPath notes, on tmpfs, the quarantines whose commit failed, for
// the next start of this boot to store: one line "v1 <boot_id> <block>
// <reason>" each.
const UnstoredPath = "/run/dra-voip/unstored-quarantines"

// NoteUnstored writes reasons, by block, to the file at path as the
// quarantines that boot bootID still has to store.
func NoteUnstored(path, bootID string, reasons map[string]string) error {
	var b strings.Builder
	for block, reason := range reasons {
		fmt.Fprintf(&b, "v1 %s %s %s\n", bootID, block, reason)
	}
	if err := os.WriteFile(path+".tmp", []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// Unstored returns the reasons, by block, that the file at path has of
// boot bootID. A line it cannot read is an error.
func Unstored(path, bootID string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	reasons := map[string]string{}
	for line := range strings.Lines(string(b)) {
		var boot, block, reason string
		if _, err := fmt.Sscanf(line, "v1 %s %s %s\n", &boot, &block, &reason); err != nil || fmt.Sprintf("v1 %s %s %s\n", boot, block, reason) != line {
			return nil, fmt.Errorf("%s holds %q", path, line)
		}
		if boot == bootID {
			reasons[block] = reason
		}
	}
	return reasons, nil
}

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
	"time"
)

// HostHealthPath counts the mismatches excluded in this boot, on tmpfs.
const HostHealthPath = "/run/dra-voip/host-health"

// NoteExclusion counts one more excluded mismatch of boot bootID at now
// in the file at path, one line "v1 <boot_id> <count> <first ns> <last
// ns>", and reports whether the boot reached two, the threshold of a
// StateHostIntegritySuspect Event. A line of another boot starts again at
// one. A line it cannot read counts as the threshold and becomes two.
// The node calls it once a rerun found the database usable, never on its
// way to refusing.
func NoteExclusion(path, bootID string, now time.Time) (suspect bool, err error) {
	count, first := int64(1), now.UnixNano()
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if err == nil {
		var boot string
		var n, f, l int64
		_, serr := fmt.Sscanf(string(b), "v1 %s %d %d %d\n", &boot, &n, &f, &l)
		switch {
		case serr != nil || n < 1 || fmt.Sprintf("v1 %s %d %d %d\n", boot, n, f, l) != string(b):
			count = 2
		case boot == bootID:
			count, first = n+1, f
		}
	}
	tmp := path + ".tmp"
	line := fmt.Sprintf("v1 %s %d %d %d\n", bootID, count, first, now.UnixNano())
	if err := os.WriteFile(tmp, []byte(line), 0o600); err != nil {
		return false, err
	}
	return count >= 2, os.Rename(tmp, path)
}

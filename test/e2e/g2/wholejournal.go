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

package g2

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/thc1006/dra-voip/internal/journal"
)

// wholeJournal returns the records of file, the copy of a gate's journal,
// and why it cannot show what the gate did not journal, or "". A journal
// has its full size from the start, so a shorter file is a read that was
// cut, even where it reads well.
func wholeJournal(file string) ([]journal.Record, string) {
	fi, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "the journal was not read"
	}
	if err != nil {
		return nil, err.Error()
	}
	records, err := journal.Records(file)
	switch {
	case fi.Size() != journal.Size:
		return records, fmt.Sprintf("%s has %d of the journal's %d bytes", fi.Name(), fi.Size(), journal.Size)
	case err != nil:
		return records, fmt.Sprintf("%s: %v", fi.Name(), err)
	}
	return records, ""
}

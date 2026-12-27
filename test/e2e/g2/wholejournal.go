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
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/internal/journal"
)

// WholeJournal returns the records read of file, the copy of a gate's
// journal, and an error if they are not the whole journal. A missing file
// gives fs.ErrNotExist, a full one that ends in a torn record
// journal.ErrTorn. A journal has its full size from the start, so a shorter
// file is a read that was cut, even where it reads well.
func WholeJournal(file string) ([]journal.Record, error) {
	fi, err := os.Stat(file)
	if err != nil {
		return nil, noPath(file, err)
	}
	records, err := journal.Records(file)
	switch {
	case fi.Size() != journal.Size:
		return records, fmt.Errorf("%s has %d of the journal's %d bytes", fi.Name(), fi.Size(), journal.Size)
	case err != nil:
		return records, noPath(file, err)
	}
	return records, nil
}

// ReadToEnd reports whether a record that records, WholeJournal's with
// its error cut, do not have is not in the journal either: it was read
// whole, or up to the seal or the termination that ends it.
func ReadToEnd(records []journal.Record, cut error) bool {
	return cut == nil || slices.ContainsFunc(records, func(r journal.Record) bool { return r.Kind == journal.Seal || r.Kind == journal.Terminated })
}

// wholeJournal is WholeJournal with its error as text, or "".
func wholeJournal(file string) ([]journal.Record, string) {
	records, err := WholeJournal(file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, "the journal was not read"
	case err != nil:
		return records, err.Error()
	}
	return records, ""
}

// noPath is err of file, without the directory that a PathError names.
func noPath(file string, err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		err = pe.Err
	}
	return fmt.Errorf("%s: %w", filepath.Base(file), err)
}

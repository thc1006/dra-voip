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
// gives fs.ErrNotExist.
func WholeJournal(file string) ([]journal.Record, error) {
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", filepath.Base(file), fs.ErrNotExist)
	}
	records, why := wholeJournal(file)
	if why != "" {
		return records, errors.New(why)
	}
	return records, nil
}

// ReadToEnd reports whether a record that records, WholeJournal's with
// its error cut, do not have is not in the journal either: it was read
// whole, or up to the seal or the termination that ends it.
func ReadToEnd(records []journal.Record, cut error) bool {
	return cut == nil || slices.ContainsFunc(records, func(r journal.Record) bool { return r.Kind == journal.Seal || r.Kind == journal.Terminated })
}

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
		return nil, noPath(file, err)
	}
	records, err := journal.Records(file)
	switch {
	case fi.Size() != journal.Size:
		return records, fmt.Sprintf("%s has %d of the journal's %d bytes", fi.Name(), fi.Size(), journal.Size)
	case err != nil:
		return records, noPath(file, err)
	}
	return records, ""
}

// noPath is err of file, without the directory that a PathError names.
func noPath(file string, err error) string {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		err = pe.Err
	}
	return fmt.Sprintf("%s: %v", filepath.Base(file), err)
}

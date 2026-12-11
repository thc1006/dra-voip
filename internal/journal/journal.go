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

package journal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/thc1006/dra-voip/internal/fault"
)

// magic starts a journal file and names its format.
const magic = "dra-voip NGJ v1\n"

// ErrFull is the answer to a record the journal has no room for.
var ErrFull = errors.New("journal: full")

// Journal is an open journal file of fixed size. Its methods are not safe
// for concurrent use. After a failed write or sync it takes nothing more.
type Journal struct {
	f    *os.File
	size int64
	end  int64  // where the next record goes
	seq  uint64 // of the last record
	err  error
}

// Create makes the journal at path, size bytes allocated on disk, and syncs
// it and its directory. It refuses a path that exists.
func Create(path string, size int64) (*Journal, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	j := &Journal{f: f, size: size, end: int64(len(magic))}
	if err := j.start(filepath.Dir(path)); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return j, nil
}

// start allocates the file, writes magic and syncs the file and dir.
func (j *Journal) start(dir string) error {
	if err := allocate(j.f, j.size); err != nil {
		return err
	}
	if _, err := j.f.WriteAt([]byte(magic), 0); err != nil {
		return err
	}
	if err := j.f.Sync(); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// Append writes r as the record after the last one, numbered next. It is
// on disk once Sync returns, with every record appended before it.
func (j *Journal) Append(r Record) error {
	if j.err != nil {
		return j.err
	}
	r.Seq = j.seq + 1
	b := appendRecord(nil, r)
	if j.end+int64(len(b)) > j.size {
		return ErrFull
	}
	if err := fault.Point(fault.JournalWrite); err != nil {
		return j.fail(err)
	}
	if _, err := j.f.WriteAt(b, j.end); err != nil {
		return j.fail(err)
	}
	j.seq, j.end = r.Seq, j.end+int64(len(b))
	return nil
}

// Sync puts every record appended so far on disk.
func (j *Journal) Sync() error {
	if j.err != nil {
		return j.err
	}
	if err := fault.Point(fault.JournalSync); err != nil {
		return j.fail(err)
	}
	if err := syncData(j.f); err != nil {
		return j.fail(err)
	}
	return nil
}

// fail keeps err: after a failed write or sync, what is on disk is unknown.
func (j *Journal) fail(err error) error {
	j.err = fmt.Errorf("journal: %w", err)
	return j.err
}

// Close closes the file.
func (j *Journal) Close() error { return j.f.Close() }

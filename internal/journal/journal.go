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
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/thc1006/dra-voip/internal/fault"
)

// magic starts a journal file and names its format.
const magic = "dra-voip NGJ v1\n"

// ErrFull is the answer to a reservation the journal has no room for.
var ErrFull = errors.New("journal: full")

// epochRoom is kept for the epoch's termination and seal records, which
// no call may use.
const epochRoom = 2 * MaxRecord

// Journal is an open journal file of fixed size. Every record is written
// from room reserved for it. Its methods are not safe for concurrent use;
// after a failed write or sync it takes nothing more.
type Journal struct {
	f        *os.File
	size     int64
	end      int64  // where the next record goes
	seq      uint64 // of the last record
	reserved int64
	err      error
}

// Create makes the journal at path, size bytes allocated on disk, and syncs
// it and its directory. It refuses a path that exists.
func Create(path string, size int64) (*Journal, error) {
	if int64(len(magic))+epochRoom > size {
		return nil, fmt.Errorf("journal: %d bytes is too small", size)
	}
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

// Reserve keeps room for n more records, or returns ErrFull.
func (j *Journal) Reserve(n int) error {
	if j.end+j.reserved+int64(n)*MaxRecord+epochRoom > j.size {
		return ErrFull
	}
	j.reserved += int64(n) * MaxRecord
	return nil
}

// Release gives back the room of n reserved records that will not be written.
func (j *Journal) Release(n int) { j.reserved -= int64(n) * MaxRecord }

// Append writes r, in room reserved for it, as the record after the last
// one, numbered next. It is on disk once Sync returns.
func (j *Journal) Append(r Record) error {
	if j.err != nil {
		return j.err
	}
	if j.reserved < MaxRecord {
		return errors.New("journal: record without a reservation")
	}
	r.Seq = j.seq + 1
	b := appendRecord(nil, r)
	if err := fault.Point(fault.JournalWrite); err != nil {
		return j.fail(err)
	}
	if _, err := j.f.WriteAt(b, j.end); err != nil {
		return j.fail(err)
	}
	j.seq, j.end, j.reserved = r.Seq, j.end+int64(len(b)), j.reserved-MaxRecord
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

// ErrTorn reports a last record that was not written whole, as a crash can
// leave one; any other damage to a journal is reported as another error.
var ErrTorn = errors.New("journal: last record torn")

// Records reads the records of the journal at path. They must be numbered
// 1, 2 and on, and end where only zeros follow.
func Records(path string) ([]Record, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(b, []byte(magic)) {
		return nil, errors.New("journal: not a journal")
	}
	var rs []Record
	for b = b[len(magic):]; ; {
		if len(b) < 4 || binary.BigEndian.Uint32(b) == 0 {
			if len(bytes.TrimLeft(b, "\x00")) != 0 {
				return rs, fmt.Errorf("journal: record %d is zeros, and records follow", len(rs)+1)
			}
			return rs, nil
		}
		r, n, err := readRecord(b)
		if err != nil && len(bytes.TrimLeft(b[min(len(b), MaxRecord):], "\x00")) == 0 {
			return rs, ErrTorn
		}
		if err != nil {
			return rs, fmt.Errorf("journal: record %d: %w", len(rs)+1, err)
		}
		if r.Seq != uint64(len(rs)+1) {
			return rs, fmt.Errorf("journal: record %d has sequence number %d", len(rs)+1, r.Seq)
		}
		rs, b = append(rs, r), b[n:]
	}
}

// Close closes the file.
func (j *Journal) Close() error { return j.f.Close() }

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
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
)

// magic starts a journal file and names its format.
const magic = "dra-voip NGJ v2\n"

// ErrFull is the answer to a reservation the journal has no room for.
var ErrFull = errors.New("journal: full")

// errSealed and errTerminated answer a record after the seal or the
// termination.
var (
	errSealed     = errors.New("journal: sealed")
	errTerminated = errors.New("journal: terminated")
)

// Size is the size of a relay's journal, provisional until the lab sizes
// it. A reader takes no larger file.
const Size = 64 << 20

// epochRoom is kept for the epoch's termination and seal records, which
// no call may use.
const epochRoom = 2 * MaxRecord

// Journal is an open journal file of fixed size. Every record is written
// from room reserved for it. Its methods are not safe for concurrent use;
// after a failed write or sync it takes nothing more.
type Journal struct {
	f          *os.File
	size       int64
	end        int64     // where the next record goes
	seq        uint64    // of the last record
	sum        hash.Hash // of the records' bytes
	reserved   int64
	sealed     bool
	terminated bool
	err        error
	stats      Stats
}

// Stats are a journal's totals: the Unknown records it wrote, and the
// writes and syncs that succeeded, with the time they took.
type Stats struct {
	Unknown             uint64
	Writes, Syncs       uint64
	WriteTime, SyncTime time.Duration
}

// Stats returns the journal's totals so far.
func (j *Journal) Stats() Stats { return j.stats }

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
	j := &Journal{f: f, size: size, end: int64(len(magic)), sum: sha256.New()}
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
	if err := j.ended(); err != nil {
		return err
	}
	if j.reserved < MaxRecord {
		return errors.New("journal: record without a reservation")
	}
	if _, err := j.write(r); err != nil {
		return err
	}
	j.reserved -= MaxRecord
	return nil
}

// Seal writes the seal record of epoch from the room kept for it, syncs
// the journal and returns the record. No record follows it.
func (j *Journal) Seal(epoch string) (Record, error) {
	if err := j.ended(); err != nil {
		return Record{}, err
	}
	r := Record{Kind: Seal, ID: epoch}
	copy(r.Digest[:], j.sum.Sum(nil))
	r, err := j.write(r)
	if err != nil {
		return Record{}, err
	}
	j.sealed = true
	return r, j.Sync()
}

// Terminate writes the termination record of epoch for cause from the
// room kept for it, syncs the journal and returns the record as stored: a
// cause over 127 bytes as its hash. As after the seal, nothing follows.
func (j *Journal) Terminate(epoch, cause string) (Record, error) {
	if err := j.ended(); err != nil {
		return Record{}, err
	}
	r, err := j.write(Record{Kind: Terminated, ID: epoch, Result: cause})
	if err != nil {
		return Record{}, err
	}
	j.terminated = true
	return r, j.Sync()
}

// ended returns why the journal takes no more records, if it does not.
func (j *Journal) ended() error {
	switch {
	case j.err != nil:
		return j.err
	case j.sealed:
		return errSealed
	case j.terminated:
		return errTerminated
	}
	return nil
}

// write writes r, numbered next, after the last record and returns it as
// stored.
func (j *Journal) write(r Record) (Record, error) {
	r.Seq = j.seq + 1
	b := appendRecord(nil, r)
	if err := fault.Point(fault.JournalWrite); err != nil {
		return r, j.fail(err)
	}
	start := time.Now()
	if _, err := j.f.WriteAt(b, j.end); err != nil {
		return r, j.fail(err)
	}
	j.stats.Writes++
	j.stats.WriteTime += time.Since(start)
	if r.Kind == Unknown {
		j.stats.Unknown++
	}
	j.sum.Write(b)
	j.seq, j.end = r.Seq, j.end+int64(len(b))
	stored, _, err := readRecord(b)
	return stored, err
}

// Sync puts every record appended so far on disk.
func (j *Journal) Sync() error {
	if j.err != nil {
		return j.err
	}
	if err := fault.Point(fault.JournalSync); err != nil {
		return j.fail(err)
	}
	start := time.Now()
	if err := syncData(j.f); err != nil {
		return j.fail(err)
	}
	j.stats.Syncs++
	j.stats.SyncTime += time.Since(start)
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
	rs, _, err := read(path)
	return rs, err
}

// Sealed reads the journal at path as Records does. Its last record must
// be its one seal, with the digest of the records before it, and no
// record may be a termination; Sealed returns that seal.
func Sealed(path string) (Record, error) {
	rs, sum, err := read(path)
	if err != nil {
		return Record{}, err
	}
	switch i := slices.IndexFunc(rs, func(r Record) bool { return r.Kind == Seal }); {
	case slices.ContainsFunc(rs, func(r Record) bool { return r.Kind == Terminated }):
		return Record{}, errTerminated
	case i < 0:
		return Record{}, errors.New("journal: not sealed")
	case i != len(rs)-1:
		return Record{}, errors.New("journal: records after the seal")
	case rs[len(rs)-1].Digest != sum:
		return Record{}, errors.New("journal: seal digest differs from the records")
	}
	return rs[len(rs)-1], nil
}

// read returns the records of the journal at path, and the SHA-256 of the
// bytes of all records but the last.
func read(path string) ([]Record, [sha256.Size]byte, error) {
	// The relay owns the file: it may be a FIFO or a link by now.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, [sha256.Size]byte{}, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, [sha256.Size]byte{}, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > Size {
		return nil, [sha256.Size]byte{}, fmt.Errorf("journal: %v of %d bytes, not a regular file of up to %d", fi.Mode(), fi.Size(), Size)
	}
	b, err := io.ReadAll(io.LimitReader(f, Size+1))
	if err == nil && len(b) > Size {
		err = fmt.Errorf("journal: over %d bytes", Size)
	}
	if err != nil {
		return nil, [sha256.Size]byte{}, err
	}
	if !bytes.HasPrefix(b, []byte(magic)) {
		return nil, [sha256.Size]byte{}, errors.New("journal: not a journal")
	}
	b = b[len(magic):]
	var rs []Record
	// last is where the last record read starts, end where it ends.
	for last, end := 0, 0; ; {
		rest := b[end:]
		if len(rest) < 4 || binary.BigEndian.Uint32(rest) == 0 {
			if len(bytes.TrimLeft(rest, "\x00")) != 0 {
				return rs, [sha256.Size]byte{}, fmt.Errorf("journal: record %d is zeros, and records follow", len(rs)+1)
			}
			return rs, sha256.Sum256(b[:last]), nil
		}
		r, n, err := readRecord(rest)
		if err != nil && len(bytes.TrimLeft(rest[min(len(rest), MaxRecord):], "\x00")) == 0 {
			return rs, [sha256.Size]byte{}, ErrTorn
		}
		if err != nil {
			return rs, [sha256.Size]byte{}, fmt.Errorf("journal: record %d: %w", len(rs)+1, err)
		}
		if r.Seq != uint64(len(rs)+1) {
			return rs, [sha256.Size]byte{}, fmt.Errorf("journal: record %d has sequence number %d", len(rs)+1, r.Seq)
		}
		rs, last, end = append(rs, r), end, end+n
	}
}

// Close closes the file.
func (j *Journal) Close() error { return j.f.Close() }

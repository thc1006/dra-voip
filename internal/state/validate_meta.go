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
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
)

// The magic and file version of bbolt v1.5.0's meta page
// (internal/common/types.go).
const (
	boltMagic   = 0xED0CDAED
	boltVersion = 2
)

// boltMeta is what the verification reads of a bbolt meta page.
type boltMeta struct {
	pageSize       uint32
	root, freelist uint64
	pgid, txid     uint64
	valid          bool
	short          bool   // the file ends before it
	page           uint64 // 0 or 1, set by checkMetas
}

// readBoltMeta reads the meta page at off as bbolt validates it: magic,
// version, then the fnv64a of the fields before the checksum. A page that
// cannot be read is an error, and so is a version newer than bbolt's,
// since its layout may differ.
func readBoltMeta(f *os.File, off int64) (boltMeta, error) {
	// A page header of 16 bytes, then the meta fields and the checksum.
	var b [80]byte
	if n, err := readAt(f, b[:], off); n < len(b) {
		if errors.Is(err, io.EOF) {
			return boltMeta{short: true}, nil
		}
		return boltMeta{}, fmt.Errorf("read at %d: %w", off, err)
	}
	e := binary.NativeEndian
	m := boltMeta{pageSize: e.Uint32(b[24:]), root: e.Uint64(b[32:]), freelist: e.Uint64(b[48:]), pgid: e.Uint64(b[56:]), txid: e.Uint64(b[64:])}
	switch v := e.Uint32(b[20:]); {
	case e.Uint32(b[16:]) != boltMagic:
		return m, nil
	case v > boltVersion:
		return m, &ValueError{Unreadable, nil, fmt.Sprintf("bbolt file version %d at %d, newer than %d", v, off, boltVersion)}
	case v != boltVersion:
		return m, nil
	}
	h := fnv.New64a()
	_, _ = h.Write(b[16:72])
	m.valid = h.Sum64() == e.Uint64(b[72:])
	return m, nil
}

// checkMetas reads both meta pages of f, size bytes long, before any
// verdict of Corrupt: a page size other than 4096 or a newer bbolt is
// Unreadable, and a page that cannot be read Incomplete. lost is set when
// bbolt would fall back from a newer meta that is not valid to the older
// one, losing a commit. m is the meta bbolt uses.
func checkMetas(f *os.File, size int64) (r Report, m boltMeta, lost bool) {
	m0, err := readBoltMeta(f, 0)
	var m1 boltMeta
	switch {
	case err != nil:
	case m0.valid:
		m1, err = readBoltMeta(f, int64(m0.pageSize))
	default:
		// bbolt tries each page size it allows for meta 1.
		for i := range 15 {
			pos := int64(1024) << i
			if pos >= size-1024 {
				break
			}
			if m1, err = readBoltMeta(f, pos); err != nil || m1.valid {
				break
			}
		}
	}
	m1.page = 1
	use, other := m0, m1
	if m1.valid && (!m0.valid || m1.txid > m0.txid) {
		use, other = m1, m0
	}
	switch {
	case err != nil:
		r = failed(err)
		if ve, ok := errors.AsType[*ValueError](err); ok {
			r.Evidence = ve.Reason // the report has its verdict
		}
		return r, use, false
	case !use.valid:
		return Report{Verdict: Corrupt, Evidence: fmt.Sprintf("no valid meta page in %d bytes", size)}, use, false
	case use.pageSize != 4096:
		return Report{Verdict: Unreadable, Evidence: fmt.Sprintf("page size %d, not 4096", use.pageSize)}, use, false
	case size < 2*4096:
		return Report{Verdict: Corrupt, Evidence: fmt.Sprintf("%d bytes, less than two pages", size)}, use, false
	case uint64(size) < use.pgid*4096:
		return Report{Verdict: Corrupt, Evidence: fmt.Sprintf("%d bytes, truncated before page %d", size, use.pgid)}, use, false
	}
	// Only an intact older meta holds the txid just before the other's.
	return Report{}, use, !other.valid && other.txid != use.txid-1
}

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
	"fmt"
	"os"
)

// Page layout of bbolt v1.5.0, internal/common/page.go.
const (
	branchPage, leafPage = 0x01, 0x02
	freelistPage         = 0x10
	bucketLeaf           = 0x01
	pageHeader, element  = 16, 16
	bucketHeader         = 16
	noFreelist           = 1<<64 - 1
)

// checkPages walks the page tree of m in f with pread before bbolt maps
// it. bbolt reads a page before it checks the page's id, so an id past
// the end of the file would fault or read memory that is not the file;
// here it is Corrupt. Each page is walked once, so a loop ends.
func checkPages(f *os.File, m boltMeta) error {
	bad := func(format string, a ...any) error {
		return &ValueError{Corrupt, nil, fmt.Sprintf(format, a...)}
	}
	e := binary.NativeEndian
	if m.freelist != noFreelist {
		if m.freelist < 2 || m.freelist >= m.pgid {
			return bad("freelist page %d of %d pages", m.freelist, m.pgid)
		}
		p, err := readPage(f, m.freelist, m.pgid)
		if err != nil {
			return err
		}
		// A count of 0xffff is in the first id's place.
		ids, room := uint64(e.Uint16(p[10:])), uint64(len(p)-pageHeader)/8
		if ids == 0xffff {
			ids, room = e.Uint64(p[pageHeader:]), room-1
		}
		if e.Uint16(p[8:]) != freelistPage || ids > room {
			return bad("freelist page %d: flags %#x, %d ids", m.freelist, e.Uint16(p[8:]), ids)
		}
	}
	seen := map[uint64]bool{}
	var walk func(id uint64) error
	walk = func(id uint64) error {
		if id < 2 || id >= m.pgid || seen[id] {
			return bad("page %d of %d pages is not a tree page or is reached twice", id, m.pgid)
		}
		seen[id] = true
		p, err := readPage(f, id, m.pgid)
		if err != nil {
			return err
		}
		flags, count := e.Uint16(p[8:]), int(e.Uint16(p[10:]))
		if (flags != branchPage && flags != leafPage) || (flags == branchPage && count == 0) || pageHeader+count*element > len(p) {
			return bad("page %d: flags %#x, %d elements", id, flags, count)
		}
		for i := range count {
			off := pageHeader + i*element
			el := p[off:]
			if flags == branchPage {
				if uint64(off)+uint64(e.Uint32(el))+uint64(e.Uint32(el[4:])) > uint64(len(p)) {
					return bad("page %d: element %d out of the page", id, i)
				}
				if err := walk(e.Uint64(el[8:])); err != nil {
					return err
				}
				continue
			}
			end, vsize := leafEnd(p, i), uint64(e.Uint32(el[12:]))
			if end > uint64(len(p)) {
				return bad("page %d: element %d out of the page", id, i)
			}
			// A bucket's value starts with its root page, 0 when inline.
			if e.Uint32(el)&bucketLeaf == 0 {
				continue
			}
			if vsize < 8 {
				return bad("page %d: bucket %d has %d bytes", id, i, vsize)
			}
			v := p[end-vsize : end]
			if root := e.Uint64(v); root != 0 {
				if err := walk(root); err != nil {
					return err
				}
			} else if !inlineLeaf(v) {
				return bad("page %d: inline bucket %d is not a leaf of values", id, i)
			}
		}
		return nil
	}
	return walk(m.root)
}

// readPage reads page id of a file of pages pages with its overflow pages.
// The page must name its own id, as bbolt asserts when it reads it.
func readPage(f *os.File, id, pages uint64) ([]byte, error) {
	hdr := make([]byte, pageHeader)
	if _, err := readAt(f, hdr, int64(id)*4096); err != nil {
		return nil, err
	}
	overflow := uint64(binary.NativeEndian.Uint32(hdr[12:]))
	if id+overflow >= pages {
		return nil, &ValueError{Corrupt, nil, fmt.Sprintf("page %d overflows %d pages past page %d", id, overflow, pages)}
	}
	if got := binary.NativeEndian.Uint64(hdr); got != id {
		return nil, &ValueError{Corrupt, nil, fmt.Sprintf("page %d says it is page %d", id, got)}
	}
	p := make([]byte, (overflow+1)*4096)
	if _, err := readAt(f, p, int64(id)*4096); err != nil {
		return nil, err
	}
	return p, nil
}

// inlineLeaf reports whether v, an inline bucket, holds what bbolt inlines:
// a leaf page whose elements fit in v, none of them a bucket. A cursor takes
// any other page for a branch, and page 0 of an inline bucket is the page itself.
func inlineLeaf(v []byte) bool {
	if len(v) < bucketHeader+pageHeader {
		return false
	}
	p, e := v[bucketHeader:], binary.NativeEndian
	flags, count := e.Uint16(p[8:]), int(e.Uint16(p[10:]))
	if flags != leafPage || pageHeader+count*element > len(p) {
		return false
	}
	for i := range count {
		if leafEnd(p, i) > uint64(len(p)) || e.Uint32(p[pageHeader+i*element:])&bucketLeaf != 0 {
			return false
		}
	}
	return true
}

// leafEnd is the offset in page p past the value of leaf element i. bbolt
// reads the key and value at the element's offset plus its pos, unchecked.
func leafEnd(p []byte, i int) uint64 {
	e, off := binary.NativeEndian, pageHeader+i*element
	return uint64(off) + uint64(e.Uint32(p[off+4:])) + uint64(e.Uint32(p[off+8:])) + uint64(e.Uint32(p[off+12:]))
}

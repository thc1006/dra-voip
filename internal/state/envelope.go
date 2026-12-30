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
	"hash/crc32"
	"strconv"
	"strings"

	bolt "go.etcd.io/bbolt"
)

// An envelope is "DV", version, kind, payload version (2), encoding, 0,
// payload length (4), payload, crc32c (4). Bytes 0 to 2, 8 to 11 and the
// crc32c never move, so any version can be checked before it is read.
const (
	EnvelopeVersion = 1
	EnvelopeLen     = headerLen + 4
	headerLen       = 12
)

// MaxKeySize is bbolt's limit on keys and bucket names.
const MaxKeySize = 32768

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// Kind is the record kind of a value.
type Kind uint8

// Encoding is how a payload is encoded.
type Encoding uint8

const (
	JSON   Encoding = 0x01
	Binary Encoding = 0x02 // fixed layout
	Raw    Encoding = 0x03 // the bytes of an outside file
)

// Header is what a writer chooses in an envelope.
type Header struct {
	Kind     Kind
	Version  uint16 // payload version
	Encoding Encoding
}

// Verdict says why something stored cannot be used.
type Verdict int

const (
	// Corrupt is positive evidence that the bytes are not those written.
	Corrupt Verdict = iota + 1
	// Unreadable bytes are intact, but this binary does not understand them.
	Unreadable
)

func (v Verdict) String() string {
	switch v {
	case 0:
		return "usable"
	case Corrupt:
		return "corrupt"
	case Unreadable:
		return "unreadable"
	case Incomplete:
		return "incomplete"
	case Foreign:
		return "foreign"
	}
	return "verdict " + strconv.Itoa(int(v))
}

// ValueError is a stored value that cannot be used.
type ValueError struct {
	Verdict Verdict
	Path    [][]byte // bucket names from the root, then the key
	Reason  string
}

func (e *ValueError) Error() string {
	if e.Path == nil {
		return fmt.Sprintf("%v: %s", e.Verdict, e.Reason)
	}
	where := make([]string, len(e.Path))
	for i, b := range e.Path {
		where[i] = strconv.Quote(string(b))
	}
	return fmt.Sprintf("%v value at %s: %s", e.Verdict, strings.Join(where, "/"), e.Reason)
}

// Damaged reports whether err is about a stored value of db that is
// corrupt by itself, which the verification of a start finds too.
func Damaged(db *bolt.DB, err error) bool {
	ve, ok := errors.AsType[*ValueError](err)
	if !ok || ve.Verdict != Corrupt || len(ve.Path) < 2 {
		return false
	}
	path, key := ve.Path[:len(ve.Path)-1], ve.Path[len(ve.Path)-1]
	err = View(db, func(l *LocalTx) error {
		v := getValue(l.tx, path, key)
		if v == nil {
			return nil
		}
		_, _, err := Open(path, key, v)
		return err
	})
	ve, ok = errors.AsType[*ValueError](err)
	return ok && ve.Verdict == Corrupt
}

// Seal wraps payload in the envelope of the value at key in the buckets of
// path.
func Seal(path [][]byte, key []byte, h Header, payload []byte) []byte {
	v := make([]byte, headerLen, EnvelopeLen+len(payload))
	v[0], v[1], v[2], v[3] = 'D', 'V', EnvelopeVersion, byte(h.Kind)
	binary.BigEndian.PutUint16(v[4:], h.Version)
	v[6] = byte(h.Encoding)
	binary.BigEndian.PutUint32(v[8:], uint32(len(payload)))
	v = append(v, payload...)
	return binary.BigEndian.AppendUint32(v, checksum(path, key, v))
}

// Open checks the value at key in the buckets of path in the order the
// format fixes, and returns its header and payload, which aliases value.
// A crc32c mismatch is corrupt whatever the envelope version reads.
func Open(path [][]byte, key, value []byte) (Header, []byte, error) {
	bad := func(v Verdict, format string, a ...any) (Header, []byte, error) {
		where := append(path[:len(path):len(path)], key)
		return Header{}, nil, &ValueError{v, where, fmt.Sprintf(format, a...)}
	}
	n := len(value) - EnvelopeLen
	switch {
	case n < 0:
		return bad(Corrupt, "%d bytes, shorter than an envelope", len(value))
	case value[0] != 'D' || value[1] != 'V':
		return bad(Corrupt, "format id %x", value[:2])
	case uint64(binary.BigEndian.Uint32(value[8:])) != uint64(n):
		return bad(Corrupt, "payload length %d in %d bytes", binary.BigEndian.Uint32(value[8:]), len(value))
	}
	body := value[:headerLen+n]
	if stored, sum := binary.BigEndian.Uint32(value[headerLen+n:]), checksum(path, key, body); stored != sum {
		_, _, err := bad(Corrupt, "crc32c %08x, computed %08x", stored, sum)
		return Header{}, nil, fmt.Errorf("%w (%w)", err, errCRC)
	}
	if value[2] != EnvelopeVersion {
		return bad(Unreadable, "envelope version %d", value[2])
	}
	if value[7] != 0 {
		return bad(Unreadable, "reserved byte %#x", value[7])
	}
	h := Header{Kind(value[3]), binary.BigEndian.Uint16(value[4:]), Encoding(value[6])}
	if err := checkKind(path, key, h, n); err != nil {
		return bad(Unreadable, "%v", err)
	}
	if !versionAllowed(h.Version) {
		return bad(Unreadable, "payload version %d of kind %#x", h.Version, h.Kind)
	}
	return h, value[headerLen:][:n], nil
}

// errCRC marks a value whose stored crc32c does not match.
var errCRC = errors.New("crc32c mismatch")

// checksum is the crc32c of prefix(path, key) and then body, the header
// and payload. Tests swap it for a CPU that sums wrong.
var checksum = func(path [][]byte, key, body []byte) uint32 {
	return crc32.Update(crc32.Checksum(prefix(path, key), castagnoli), castagnoli, body)
}

// prefix is the depth, the bucket path plus the key, and then each bucket
// name and the key with a 2-byte length. The depth keeps inputs of
// different depths from chaining into the same bytes.
func prefix(path [][]byte, key []byte) []byte {
	p := []byte{byte(len(path) + 1)}
	for _, b := range append(path[:len(path):len(path)], key) {
		if len(b) > MaxKeySize {
			panic(fmt.Sprintf("state: %d-byte bucket name or key", len(b)))
		}
		p = binary.BigEndian.AppendUint16(p, uint16(len(b)))
		p = append(p, b...)
	}
	return p
}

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

// Package journal keeps a gate's record of the NG requests it sends to
// RTPengine and what came of them, in a file of fixed size.
package journal

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
)

// Kind is what a record tells.
type Kind uint8

const (
	// Request is a request the gate is about to send to RTPengine.
	Request Kind = iota + 1
	// Unknown is a request that got no reply within the gate's deadline.
	Unknown
	// Reply is RTPengine's reply to a request.
	Reply
	// Gone is a query's reply that RTPengine has no call it got the delete of.
	Gone
	// TombstoneSet marks a call that RTPengine may hold after its first
	// offer's outcome was unknown, so that it gets a delete.
	TombstoneSet
	// TombstoneClear ends a call's tombstone: its delete was accepted or it is gone.
	TombstoneClear
	// NotSent is a delete whose deadline passed before the gate could send it.
	NotSent
	// Seal ends the journal after the drain's barrier. Its ID is the epoch
	// and its Digest the SHA-256 of the bytes of all records before it,
	// padding included.
	Seal
	// Dropped is a query's reply that RTPengine has no call that got no
	// delete, which its list did not show either: RTPengine dropped it.
	Dropped
	// Terminated ends the journal when the relay ends before the seal, as
	// RTPengine exited, its connection dropped or the gate failed. Its ID
	// is the epoch and its Result the cause.
	Terminated
)

// Record is one entry of a journal. A string field longer than maxField
// bytes is kept as "sha256:" and the hex SHA-256 of its bytes.
type Record struct {
	Seq            uint64
	Kind           Kind
	ID             string // request ID
	CallID         string
	FromTag, ToTag string
	Result         string   // a reply's result
	Warning        bool     // the reply has a warning
	Digest         [32]byte // SHA-256 of the request sent or of the reply
}

const (
	maxField = 127
	header   = 18 // length, CRC-32C, sequence number, kind and flags
	// MaxRecord is the most bytes a record takes, padding included.
	MaxRecord = (header + 5*(1+maxField) + 32 + 7) &^ 7
)

var errRecord = errors.New("journal: bad record")

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// field returns s as a record keeps it.
func field(s string) string {
	if len(s) <= maxField {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// appendRecord appends r, padded to 8 bytes, to b. The length counts the
// record without padding; the CRC covers what follows it.
func appendRecord(b []byte, r Record) []byte {
	start := len(b)
	b = binary.BigEndian.AppendUint32(b, 0)
	b = binary.BigEndian.AppendUint32(b, 0)
	b = binary.BigEndian.AppendUint64(b, r.Seq)
	var flags byte
	if r.Warning {
		flags = 1
	}
	b = append(b, byte(r.Kind), flags)
	for _, s := range []string{r.ID, r.CallID, r.FromTag, r.ToTag, r.Result} {
		s = field(s)
		b = append(append(b, byte(len(s))), s...)
	}
	b = append(b, r.Digest[:]...)
	binary.BigEndian.PutUint32(b[start:], uint32(len(b)-start))
	binary.BigEndian.PutUint32(b[start+4:], crc32.Checksum(b[start+8:], castagnoli))
	for (len(b)-start)%8 != 0 {
		b = append(b, 0)
	}
	return b
}

// readRecord returns the record at the start of b and the bytes it takes,
// padding included.
func readRecord(b []byte) (Record, int, error) {
	var r Record
	if len(b) < header {
		return r, 0, errRecord
	}
	n := int(binary.BigEndian.Uint32(b))
	if n < header+5+32 || n > MaxRecord || n > len(b) || crc32.Checksum(b[8:n], castagnoli) != binary.BigEndian.Uint32(b[4:]) {
		return r, 0, errRecord
	}
	r.Seq, r.Kind, r.Warning = binary.BigEndian.Uint64(b[8:]), Kind(b[16]), b[17] == 1
	rest := b[header : n-32]
	for _, s := range []*string{&r.ID, &r.CallID, &r.FromTag, &r.ToTag, &r.Result} {
		if len(rest) == 0 || rest[0] > maxField || int(rest[0]) >= len(rest) {
			return r, 0, errRecord
		}
		*s, rest = string(rest[1:1+rest[0]]), rest[1+rest[0]:]
	}
	copy(r.Digest[:], b[n-32:n])
	if len(rest) != 0 || r.Kind < Request || r.Kind > Terminated || b[17] > 1 {
		return r, 0, errRecord
	}
	return r, (n + 7) &^ 7, nil
}

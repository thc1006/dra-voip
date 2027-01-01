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
	"encoding/hex"
	"hash/crc32"
	"slices"
	"strings"
	"testing"
)

var testRecord = Record{Seq: 7, Kind: Reply, ID: "38c46e6e8041a91b1a00128f864eedb5-3207-a", CallID: "g2xb-2bd25419b4444e93a062",
	FromTag: "as5f1c2e9a", ToTag: "54310655a9", Result: "ok", Warning: true, Digest: sha256.Sum256([]byte("d6:result2:oke"))}

func TestRecordRoundTrip(t *testing.T) {
	long := strings.Repeat("x", 300)
	sum := sha256.Sum256([]byte(long))
	kept := Record{Kind: Request, ID: long, CallID: long, FromTag: long, ToTag: long, Result: long}
	for _, c := range []struct {
		name string
		r    Record
		want Record
	}{
		{"short fields", testRecord, testRecord},
		{"empty fields", Record{Seq: 1, Kind: Unknown}, Record{Seq: 1, Kind: Unknown}},
		{"last kind", Record{Seq: 2, Kind: Terminated, ID: "r3"}, Record{Seq: 2, Kind: Terminated, ID: "r3"}},
		{"long fields", kept, Record{Kind: Request, ID: field(long), CallID: field(long), FromTag: field(long), ToTag: field(long), Result: field(long)}},
	} {
		b := appendRecord(nil, c.r)
		if len(b)%8 != 0 || len(b) > MaxRecord {
			t.Errorf("%s: %d bytes, want a multiple of 8 up to %d", c.name, len(b), MaxRecord)
		}
		if got, n, err := readRecord(b); err != nil || n != len(b) || got != c.want {
			t.Errorf("%s: read %+v, %d, %v; want %+v, %d", c.name, got, n, err, c.want, len(b))
		}
	}
	if got := field(long); got != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Errorf("long field kept as %q", got)
	}
	// The longest record is MaxRecord bytes.
	if n := len(appendRecord(nil, Record{Kind: Request, ID: long[:maxField], CallID: long[:maxField],
		FromTag: long[:maxField], ToTag: long[:maxField], Result: long[:maxField]})); n != MaxRecord {
		t.Errorf("longest record %d bytes, MaxRecord %d", n, MaxRecord)
	}
}

// fixCRC makes the CRC of the record at b match its bytes.
func fixCRC(b []byte) {
	n := binary.BigEndian.Uint32(b)
	binary.BigEndian.PutUint32(b[4:], crc32.Checksum(b[8:n], castagnoli))
}

func TestReadRecordRefuses(t *testing.T) {
	good := appendRecord(nil, testRecord)
	for _, c := range []struct {
		name string
		edit func(b []byte)
	}{
		{"flipped bit", func(b []byte) { b[30] ^= 1 }},
		{"no kind", func(b []byte) { b[16] = 0; fixCRC(b) }},
		{"unknown kind", func(b []byte) { b[16] = byte(Terminated) + 1; fixCRC(b) }},
		{"unknown flag", func(b []byte) { b[17] = 2; fixCRC(b) }},
		{"field past the end", func(b []byte) { b[18] = 200; fixCRC(b) }},
		{"too short for a digest", func(b []byte) { binary.BigEndian.PutUint32(b, header+31); fixCRC(b) }},
		{"zeros", func(b []byte) { clear(b) }},
	} {
		b := bytes.Clone(good)
		c.edit(b)
		if r, _, err := readRecord(b); err == nil {
			t.Errorf("%s: read %+v", c.name, r)
		}
	}
	if r, _, err := readRecord(good[:len(good)-12]); err == nil {
		t.Errorf("cut short: read %+v", r)
	}
}

// A record is read only if its five fields, each after its length, end
// where the digest starts.
func TestReadRecordFields(t *testing.T) {
	for _, c := range []struct {
		name   string
		fields []byte
		ok     bool
	}{
		{"five fields", []byte{0, 0, 0, 1, 'x', 0}, true},
		{"four fields", []byte{0, 0, 0, 1, 'x'}, false},
		{"a byte after the fifth", []byte{0, 0, 0, 0, 0, 0}, false},
		{"first field one byte too long", []byte{5, 0, 0, 0, 0}, false},
		{"first field over maxField", slices.Concat([]byte{maxField + 1}, make([]byte, maxField+1+4)), false},
	} {
		b := appendRecord(nil, Record{Seq: 1, Kind: Request})[:header]
		b = slices.Concat(b, c.fields, make([]byte, 32+7)) // digest and padding
		binary.BigEndian.PutUint32(b, uint32(header+len(c.fields)+32))
		fixCRC(b)
		if r, _, err := readRecord(b); (err == nil) != c.ok {
			t.Errorf("%s: read %+v, %v; want read %t", c.name, r, err, c.ok)
		}
	}
}

// FuzzReadRecord checks that a record read encodes back to its bytes.
func FuzzReadRecord(f *testing.F) {
	f.Add(appendRecord(nil, testRecord))
	f.Add(appendRecord(nil, Record{Seq: 1, Kind: Request}))
	f.Fuzz(func(t *testing.T, b []byte) {
		r, n, err := readRecord(b)
		if err != nil {
			return
		}
		e := appendRecord(nil, r)
		l := binary.BigEndian.Uint32(e)
		if n != len(e) || !bytes.Equal(e[:l], b[:l]) {
			t.Errorf("read %q as %+v, which encodes as %q", b, r, e)
		}
	})
}

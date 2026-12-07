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
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"slices"
	"testing"
)

var (
	testPath = [][]byte{[]byte("rec"), []byte("lab.10.77.0.11"), []byte("blocks")}
	testKey  = []byte("ep-0123456789abcdef01234567")
)

func verdict(err error) Verdict {
	var ve *ValueError
	if errors.As(err, &ve) {
		return ve.Verdict
	}
	return 0
}

// reseal recomputes the crc32c of a value whose header a test changed.
func reseal(path [][]byte, key, v []byte) []byte {
	n := len(v) - 4
	return binary.BigEndian.AppendUint32(v[:n:n], checksum(path, key, v[:n]))
}

func flip(b []byte, bit int) []byte {
	c := bytes.Clone(b)
	c[bit/8] ^= 1 << (bit % 8)
	return c
}

func TestCRC32C(t *testing.T) {
	if got := crc32.Checksum([]byte("123456789"), castagnoli); got != 0xe3069283 {
		t.Errorf("crc32c(123456789) = %08x, want e3069283", got)
	}
	if got := crc32.Checksum(nil, castagnoli); got != 0 {
		t.Errorf("crc32c of no bytes = %08x, want 0", got)
	}
}

// The crc32c here comes from a bitwise CRC-32C outside Go.
func TestSealGolden(t *testing.T) {
	got := Seal(testPath, testKey, Header{0x11, 1, JSON}, []byte(`{"a":1}`))
	want := "4456" + "01" + "11" + "0001" + "01" + "00" + "00000007" + hex.EncodeToString([]byte(`{"a":1}`)) + "7de3cc0a"
	if hex.EncodeToString(got) != want {
		t.Errorf("Seal = %x, want %s", got, want)
	}
	h, payload, err := Open(testPath, testKey, got)
	if err != nil || h != (Header{0x11, 1, JSON}) || string(payload) != `{"a":1}` {
		t.Errorf("Open = %+v, %q, %v", h, payload, err)
	}
}

// Test Plan item 6 (a): every bit of every golden value, of its key and
// of each bucket name on its path, flipped alone, is corrupt.
func TestOpenFlippedBitIsCorrupt(t *testing.T) {
	for _, g := range goldenValues(t) {
		check := func(what string, bit int, path [][]byte, key, value []byte) {
			t.Helper()
			if _, _, err := OpenAny(path, key, value); verdict(err) != Corrupt {
				t.Errorf("%s %q: %s bit %d flipped: %v, want corrupt", g.name, g.path, what, bit, err)
			}
		}
		for i := range len(g.value) * 8 {
			check("value", i, g.path, g.key, flip(g.value, i))
		}
		for i := range len(g.key) * 8 {
			check("key", i, g.path, flip(g.key, i), g.value)
		}
		for j := range g.path {
			for i := range len(g.path[j]) * 8 {
				p := slices.Clone(g.path)
				p[j] = flip(p[j], i)
				check(string(g.path[j]), i, p, g.key, g.value)
			}
		}
	}
}

func TestOpenOrder(t *testing.T) {
	v := Seal(testPath, testKey, Header{0x11, 1, JSON}, []byte(`{}`))
	set := func(i int, b byte) []byte { c := bytes.Clone(v); c[i] = b; return c }
	for _, tc := range []struct {
		name  string
		value []byte
		want  Verdict
	}{
		{"short", v[:EnvelopeLen-1], Corrupt},
		{"format id", reseal(testPath, testKey, set(1, 'W')), Corrupt},
		{"length", reseal(testPath, testKey, set(11, 3)), Corrupt},
		{"crc32c before envelope version", set(2, 2), Corrupt},
		{"crc32c zero", append(bytes.Clone(v[:len(v)-4]), 0, 0, 0, 0), Corrupt},
		{"envelope version", reseal(testPath, testKey, set(2, 2)), Unreadable},
		{"reserved", reseal(testPath, testKey, set(7, 1)), Unreadable},
	} {
		if _, _, err := Open(testPath, testKey, tc.value); verdict(err) != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
}

// Without the depth byte, a value one level deeper whose key is 17494
// bytes ("DV" as a length) chains into the same checksum input.
func TestChecksumInputCountsLevels(t *testing.T) {
	a := [][]byte{[]byte("rec")}
	bodyA := Seal(a, []byte("gen"), Header{0x10, 1, JSON}, make([]byte, 0x4456))
	bodyA = bodyA[:len(bodyA)-4]
	b := [][]byte{[]byte("rec"), []byte("gen")}
	keyB, bodyB := bodyA[2:2+0x4456], bodyA[2+0x4456:]
	inA := append(prefix(a, []byte("gen")), bodyA...)
	inB := append(prefix(b, keyB), bodyB...)
	if !bytes.Equal(inA[1:], inB[1:]) {
		t.Fatal("the inputs do not chain without the depth byte")
	}
	if bytes.Equal(inA, inB) || checksum(a, []byte("gen"), bodyA) == checksum(b, keyB, bodyB) {
		t.Error("the depth byte does not separate the inputs")
	}
}

// FuzzDecodeValue opens and decodes a value at a path of '/'-separated
// bucket names: it either yields a verdict or a value that passes every
// check and reseals to the same bytes. The seeds are the golden values.
func FuzzDecodeValue(f *testing.F) {
	f.Add([]byte("meta"), []byte("schema"), Seal([][]byte{[]byte("meta")}, []byte("schema"), Header{1, 1, Binary}, []byte{0, 0, 0, 1}))
	for _, v := range goldenValues(f) {
		f.Add(bytes.Join(v.path, []byte("/")), v.key, v.value)
	}
	f.Fuzz(func(t *testing.T, joined, key, value []byte) {
		path := bytes.Split(joined, []byte("/"))
		for _, b := range append(path, key) {
			if len(b) > MaxKeySize || len(path) > 8 {
				t.Skip()
			}
		}
		h, payload, err := OpenAny(path, key, value)
		if err != nil {
			if verdict(err) == 0 {
				t.Fatalf("unclassified error %v", err)
			}
			return
		}
		if !bytes.Equal(Seal(path, key, h, payload), value) {
			t.Fatalf("opened %x, which does not reseal to itself", value)
		}
	})
}

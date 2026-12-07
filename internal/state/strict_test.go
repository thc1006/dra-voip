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
	"errors"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/ids"
)

type strictSample struct {
	Name  string            `json:"name" max:"8"`
	State string            `json:"state" max:"16"`
	Tags  []string          `json:"tags" max:"4"`
	Seen  map[string]uint32 `json:"seen" max:"4"`
	Txn   ids.TxnID         `json:"txn"`
	U8    uint8             `json:"u8"`
	I64   int64             `json:"i64"`
	U64   uint64            `json:"u64"`
}

func (s *strictSample) checkFields() error {
	if s.State != "Available" && s.State != "Cooling" {
		return errors.New("state " + s.State)
	}
	return nil
}

func (s *strictSample) checkKey(key []byte) error {
	if string(key) != s.Name {
		return errors.New("key is not the name")
	}
	return nil
}

func TestDecodeStrictTable(t *testing.T) {
	ok := `{"name":"ab","state":"Cooling","tags":["t"],"seen":{"k":1},"txn":"000102030405060708090a0b0c0d0e0f","u8":255,"i64":-5,"u64":18446744073709551615}`
	with := func(old, new string) string { return strings.Replace(ok, old, new, 1) }
	for _, tc := range []struct {
		name, payload string
		ok            bool
	}{
		{"valid", ok, true},
		{"name at its limit", with(`"ab"`, `"abcdefgh"`), true},
		{"name over its limit", with(`"ab"`, `"abcdefghi"`), false},
		{"tag over its limit", with(`["t"]`, `["ttttt"]`), false},
		{"map key over its limit", with(`{"k":1}`, `{"kkkkk":1}`), false},
		{"map duplicate", with(`{"k":1}`, `{"k":1,"k":2}`), false},
		{"U+FFFD", with(`"ab"`, `"a`+"�"+`"`), false},
		{"NUL escape", with(`"ab"`, `"a\u0000b"`), false},
		{"C0 escape", with(`"ab"`, `"a\u001fb"`), false},
		{"C0 in a map key", with(`{"k":1}`, `{"\u0001":1}`), false},
		{"exponent", with(`"u8":255`, `"u8":1e2`), false},
		{"decimal", with(`"u8":255`, `"u8":1.0`), false},
		{"minus zero signed", with(`"i64":-5`, `"i64":-0`), false},
		{"minus zero unsigned", with(`"u8":255`, `"u8":-0`), false},
		{"negative unsigned", with(`"u8":255`, `"u8":-1`), false},
		{"overflow", with(`"u8":255`, `"u8":256`), false},
		{"overflow 64", with(`18446744073709551615`, `18446744073709551616`), false},
		{"string number", with(`"u8":255`, `"u8":"255"`), false},
		{"ID uppercase", with(`0a0b0c0d0e0f"`, `0A0B0C0D0E0F"`), false},
		{"ID short", with(`0e0f"`, `0e"`), false},
		{"ID number", with(`"000102030405060708090a0b0c0d0e0f"`, `1`), false},
		{"enum", with(`"Cooling"`, `"cooling"`), false},
	} {
		key := []byte("ab")
		if tc.ok {
			key = []byte(tc.payload[9 : strings.IndexByte(tc.payload[9:], '"')+9])
		}
		v := Seal(testPath, key, Header{KindBlock, 1, JSON}, []byte(tc.payload))
		err := openJSON(testPath, key, v, KindBlock, new(strictSample))
		if tc.ok && err != nil || !tc.ok && verdict(err) != Unreadable {
			t.Errorf("%s: %s: %v, want ok %v or unreadable", tc.name, tc.payload, err, tc.ok)
		}
	}
}

// A payload that decodes but disagrees with its key is corrupt: the
// node's own records no longer agree.
func TestOpenJSONKeyMismatchIsCorrupt(t *testing.T) {
	v, err := sealJSON(testPath, []byte("cd"), KindBlock, strictSample{Name: "ab", State: "Available"})
	if err != nil {
		t.Fatal(err)
	}
	if err := openJSON(testPath, []byte("cd"), v, KindBlock, new(strictSample)); verdict(err) != Corrupt {
		t.Errorf("openJSON = %v, want corrupt", err)
	}
	checkZeroRoundTrip[strictSample](t)
}

func TestDecodeRefusesWidthlessNumbers(t *testing.T) {
	var f struct {
		F float64 `json:"f"`
	}
	var i struct {
		I int `json:"i"`
	}
	if err := decodeJSON([]byte(`{"f":1}`), &f); err == nil {
		t.Error("decoded a float64 field")
	}
	if err := decodeJSON([]byte(`{"i":1}`), &i); err == nil {
		t.Error("decoded an int field")
	}
}

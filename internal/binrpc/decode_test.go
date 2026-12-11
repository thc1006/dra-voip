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

package binrpc

import (
	"reflect"
	"strings"
	"testing"
)

func TestDecodeBody(t *testing.T) {
	intval := func(name string, v int32) Value { return Value{Kind: Int, Name: name, Int: v} }
	str := func(name, s string) Value { return Value{Kind: Str, Name: name, Str: s} }
	for _, c := range []struct {
		name string
		in   string
		want []Value
	}{
		{"empty", "", nil},
		// binrpc.h L46 to L58: the shortest form and longer ones.
		{"int", "\x20\x12\x34", []Value{intval("", 0x1234)}},
		{"int with a length", "\x90\x02\x12\x34", []Value{intval("", 0x1234)}},
		{"int with a 2-byte length", "\xa0\x00\x02\x12\x34", []Value{intval("", 0x1234)}},
		{"int 0", "\x00", []Value{intval("", 0)}},
		{"int 0 in a byte", "\x10\x00", []Value{intval("", 0)}},
		{"int -1", "\x40\xff\xff\xff\xff", []Value{intval("", -1)}},
		{"str", "\x71abcdef\x00", []Value{str("", "abcdef")}},
		{"str with a length", "\x91\x0aabcdefhij\x00", []Value{str("", "abcdefhij")}},
		{"empty str", "\x11\x00", []Value{str("", "")}},
		{"two values", "\x10\x07\x21a\x00", []Value{intval("", 7), str("", "a")}},
		// binrpc.h L82 to L87.
		{"struct", "\x03\x75intval\x00\x10\x03\x25s\x00\x41abc\x00\x83",
			[]Value{{Kind: Struct, Members: []Value{intval("intval", 3), str("s", "abc")}}}},
		{"empty struct", "\x03\x83", []Value{{Kind: Struct}}},
		// One slot of htable.dump: a named struct of unnamed structs
		// (htable.c L1977 to L1996).
		{"htable.dump", "\x03\x65entry\x00\x00\x55size\x00\x10\x01\x55slot\x00\x03" +
			"\x03\x55name\x00\x31s1\x00\x65value\x00\x00\x55type\x00\x41int\x00\x83\x83\x83",
			[]Value{{Kind: Struct, Members: []Value{intval("entry", 0), intval("size", 1),
				{Kind: Struct, Name: "slot", Members: []Value{{Kind: Struct, Members: []Value{
					str("name", "s1"), intval("value", 0), str("type", "int")}}}}}}}},
		{"16 deep", strings.Repeat("\x03", 16) + strings.Repeat("\x83", 16), []Value{nest(16)}},
	} {
		got, err := decodeBody([]byte(c.in))
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, %v; want %+v", c.name, got, err, c.want)
		}
	}
}

// nest is n structs, one in another.
func nest(n int) Value {
	v := Value{Kind: Struct}
	for range n - 1 {
		v = Value{Kind: Struct, Members: []Value{v}}
	}
	return v
}

func TestDecodeBodyRefuses(t *testing.T) {
	for _, c := range []struct {
		name, in, want string
	}{
		{"end outside a struct", "\x83", "record 0x83"},
		{"no end", "\x03", "body ends inside a struct"},
		{"no end after a member", "\x03\x10\x01", "body ends inside a struct"},
		{"name outside a struct", "\x55test\x00\x10\x01", "record of type 5"},
		{"name before the end", "\x03\x55test\x00\x83", "record 0x83"},
		{"two names", "\x03\x55test\x00\x25x\x00\x10\x01\x83", "record of type 5"},
		{"name without a value", "\x03\x55test\x00", "body ends inside a struct"},
		{"int of 5 bytes", "\x50\x01\x02\x03\x04\x05", "int of 5 bytes"},
		{"length in 5 bytes", "\xd0\x00\x00\x00\x00\x01\x07", "length in 5 bytes"},
		{"end mark of an int", "\x80", "length in 0 bytes"},
		{"length past the body", "\x90", "length in 1 bytes"},
		{"int past the body", "\x20\x01", "runs past the body"},
		{"str past the body", "\x71abc", "runs past the body"},
		{"str without 0", "\x21ab", "without its 0 byte"},
		{"str of no bytes", "\x01", "without its 0 byte"},
		{"struct start with a length", "\x93\x00\x83", "type 3"},
		{"double", "\x12\x05", "type 2"},
		{"array", "\x04\x10\x01\x84", "type 4"},
		{"bytes", "\x16a", "type 6"},
		{"unknown type", "\x07", "type 7"},
		{"17 deep", strings.Repeat("\x03", 17) + strings.Repeat("\x83", 17), "more than 16 deep"},
	} {
		got, err := decodeBody([]byte(c.in))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %+v, %v; want an error with %q", c.name, got, err, c.want)
		}
	}
}

func TestDecodeBodyBoundsValues(t *testing.T) {
	defer func(n int) { maxValues = n }(maxValues)
	maxValues = 4
	for _, c := range []struct {
		name, in string
		ok       bool
	}{
		{"4 ints", "\x00\x00\x00\x00", true},
		{"5 ints", "\x00\x00\x00\x00\x00", false},
		{"a struct of 3", "\x03\x00\x00\x00\x83", true},
		{"a struct of 4", "\x03\x00\x00\x00\x00\x83", false},
	} {
		got, err := decodeBody([]byte(c.in))
		if (err == nil) != c.ok || err != nil && !strings.Contains(err.Error(), "more than 4 values") {
			t.Errorf("%s: got %d values, %v; want ok %v", c.name, len(got), err, c.ok)
		}
	}
}

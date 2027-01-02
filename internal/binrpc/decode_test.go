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
	"errors"
	"io"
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
		{"str with a 4-byte length", "\xc1\x00\x00\x00\x02a\x00", []Value{str("", "a")}},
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
		// binrpc.h L398 to L401 and L822 to L827: thousandths in a long
		// long. ctl sends a long as one, as in core.shmmem's struct
		// (binrpc_run.c L1256 to L1259, core_cmd.c L587).
		{"double", "\x12\x05", []Value{{Kind: Double, Double: 0.005}}},
		{"double 0", "\x02", []Value{{Kind: Double}}},
		{"double of a long", "\x03\x65total\x00\x52\x0f\xa0\x00\x00\x00\x83",
			[]Value{{Kind: Struct, Members: []Value{{Kind: Double, Name: "total", Double: 67108864}}}}},
		{"negative double", "\x82\xff\xff\xff\xff\xff\xff\xfc\x18", []Value{{Kind: Double, Double: -1}}},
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
		{"name past the body", "\x03\x55te", "runs past the body"},
		{"name without 0", "\x03\x25ab\x10\x01\x83", "without its 0 byte"},
		{"int of 5 bytes", "\x50\x01\x02\x03\x04\x05", "int of 5 bytes"},
		{"length in 5 bytes", "\xd0\x00\x00\x00\x00\x01\x07", "length in 5 bytes"},
		{"end mark of an int", "\x80", "length in 0 bytes"},
		{"length past the body", "\x90", "length in 1 bytes"},
		{"int past the body", "\x20\x01", "runs past the body"},
		{"str past the body", "\x71abc", "runs past the body"},
		{"str without 0", "\x21ab", "without its 0 byte"},
		{"str of no bytes", "\x01", "without its 0 byte"},
		{"struct start with a length", "\x93\x00\x83", "type 3"},
		{"double of 9 bytes", "\x92\x01\x02\x03\x04\x05\x06\x07\x08\x09", "double 0x92 of 9 bytes"},
		{"double past the body", "\x42\x01", "double 0x42 of 4 bytes"},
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

func TestReadHeader(t *testing.T) {
	for _, c := range []struct {
		name, in        string
		typ             byte
		bodyLen, cookie uint32
	}{
		{"request", "\xa1\x01\x0e\x12\x34", request, 14, 0x1234},
		{"reply", "\xa1\x10\x00\x07", reply, 0, 7},
		{"4-byte numbers", "\xa1\x3f\x01\x02\x03\x04\x05\x06\x07\x08", fault, 0x01020304, 0x05060708},
	} {
		typ, bodyLen, cookie, err := readHeader(strings.NewReader(c.in + "body"))
		if err != nil || typ != c.typ || bodyLen != c.bodyLen || cookie != c.cookie {
			t.Errorf("%s: got %d, %d, %#x, %v; want %d, %d, %#x", c.name, typ, bodyLen, cookie, err, c.typ, c.bodyLen, c.cookie)
		}
	}
	for _, c := range []struct {
		name, in string
		want     error
	}{
		{"bad magic", "\xa2\x10\x00\x07", nil},
		{"no header", "", io.EOF},
		{"cut short", "\xa1\x14\x00", io.ErrUnexpectedEOF},
	} {
		_, _, _, err := readHeader(strings.NewReader(c.in))
		if err == nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
}

// ReadMessage leaves the next message in the stream.
func TestReadMessage(t *testing.T) {
	req, err := encodeRequest(7, "htable.sets", []any{"cand", 9})
	if err != nil {
		t.Fatal(err)
	}
	wrote := message(fault, 7, Value{Kind: Int, Int: 500}, Value{Kind: Str, Str: "no"})
	r := strings.NewReader(string(req) + string(wrote))
	for _, c := range []struct {
		msg  []byte
		vals []Value
	}{
		{req, []Value{{Kind: Str, Str: "htable.sets"}, {Kind: Str, Str: "cand"}, {Kind: Int, Int: 9}}},
		{wrote, []Value{{Kind: Int, Int: 500}, {Kind: Str, Str: "no"}}},
	} {
		msg, vals, err := ReadMessage(r)
		if err != nil || string(msg) != string(c.msg) || !reflect.DeepEqual(vals, c.vals) {
			t.Errorf("got %q, %+v, %v; want %q, %+v", msg, vals, err, c.msg, c.vals)
		}
	}
	for n := range req {
		want := io.ErrUnexpectedEOF
		if n == 0 {
			want = io.EOF
		}
		if _, _, err := ReadMessage(strings.NewReader(string(req[:n]))); !errors.Is(err, want) {
			t.Errorf("%d of %d bytes: %v, want %v", n, len(req), err, want)
		}
	}
	if _, _, err := ReadMessage(strings.NewReader(string(appendHeader(nil, reply, maxReply+1, 7)))); !errors.Is(err, ErrReplyTooLarge) {
		t.Errorf("too large: %v, want %v", err, ErrReplyTooLarge)
	}
}

func TestDecodeReply(t *testing.T) {
	vals, err := decodeReply(reply, []byte("\x10\x07"))
	if err != nil || !reflect.DeepEqual(vals, []Value{{Kind: Int, Int: 7}}) {
		t.Errorf("reply: got %+v, %v", vals, err)
	}
	// binrpc_run.c L693 to L696.
	_, err = decodeReply(fault, []byte("\x20\x01\xf4\x91\x0ccommand x n\x00"))
	if f, ok := errors.AsType[*Fault](err); !ok || *f != (Fault{500, "command x n"}) {
		t.Errorf("fault: got %v, want fault 500", err)
	}
	for _, c := range []struct {
		name string
		typ  byte
		body string
	}{
		{"request", request, "\x10\x07"},
		{"fault of one int", fault, "\x10\x07"},
		{"fault of two strings", fault, "\x11\x00\x11\x00"},
		{"fault of two ints", fault, "\x10\x07\x10\x07"},
		{"bad fault", fault, "\x83"},
	} {
		vals, err := decodeReply(c.typ, []byte(c.body))
		if _, ok := errors.AsType[*Fault](err); err == nil || ok {
			t.Errorf("%s: got %+v, %v; want an error that is not a fault", c.name, vals, err)
		}
	}
}

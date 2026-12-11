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
	"fmt"
)

const (
	structEnd = 0x83 // the end mark of a struct (binrpc.h L529 to L535)
	maxDepth  = 16   // structs in structs; Kamailio's replies nest 3 deep
)

// maxValues bounds the values of a reply: dlg.list has about 43 for each
// dialog, and ctl sends at most 16,384 dialogs. A variable for tests.
var maxValues = 1 << 20

// A Value is an int, a string or a struct of a reply. The Members of a
// struct are values too, and have a Name if Kamailio added them by name.
type Value struct {
	Kind    Kind
	Name    string
	Int     int32
	Str     string
	Members []Value
}

func decodeBody(b []byte) ([]Value, error) {
	d := decoder{b: b}
	var vals []Value
	for len(d.b) > 0 {
		v, err := d.value(0)
		if err != nil {
			return nil, fmt.Errorf("byte %d of the body: %w", len(b)-len(d.b), err)
		}
		vals = append(vals, v)
	}
	return vals, nil
}

type decoder struct {
	b []byte
	n int // values read
}

func (d *decoder) take(n int) []byte {
	b := d.b[:n]
	d.b = d.b[n:]
	return b
}

// value reads a record inside depth structs.
func (d *decoder) value(depth int) (Value, error) {
	d.n++
	if d.n > maxValues {
		return Value{}, fmt.Errorf("more than %d values", maxValues)
	}
	if len(d.b) > 0 && d.b[0] == byte(Struct) {
		d.take(1)
		return d.members(depth + 1)
	}
	k, n, err := d.head()
	if err != nil {
		return Value{}, err
	}
	switch k {
	case Int:
		if n > 4 {
			return Value{}, fmt.Errorf("int of %d bytes", n)
		}
		return Value{Kind: Int, Int: int32(readUint(d.take(n)))}, nil
	case Str:
		s, err := d.str(n)
		return Value{Kind: Str, Str: s}, err
	}
	return Value{}, fmt.Errorf("record of type %d, want an int, a string or a struct", k)
}

// members reads the rest of a struct, whose members may each follow a name
// (binrpc.h L73 to L91, L737 to L782).
func (d *decoder) members(depth int) (Value, error) {
	if depth > maxDepth {
		return Value{}, fmt.Errorf("structs nested more than %d deep", maxDepth)
	}
	s := Value{Kind: Struct}
	for len(d.b) == 0 || d.b[0] != structEnd {
		var name string
		if len(d.b) > 0 && Kind(d.b[0]&0xf) == avp {
			_, n, err := d.head()
			if err != nil {
				return Value{}, err
			}
			if name, err = d.str(n); err != nil {
				return Value{}, err
			}
		}
		v, err := d.value(depth)
		if err != nil {
			return Value{}, err
		}
		v.Name = name
		s.Members = append(s.Members, v)
	}
	d.take(1)
	return s, nil
}

// head reads a record's first byte and the length of its value: the size
// bits, or with the top bit set, the number in as many bytes as they say
// (binrpc.h L37 to L44).
func (d *decoder) head() (Kind, int, error) {
	if len(d.b) == 0 {
		return 0, 0, errors.New("body ends inside a struct")
	}
	h := d.take(1)[0]
	k, n := Kind(h&0xf), int(h>>4&7)
	if h&0x80 != 0 {
		// n is 0 only in a struct's end mark, and ctl writes at most 4.
		if n == 0 || n > 4 || n > len(d.b) {
			return 0, 0, fmt.Errorf("record %#x with a length in %d bytes", h, n)
		}
		n = int(readUint(d.take(n)))
	}
	if n > len(d.b) {
		return 0, 0, fmt.Errorf("record %#x of %d bytes runs past the body", h, n)
	}
	return k, n, nil
}

// str reads a string's n bytes, the last of them 0 (binrpc.h L53 to L58).
func (d *decoder) str(n int) (string, error) {
	if n == 0 || d.b[n-1] != 0 {
		return "", errors.New("string without its 0 byte")
	}
	return string(d.take(n)[:n-1]), nil
}

func readUint(b []byte) uint32 {
	var v uint32
	for _, c := range b {
		v = v<<8 | uint32(c)
	}
	return v
}

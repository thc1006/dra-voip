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
	"bytes"
	"errors"
	"fmt"
	"io"
)

const (
	reply     = 1    // binrpc.h L115
	fault     = 3    // binrpc.h L116
	structEnd = 0x83 // the end mark of a struct (binrpc.h L529 to L535)
	maxDepth  = 16   // structs in structs; Kamailio's replies nest 3 deep
)

// maxValues bounds the values of a reply: dlg.list has about 43 for each
// dialog, and ctl sends at most 16,384 dialogs. A variable for tests.
var maxValues = 1 << 20

// A Value is an int, a double, a string or a struct of a reply. The
// Members of a struct are values too, and have a Name if Kamailio added
// them by name. Kamailio sends a long as a double.
type Value struct {
	Kind    Kind
	Name    string
	Int     int32
	Double  float64
	Str     string
	Members []Value
}

// Fault is a fault reply: Kamailio's error code and message (binrpc_run.c
// L436 to L464).
type Fault struct {
	Code    int32
	Message string
}

func (f *Fault) Error() string { return fmt.Sprintf("fault %d: %s", f.Code, f.Message) }

// readHeader reads a message header and returns the message type, the body
// length and the cookie (binrpc.h L26 to L36, L615 to L662).
func readHeader(r io.Reader) (typ byte, bodyLen, cookie uint32, err error) {
	var h [10]byte
	if _, err := io.ReadFull(r, h[:2]); err != nil {
		return 0, 0, 0, err
	}
	if h[0] != magic {
		return 0, 0, 0, fmt.Errorf("header starts with %#x, want %#x", h[0], magic)
	}
	l, c := int(h[1]>>2&3)+1, int(h[1]&3)+1
	if err := readRest(r, h[2:2+l+c]); err != nil {
		return 0, 0, 0, err
	}
	return h[1] >> 4, uint32(readUint(h[2 : 2+l])), uint32(readUint(h[2+l : 2+l+c])), nil
}

// readRest fills b with a part of a message after its first byte, where
// io.EOF is not a clean end.
func readRest(r io.Reader, b []byte) error {
	_, err := io.ReadFull(r, b)
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// ReadMessage reads a message that a client or ctl wrote, and returns its
// bytes and its values: a request's are its method and its parameters, a
// fault's its code and its message.
func ReadMessage(r io.Reader) ([]byte, []Value, error) {
	var msg bytes.Buffer
	r = io.TeeReader(r, &msg)
	_, n, _, err := readHeader(r)
	if err != nil {
		return nil, nil, err
	}
	if n > maxReply {
		return nil, nil, fmt.Errorf("%w: %d bytes, more than %d", ErrReplyTooLarge, n, maxReply)
	}
	body := make([]byte, n)
	if err := readRest(r, body); err != nil {
		return nil, nil, err
	}
	vals, err := decodeBody(body)
	return msg.Bytes(), vals, err
}

// decodeReply returns the values of a reply body, or a *Fault.
func decodeReply(typ byte, body []byte) ([]Value, error) {
	if typ != reply && typ != fault {
		return nil, fmt.Errorf("message type %d, want a reply", typ)
	}
	vals, err := decodeBody(body)
	if err != nil {
		return nil, err
	}
	if typ == reply {
		return vals, nil
	}
	if len(vals) != 2 || vals[0].Kind != Int || vals[1].Kind != Str {
		return nil, errors.New("fault without a code and a message")
	}
	return nil, &Fault{Code: vals[0].Int, Message: vals[1].Str}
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
	if len(d.b) > 0 && Kind(d.b[0]&0xf) == Double {
		return d.double()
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
	return Value{}, fmt.Errorf("record of type %d, want an int, a double, a string or a struct", k)
}

// double reads a double, thousandths in a long long of as many bytes as
// its size bits say; their top bit is no length flag here (binrpc.h L398
// to L401, L713, L822 to L827).
func (d *decoder) double() (Value, error) {
	h := d.take(1)[0]
	n := int(h >> 4)
	if n > 8 || n > len(d.b) {
		return Value{}, fmt.Errorf("double %#x of %d bytes", h, n)
	}
	return Value{Kind: Double, Double: float64(int64(readUint(d.take(n)))) / 1000}, nil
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

func readUint(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v
}

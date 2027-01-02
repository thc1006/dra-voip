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
	"math"
	"strings"
	"testing"
)

// The examples in binrpc.h L46 to L80, and what L245 to L261 and L461 to
// L469 write for the others.
func TestAppendRecord(t *testing.T) {
	for _, c := range []struct {
		name string
		got  []byte
		want string
	}{
		{"int 0x1234", appendInt(nil, 0x1234), "\x20\x12\x34"},
		{"int 7", appendInt(nil, 7), "\x10\x07"},
		{"int 0", appendInt(nil, 0), "\x00"},
		{"int -1", appendInt(nil, -1), "\x40\xff\xff\xff\xff"},
		{"int max", appendInt(nil, math.MaxInt32), "\x40\x7f\xff\xff\xff"},
		{"str abcdef", appendStr(nil, Str, "abcdef"), "\x71abcdef\x00"},
		{"str abcdefhij", appendStr(nil, Str, "abcdefhij"), "\x91\x0aabcdefhij\x00"},
		{"empty str", appendStr(nil, Str, ""), "\x11\x00"},
		{"str of 300", appendStr(nil, Str, strings.Repeat("a", 300)), "\xa1\x01\x2d" + strings.Repeat("a", 300) + "\x00"},
		{"avp name", appendStr(nil, avp, "test"), "\x55test\x00"},
	} {
		if string(c.got) != c.want {
			t.Errorf("%s: got % x, want % x", c.name, c.got, c.want)
		}
	}
}

func TestEncodeRequest(t *testing.T) {
	for _, c := range []struct {
		name   string
		cookie uint32
		method string
		params []any
		want   string
	}{
		// The type and the two sizes share byte 1 (binrpc.h L330 to L332).
		{"no params", 0x1234, "core.uptime", nil, "\xa1\x01\x0e\x12\x34" + "\x91\x0ccore.uptime\x00"},
		{"cookie 0", 0, "core.uptime", nil, "\xa1\x00\x0e\x00" + "\x91\x0ccore.uptime\x00"},
		{"4-byte cookie", 0xdeadbeef, "x", nil, "\xa1\x03\x03\xde\xad\xbe\xef" + "\x21x\x00"},
		{"params", 7, "htable.seti", []any{"admb", "s1", 0},
			"\xa1\x00\x19\x07" + "\x91\x0chtable.seti\x00" + "\x51admb\x00" + "\x31s1\x00" + "\x00"},
		{"negative int", 1, "x", []any{-2}, "\xa1\x00\x08\x01" + "\x21x\x00" + "\x40\xff\xff\xff\xfe"},
		{"int limits", 1, "x", []any{math.MinInt32, math.MaxInt32}, "\xa1\x00\x0d\x01" + "\x21x\x00" + "\x40\x80\x00\x00\x00" + "\x40\x7f\xff\xff\xff"},
		{"2-byte length", 1, "x", []any{strings.Repeat("a", 300)},
			"\xa1\x04\x01\x33\x01" + "\x21x\x00" + "\xa1\x01\x2d" + strings.Repeat("a", 300) + "\x00"},
	} {
		got, err := encodeRequest(c.cookie, c.method, c.params)
		if err != nil || string(got) != c.want {
			t.Errorf("%s: got % x, %v; want % x", c.name, got, err, c.want)
		}
	}
}

func TestEncodeRequestRefuses(t *testing.T) {
	for _, c := range []struct {
		name   string
		params []any
		want   string
	}{
		{"int over 32 bits", []any{math.MaxInt32 + 1}, "does not fit in 32 bits"},
		{"int under 32 bits", []any{math.MinInt32 - 1}, "does not fit in 32 bits"},
		{"int64", []any{int64(1)}, "type int64"},
		{"float", []any{1.5}, "type float64"},
		{"too long", []any{strings.Repeat("a", maxRequest)}, "more than 65535"},
	} {
		got, err := encodeRequest(1, "x", c.params)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got % .20x, %v; want an error with %q", c.name, got, err, c.want)
		}
	}
	// The largest request ctl takes.
	long := strings.Repeat("a", maxRequest-5-3-1)
	if got, err := encodeRequest(1, long, nil); err != nil || len(got) != maxRequest || !bytes.HasSuffix(got, []byte("a\x00")) {
		t.Errorf("request of %d bytes: %v", len(got), err)
	}
}

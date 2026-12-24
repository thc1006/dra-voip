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

// Package binrpc calls RPCs over the binrpc protocol of Kamailio's ctl
// module, as Kamailio 6.1.6 speaks it on a unix stream socket. Line numbers
// in comments are of that release's src/modules/ctl and utils/kamcmd.
package binrpc

import (
	"fmt"
	"math"
	"math/bits"
)

// Kind is the type of a binrpc record (binrpc.h L119 to L125).
type Kind uint8

const (
	Int    Kind = 0
	Str    Kind = 1
	Double Kind = 2
	Struct Kind = 3
	avp    Kind = 5
)

const (
	magic      = 0xa1  // 0xA, then version 1 (binrpc.h L101, L102)
	request    = 0     // a message type (binrpc.h L114)
	maxRequest = 65535 // ctl's stream buffer (io_listener.c L55, L477 to L482)
)

// encodeRequest returns the message that calls method with params, each an
// int or a string (kamcmd.c L597 to L623).
func encodeRequest(cookie uint32, method string, params []any) ([]byte, error) {
	body := appendStr(nil, Str, method)
	for _, p := range params {
		switch p := p.(type) {
		case string:
			body = appendStr(body, Str, p)
		case int:
			if p < math.MinInt32 || p > math.MaxInt32 {
				return nil, fmt.Errorf("%d does not fit in 32 bits", p)
			}
			body = appendInt(body, int32(p))
		default:
			return nil, fmt.Errorf("parameter of type %T, want int or string", p)
		}
	}
	msg := append(appendHeader(nil, request, uint32(len(body)), cookie), body...)
	if len(msg) > maxRequest {
		return nil, fmt.Errorf("request of %d bytes, more than %d", len(msg), maxRequest)
	}
	return msg, nil
}

// appendHeader appends a message header: magic and version, the message type
// and how many bytes each of the body length and the cookie take, then the
// two, big-endian, in at least one byte (binrpc.h L26 to L36, L319 to L339).
func appendHeader(b []byte, typ byte, bodyLen, cookie uint32) []byte {
	l, c := max(1, size(bodyLen)), max(1, size(cookie))
	b = append(b, magic, typ<<4|byte(l-1)<<2|byte(c-1))
	return appendUint(appendUint(b, bodyLen, l), cookie, c)
}

// size is the number of bytes v takes without its leading zero bytes.
func size(v uint32) int { return (bits.Len32(v) + 7) / 8 }

// appendUint appends the last n bytes of v, big-endian.
func appendUint(b []byte, v uint32, n int) []byte {
	for i := n - 1; i >= 0; i-- {
		b = append(b, byte(v>>(8*i)))
	}
	return b
}

// appendInt appends an int record: its size in the first byte, then the
// int in as few bytes as it takes, none for 0 (binrpc.h L37 to L51, L245 to
// L261).
func appendInt(b []byte, v int32) []byte {
	n := size(uint32(v))
	return appendUint(append(b, byte(n)<<4|byte(Int)), uint32(v), n)
}

// appendStr appends a record of kind Str or avp: s and a 0 byte, whose
// length goes in the first byte when it is under 8, else in the bytes after
// it (binrpc.h L53 to L58, L77, L451 to L480).
func appendStr(b []byte, k Kind, s string) []byte {
	l := uint32(len(s) + 1)
	if l < 8 {
		b = append(b, byte(l)<<4|byte(k))
	} else {
		b = appendUint(append(b, byte(8|size(l))<<4|byte(k)), l, size(l))
	}
	return append(append(b, s...), 0)
}

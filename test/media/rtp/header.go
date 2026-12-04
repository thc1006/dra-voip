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

// Package rtp parses RTP headers and counts RTP loss between capture points.
package rtp

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// ErrNotRTP is wrapped by every Parse error.
var ErrNotRTP = errors.New("not RTP")

// Header is the fixed RTP header (RFC 3550 section 5.1).
type Header struct {
	Version                    uint8
	Padding, Extension, Marker bool
	CSRCCount                  uint8
	PayloadType                uint8
	Seq                        uint16
	Timestamp                  uint32
	SSRC                       uint32
}

// Parse returns the header of an RTP packet and its payload without the
// CSRC list, header extension and padding. RTCP is not RTP.
func Parse(b []byte) (Header, []byte, error) {
	if len(b) < 12 {
		return Header{}, nil, fmt.Errorf("%w: %d bytes", ErrNotRTP, len(b))
	}
	h := Header{
		Version:     b[0] >> 6,
		Padding:     b[0]&0x20 != 0,
		Extension:   b[0]&0x10 != 0,
		CSRCCount:   b[0] & 0x0f,
		Marker:      b[1]&0x80 != 0,
		PayloadType: b[1] & 0x7f,
		Seq:         binary.BigEndian.Uint16(b[2:]),
		Timestamp:   binary.BigEndian.Uint32(b[4:]),
		SSRC:        binary.BigEndian.Uint32(b[8:]),
	}
	if h.Version != 2 {
		return Header{}, nil, fmt.Errorf("%w: version %d", ErrNotRTP, h.Version)
	}
	// RFC 5761 section 4: a second byte of 192 to 223 is an RTCP packet type.
	if b[1] >= 192 && b[1] <= 223 {
		return Header{}, nil, fmt.Errorf("%w: RTCP packet type %d", ErrNotRTP, b[1])
	}
	off := 12 + 4*int(h.CSRCCount)
	if off > len(b) {
		return Header{}, nil, fmt.Errorf("%w: %d CSRCs in %d bytes", ErrNotRTP, h.CSRCCount, len(b))
	}
	if h.Extension {
		if off+4 > len(b) {
			return Header{}, nil, fmt.Errorf("%w: extension header beyond %d bytes", ErrNotRTP, len(b))
		}
		off += 4 + 4*int(binary.BigEndian.Uint16(b[off+2:]))
		if off > len(b) {
			return Header{}, nil, fmt.Errorf("%w: extension beyond %d bytes", ErrNotRTP, len(b))
		}
	}
	end := len(b)
	if h.Padding {
		n := int(b[end-1])
		if n == 0 || n > end-off {
			return Header{}, nil, fmt.Errorf("%w: padding count %d with %d bytes after the header", ErrNotRTP, n, end-off)
		}
		end -= n
	}
	return h, b[off:end], nil
}

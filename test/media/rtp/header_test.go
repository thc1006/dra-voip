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

package rtp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

// rtpHeader returns a 12-byte RTP header: marker set, payload type 0,
// sequence 0xfffe, timestamp 0x01020304 and SSRC 0xdeadbeef.
func rtpHeader(first byte) []byte {
	b := []byte{first, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint16(b[2:], 0xfffe)
	binary.BigEndian.PutUint32(b[4:], 0x01020304)
	binary.BigEndian.PutUint32(b[8:], 0xdeadbeef)
	return b
}

func TestParse(t *testing.T) {
	base := Header{Version: 2, Marker: true, PayloadType: 0, Seq: 0xfffe, Timestamp: 0x01020304, SSRC: 0xdeadbeef}
	withCSRC, withExt, withPad := base, base, base
	withCSRC.CSRCCount = 2
	withExt.Extension = true
	withPad.Padding = true
	for _, c := range []struct {
		name        string
		pkt         []byte
		want        Header
		wantPayload []byte
	}{
		{"plain", append(rtpHeader(0x80), 1, 2, 3), base, []byte{1, 2, 3}},
		{"csrc", append(append(rtpHeader(0x82), make([]byte, 8)...), 4, 5), withCSRC, []byte{4, 5}},
		{"extension", append(append(rtpHeader(0x90), 0xbe, 0xde, 0, 1, 9, 9, 9, 9), 6, 7), withExt, []byte{6, 7}},
		{"padding", append(rtpHeader(0xa0), 1, 2, 0, 0, 3), withPad, []byte{1, 2}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, payload, err := Parse(c.pkt)
			if err != nil {
				t.Fatal(err)
			}
			if h != c.want {
				t.Errorf("header %+v, want %+v", h, c.want)
			}
			if !bytes.Equal(payload, c.wantPayload) {
				t.Errorf("payload %v, want %v", payload, c.wantPayload)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	for _, c := range []struct {
		name string
		pkt  []byte
	}{
		{"version 1", rtpHeader(0x40)},
		{"11 bytes", rtpHeader(0x80)[:11]},
		{"csrc beyond packet", append(rtpHeader(0x8f), make([]byte, 8)...)},
		{"extension beyond packet", append(rtpHeader(0x90), 0xbe, 0xde, 0, 2, 9, 9, 9, 9)},
		{"padding count 0", append(rtpHeader(0xa0), 1, 2, 0)},
		{"padding count beyond payload", append(rtpHeader(0xa0), 1, 2, 4)},
		{"RTCP sender report", append([]byte{0x80, 200, 0, 6}, make([]byte, 24)...)},
		{"RTCP receiver report", append([]byte{0x81, 201, 0, 7}, make([]byte, 28)...)},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, _, err := Parse(c.pkt); !errors.Is(err, ErrNotRTP) {
				t.Errorf("Parse = %v, want ErrNotRTP", err)
			}
		})
	}
}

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

package main

import (
	"encoding/binary"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/nat"
)

// attr is a netlink attribute, padded to four bytes.
func attr(typ uint16, payload ...byte) []byte {
	b := binary.NativeEndian.AppendUint16(nil, uint16(4+len(payload)))
	b = binary.NativeEndian.AppendUint16(b, typ)
	b = append(b, payload...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

const nested = 0x8000

func tupleAttr(typ uint16, proto byte, src, dst string) []byte {
	s, d := netip.MustParseAddrPort(src), netip.MustParseAddrPort(dst)
	ip := slices.Concat(attr(ctaIPv4Src, s.Addr().AsSlice()...), attr(ctaIPv4Dst, d.Addr().AsSlice()...))
	pr := slices.Concat(attr(ctaProtoNum, proto), attr(ctaProtoSrc, binary.BigEndian.AppendUint16(nil, s.Port())...),
		attr(ctaProtoDst, binary.BigEndian.AppendUint16(nil, d.Port())...))
	return attr(typ|nested, slices.Concat(attr(ctaTupleIP|nested, ip...), attr(ctaTupleProto|nested, pr...))...)
}

// message is the payload of a ctnetlink event of the caller's RTP flow
// through the NAT, with protocol proto.
func message(proto byte) []byte {
	return slices.Concat([]byte{2, 0, 0, 0},
		tupleAttr(ctaTupleOrig, proto, "10.77.11.21:4000", "10.77.10.11:20114"),
		tupleAttr(ctaTupleReply, proto, "10.77.10.11:20114", "10.77.10.21:40035"),
		attr(ctaTimeout, 0, 0, 0, 30), attr(ctaID, binary.BigEndian.AppendUint32(nil, 3735928559)...))
}

func TestEvent(t *testing.T) {
	at := time.Date(2026, 12, 16, 9, 0, 0, 5, time.UTC)
	want := "ipv4 2 udp 17 30 src=10.77.11.21 dst=10.77.10.11 sport=4000 dport=20114 src=10.77.10.11 dst=10.77.10.21 " +
		"sport=20114 dport=40035 event=NEW id=3735928559 at=2026-12-16T09:00:00.000000005Z"
	line, ok := event(at, subsysCT<<8|msgNew, message(protoUDP))
	if !ok || line != want {
		t.Fatalf("event = %q, %t; want %q", line, ok, want)
	}
	// The table's own parser reads the line.
	ms, err := nat.ParseConntrack(line)
	if err != nil || len(ms) != 1 || ms[0].Outer != netip.MustParseAddrPort("10.77.10.21:40035") || ms[0].Timeout != 30 {
		t.Errorf("ParseConntrack(%q) = %+v, %v", line, ms, err)
	}
	if line, _ := event(at, subsysCT<<8|msgDelete, message(protoUDP)); !strings.HasSuffix(line, " event=DESTROY id=3735928559 at=2026-12-16T09:00:00.000000005Z") {
		t.Errorf("delete: %q", line)
	}
	for name, tc := range map[string]struct {
		typ uint16
		b   []byte
	}{
		"get":       {subsysCT<<8 | 1, message(protoUDP)},
		"tcp":       {subsysCT<<8 | msgNew, message(6)},
		"no id":     {subsysCT<<8 | msgNew, message(protoUDP)[:len(message(protoUDP))-8]},
		"truncated": {subsysCT<<8 | msgNew, message(protoUDP)[:20]},
		"short":     {subsysCT<<8 | msgNew, []byte{2}},
	} {
		if line, ok := event(at, tc.typ, tc.b); ok {
			t.Errorf("%s: %q", name, line)
		}
	}
}

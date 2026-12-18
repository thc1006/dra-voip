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
	"fmt"
	"net/netip"
	"time"
)

// ctnetlink's message types, attributes and multicast groups.
const (
	subsysCT       = 1
	msgNew         = 0
	msgDelete      = 2
	ctaTupleOrig   = 1
	ctaTupleReply  = 2
	ctaTimeout     = 7
	ctaID          = 12
	ctaTupleIP     = 1
	ctaTupleProto  = 2
	ctaIPv4Src     = 1
	ctaIPv4Dst     = 2
	ctaProtoNum    = 1
	ctaProtoSrc    = 2
	ctaProtoDst    = 3
	groupNew       = 1
	groupDestroy   = 3
	protoUDP       = 17
	attrTypeMask   = 0x3fff
	nfgenmsgLength = 4
)

// event formats the ctnetlink message of type typ with payload b, received
// at at, as a line of /proc/net/nf_conntrack with the event, the entry's
// id and the time after it. ok is false unless it is a NEW or DESTROY
// event of an IPv4 UDP flow.
func event(at time.Time, typ uint16, b []byte) (line string, ok bool) {
	name := map[uint16]string{subsysCT<<8 | msgNew: "NEW", subsysCT<<8 | msgDelete: "DESTROY"}[typ]
	if name == "" || len(b) < nfgenmsgLength {
		return "", false
	}
	a := attrs(b[nfgenmsgLength:])
	src, dst, ok1 := tuple(a[ctaTupleOrig])
	rsrc, rdst, ok2 := tuple(a[ctaTupleReply])
	if !ok1 || !ok2 || len(a[ctaID]) != 4 {
		return "", false
	}
	var timeout uint32
	if len(a[ctaTimeout]) == 4 {
		timeout = binary.BigEndian.Uint32(a[ctaTimeout])
	}
	return fmt.Sprintf("ipv4 2 udp 17 %d src=%s dst=%s sport=%d dport=%d src=%s dst=%s sport=%d dport=%d event=%s id=%d at=%s",
		timeout, src.Addr(), dst.Addr(), src.Port(), dst.Port(), rsrc.Addr(), rdst.Addr(), rsrc.Port(), rdst.Port(),
		name, binary.BigEndian.Uint32(a[ctaID]), at.UTC().Format(time.RFC3339Nano)), true
}

// tuple reads a nested tuple attribute; ok is false unless it is IPv4 UDP.
func tuple(b []byte) (src, dst netip.AddrPort, ok bool) {
	t := attrs(b)
	ip, proto := attrs(t[ctaTupleIP]), attrs(t[ctaTupleProto])
	s, ok1 := netip.AddrFromSlice(ip[ctaIPv4Src])
	d, ok2 := netip.AddrFromSlice(ip[ctaIPv4Dst])
	sp, dp := proto[ctaProtoSrc], proto[ctaProtoDst]
	if !ok1 || !ok2 || !s.Is4() || len(proto[ctaProtoNum]) != 1 || proto[ctaProtoNum][0] != protoUDP || len(sp) != 2 || len(dp) != 2 {
		return src, dst, false
	}
	return netip.AddrPortFrom(s, binary.BigEndian.Uint16(sp)), netip.AddrPortFrom(d, binary.BigEndian.Uint16(dp)), true
}

// attrs returns the netlink attributes in b by type. Their headers are in
// host byte order; a truncated attribute ends the list.
func attrs(b []byte) map[uint16][]byte {
	m := map[uint16][]byte{}
	for len(b) >= 4 {
		n := int(binary.NativeEndian.Uint16(b))
		if n < 4 || n > len(b) {
			break
		}
		m[binary.NativeEndian.Uint16(b[2:])&attrTypeMask] = b[4:n]
		b = b[min(len(b), (n+3)&^3):]
	}
	return m
}

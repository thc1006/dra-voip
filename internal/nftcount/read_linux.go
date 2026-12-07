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

package nftcount

import (
	"encoding/binary"
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

const (
	sizeofGenMsg = 4 // struct nfgenmsg
	nlaTypeMask  = 0x3fff
	nfprotoInet  = 1 // NFPROTO_INET
)

var native = binary.NativeEndian

var errInterrupted = errors.New("nftcount: dump interrupted by a ruleset change")

// request is a dump request of the inet family for an nf_tables message type.
func request(typ uint16, seq uint32, attrs ...[]byte) []byte {
	b := make([]byte, unix.NLMSG_HDRLEN+sizeofGenMsg, 64)
	native.PutUint16(b[4:], unix.NFNL_SUBSYS_NFTABLES<<8|typ)
	native.PutUint16(b[6:], unix.NLM_F_REQUEST|unix.NLM_F_DUMP)
	native.PutUint32(b[8:], seq)
	b[unix.NLMSG_HDRLEN] = nfprotoInet
	b[unix.NLMSG_HDRLEN+1] = unix.NFNETLINK_V0
	for _, a := range attrs {
		b = append(b, a...)
	}
	native.PutUint32(b, uint32(len(b)))
	return b
}

func attr(typ uint16, data []byte) []byte {
	b := native.AppendUint16(nil, uint16(4+len(data)))
	b = native.AppendUint16(b, typ)
	b = append(b, data...)
	return append(b, make([]byte, (4-len(b)%4)%4)...)
}

// attrs indexes netlink attributes by type.
func attrs(b []byte) (map[uint16][]byte, error) {
	m := map[uint16][]byte{}
	for len(b) >= 4 {
		l := int(native.Uint16(b))
		if l < 4 || l > len(b) {
			return nil, fmt.Errorf("nftcount: attribute length %d of %d", l, len(b))
		}
		m[native.Uint16(b[2:])&nlaTypeMask] = b[4:l]
		b = b[min((l+3)&^3, len(b)):]
	}
	return m, nil
}

func str(b []byte) string {
	if len(b) == 0 || b[len(b)-1] != 0 {
		return "\x00" // matches no name
	}
	return string(b[:len(b)-1])
}

// parse calls each for every message of type typ in one datagram of a dump
// and reports whether the datagram ended the dump.
func parse(b []byte, seq uint32, typ uint16, each func(family uint8, a map[uint16][]byte) error) (bool, error) {
	for len(b) > 0 {
		if len(b) < unix.NLMSG_HDRLEN {
			return false, errors.New("nftcount: short netlink header")
		}
		l := int(native.Uint32(b))
		if l < unix.NLMSG_HDRLEN || l > len(b) {
			return false, fmt.Errorf("nftcount: netlink message length %d of %d", l, len(b))
		}
		t, flags, body := native.Uint16(b[4:]), native.Uint16(b[6:]), b[unix.NLMSG_HDRLEN:l]
		if s := native.Uint32(b[8:]); s != seq {
			return false, fmt.Errorf("nftcount: sequence %d, want %d", s, seq)
		}
		if flags&unix.NLM_F_DUMP_INTR != 0 {
			return false, errInterrupted
		}
		switch {
		case t == unix.NLMSG_DONE || t == unix.NLMSG_ERROR:
			if len(body) < 4 {
				return false, errors.New("nftcount: short error code")
			}
			code := int32(native.Uint32(body))
			if t == unix.NLMSG_DONE && code == 0 {
				return true, nil
			}
			return false, fmt.Errorf("nftcount: netlink message type %d: %w", t, unix.Errno(-code))
		case t == unix.NFNL_SUBSYS_NFTABLES<<8|typ && len(body) >= sizeofGenMsg:
			a, err := attrs(body[sizeofGenMsg:])
			if err != nil {
				return false, err
			}
			if err := each(body[0], a); err != nil {
				return false, err
			}
		default:
			return false, fmt.Errorf("nftcount: unexpected netlink message type %#x", t)
		}
		b = b[min((l+3)&^3, len(b)):]
	}
	return false, nil
}

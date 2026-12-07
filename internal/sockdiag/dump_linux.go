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

package sockdiag

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"

	"golang.org/x/sys/unix"
)

const (
	sizeofReq     = 56 // struct inet_diag_req_v2
	sizeofDiagMsg = 72 // struct inet_diag_msg
)

var native = binary.NativeEndian

// parse appends the sockets of one datagram to d and reports whether the
// datagram ended the dump.
func parse(b []byte, seq uint32, p Proto, d *Dump) (bool, error) {
	for len(b) > 0 {
		if len(b) < unix.NLMSG_HDRLEN {
			return false, errors.New("sockdiag: short netlink header")
		}
		l := int(native.Uint32(b))
		if l < unix.NLMSG_HDRLEN || l > len(b) {
			return false, fmt.Errorf("sockdiag: netlink message length %d of %d", l, len(b))
		}
		typ, flags, body := native.Uint16(b[4:]), native.Uint16(b[6:]), b[unix.NLMSG_HDRLEN:l]
		if s := native.Uint32(b[8:]); s != seq {
			return false, fmt.Errorf("sockdiag: sequence %d, want %d", s, seq)
		}
		if flags&unix.NLM_F_DUMP_INTR != 0 {
			return false, errors.New("sockdiag: dump interrupted")
		}
		switch typ {
		case unix.NLMSG_DONE, unix.NLMSG_ERROR:
			if len(body) < 4 {
				return false, errors.New("sockdiag: short error code")
			}
			code := int32(native.Uint32(body))
			if typ == unix.NLMSG_DONE && code == 0 {
				return true, nil
			}
			return false, fmt.Errorf("sockdiag: netlink message type %d: %w", typ, unix.Errno(-code))
		case unix.SOCK_DIAG_BY_FAMILY:
			s, err := socket(body, p)
			if err != nil {
				return false, err
			}
			d.Sockets = append(d.Sockets, s)
		default:
			return false, fmt.Errorf("sockdiag: unexpected netlink message type %d", typ)
		}
		b = b[min((l+3)&^3, len(b)):]
	}
	return false, nil
}

func socket(b []byte, p Proto) (Socket, error) {
	if len(b) < sizeofDiagMsg {
		return Socket{}, errors.New("sockdiag: short inet_diag_msg")
	}
	s := Socket{Family: b[0], Proto: p, State: b[1], Inode: uint64(native.Uint32(b[68:]))}
	var a netip.Addr
	switch s.Family {
	case unix.AF_INET:
		a = netip.AddrFrom4([4]byte(b[8:12]))
	case unix.AF_INET6:
		a = netip.AddrFrom16([16]byte(b[8:24]))
	default:
		return Socket{}, fmt.Errorf("sockdiag: address family %d", s.Family)
	}
	s.Local = netip.AddrPortFrom(a, binary.BigEndian.Uint16(b[4:]))
	return s, nil
}

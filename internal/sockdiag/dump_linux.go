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
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	sizeofReq     = 56 // struct inet_diag_req_v2
	sizeofDiagMsg = 72 // struct inet_diag_msg

	inetDiagSKV6Only = 11 // INET_DIAG_SKV6ONLY
	nlaTypeMask      = 0x3fff

	inetDiagReqBytecode = 1 // INET_DIAG_REQ_BYTECODE
	inetDiagBCJmp       = 1 // INET_DIAG_BC_JMP
	inetDiagBCSGE       = 2 // INET_DIAG_BC_S_GE
	inetDiagBCSLE       = 3 // INET_DIAG_BC_S_LE
	inetDiagBCSCond     = 7 // INET_DIAG_BC_S_COND

	maxFiltered = 1 << 10 // longest filtered datagram the kernel cannot have cut short
)

var native = binary.NativeEndian

// conn is a sock_diag socket. recv reports the netlink port ID of the
// sender, which is 0 for the kernel.
type conn interface {
	send(b []byte) error
	recv(b []byte) (n int, trunc bool, sender uint32, err error)
}

// Read dumps the sockets of p in the current network namespace.
func Read(ctx context.Context, p Proto) (Dump, error) {
	c, err := dialNetlink(ctx)
	if err != nil {
		return Dump{}, err
	}
	defer func() { _ = c.close() }()
	return read(ctx, c, p, nil)
}

// ReadPorts dumps the sockets of p on local ports first to last that are
// bound to bind, an IPv4 address other than 0.0.0.0, to 0.0.0.0, to either
// mapped into IPv6, or to ::. The kernel leaves out the others, and the
// dump is Complete only if the answer of each family fits in one short
// datagram.
func ReadPorts(ctx context.Context, p Proto, bind netip.Addr, first, last uint16) (Dump, error) {
	return readFiltered(ctx, p, bind, filter(bind, first, last))
}

// ReadBound is ReadPorts without the sockets on 0.0.0.0 and ::.
func ReadBound(ctx context.Context, p Proto, bind netip.Addr, first, last uint16) (Dump, error) {
	return readFiltered(ctx, p, bind, boundFilter(bind, first, last))
}

func readFiltered(ctx context.Context, p Proto, bind netip.Addr, bc []byte) (Dump, error) {
	if !bind.Is4() || bind.IsUnspecified() {
		return Dump{}, fmt.Errorf("sockdiag: %v is not an IPv4 address other than 0.0.0.0", bind)
	}
	c, err := dialNetlink(ctx)
	if err != nil {
		return Dump{}, err
	}
	defer func() { _ = c.close() }()
	return read(ctx, c, p, bc)
}

// filter is the bytecode that ss sends for "sport >= :first and sport <=
// :last and (src bind or src 0.0.0.0 or src [::])". An op that matches
// goes on to the next one; a jump past the end rejects the socket.
func filter(bind netip.Addr, first, last uint16) []byte {
	b := op(nil, inetDiagBCSGE, 8, 88)
	b = op(b, 0, 0, first)
	b = op(b, inetDiagBCSLE, 8, 80)
	b = op(b, 0, 0, last)
	b = op(b, inetDiagBCSCond, 16, 20)
	b = hostcond(b, unix.AF_INET, 32, bind.AsSlice())
	b = op(b, inetDiagBCJmp, 4, 20)
	b = op(b, inetDiagBCSCond, 16, 20)
	b = hostcond(b, unix.AF_INET, 32, make([]byte, 4))
	b = op(b, inetDiagBCJmp, 4, 32)
	b = op(b, inetDiagBCSCond, 28, 32)
	return hostcond(b, unix.AF_INET6, 128, make([]byte, 16))
}

// boundFilter is filter without "or src 0.0.0.0 or src [::]".
func boundFilter(bind netip.Addr, first, last uint16) []byte {
	b := op(nil, inetDiagBCSGE, 8, 36)
	b = op(b, 0, 0, first)
	b = op(b, inetDiagBCSLE, 8, 28)
	b = op(b, 0, 0, last)
	b = op(b, inetDiagBCSCond, 16, 20)
	return hostcond(b, unix.AF_INET, 32, bind.AsSlice())
}

// op appends a struct inet_diag_bc_op.
func op(b []byte, code, yes uint8, no uint16) []byte {
	return native.AppendUint16(append(b, code, yes), no)
}

// hostcond appends a struct inet_diag_hostcond for any port.
func hostcond(b []byte, family, prefix uint8, addr []byte) []byte {
	b = append(b, family, prefix, 0, 0)
	b = native.AppendUint32(b, ^uint32(0))
	return append(b, addr...)
}

// read dumps the IPv4 and IPv6 sockets of p in every state, with the
// bytecode filter bc if it is not nil. The dump is Complete only when both
// families ended with NLMSG_DONE.
func read(ctx context.Context, c conn, p Proto, bc []byte) (Dump, error) {
	var d Dump
	var proto uint8
	switch p {
	case UDP:
		proto = unix.IPPROTO_UDP
	case TCP:
		proto = unix.IPPROTO_TCP
	default:
		return d, fmt.Errorf("sockdiag: unsupported protocol %d", p)
	}
	buf := make([]byte, 64<<10)
	for i, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		seq := uint32(i + 1)
		if err := c.send(request(family, proto, seq, bc)); err != nil {
			return d, err
		}
		for end := false; !end; {
			n, trunc, sender, err := c.recv(buf)
			switch {
			case ctx.Err() != nil:
				return d, ctx.Err()
			case err != nil:
				return d, err
			case trunc:
				return d, errors.New("sockdiag: truncated datagram")
			case sender != 0:
				return d, fmt.Errorf("sockdiag: datagram from port %d, not the kernel", sender)
			}
			if end, err = parse(buf[:n], seq, p, &d); err != nil {
				return d, err
			}
			if bc != nil && n > maxFiltered {
				return d, nil // not Complete
			}
		}
	}
	d.Complete = true
	return d, nil
}

func request(family, proto uint8, seq uint32, bc []byte) []byte {
	b := make([]byte, unix.NLMSG_HDRLEN+sizeofReq)
	if bc != nil {
		b = native.AppendUint16(b, uint16(4+len(bc)))
		b = native.AppendUint16(b, inetDiagReqBytecode)
		b = append(b, bc...)
	}
	native.PutUint32(b, uint32(len(b)))
	native.PutUint16(b[4:], unix.SOCK_DIAG_BY_FAMILY)
	native.PutUint16(b[6:], unix.NLM_F_REQUEST|unix.NLM_F_DUMP)
	native.PutUint32(b[8:], seq)
	r := b[unix.NLMSG_HDRLEN:]
	r[0], r[1] = family, proto
	native.PutUint32(r[4:], ^uint32(0)) // all states, TCP_BOUND_INACTIVE too
	return b
}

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
	s := Socket{Family: b[0], Proto: p, State: b[1], UID: native.Uint32(b[64:]), Inode: uint64(native.Uint32(b[68:]))}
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
	// The kernel sends INET_DIAG_SKV6ONLY only for IPv6 sockets in LISTEN
	// or CLOSE; without it V6Only stays false, the conservative side.
	for b = b[sizeofDiagMsg:]; len(b) >= 4; {
		l := int(native.Uint16(b))
		if l < 4 || l > len(b) {
			return Socket{}, fmt.Errorf("sockdiag: attribute length %d of %d", l, len(b))
		}
		if native.Uint16(b[2:])&nlaTypeMask == inetDiagSKV6Only && l > 4 {
			s.V6Only = b[4] != 0
		}
		b = b[min((l+3)&^3, len(b)):]
	}
	return s, nil
}

// free reports whether no socket of p on port is bound to bind, nor to
// 0.0.0.0 or a dual-stack [::], with which a bind to prober collides. A
// socket on prober is in no scan of bind and in no listener's way.
func free(ctx context.Context, p Proto, bind netip.Addr, port uint16) (bool, error) {
	d, err := ReadBound(ctx, p, bind, port, port)
	if err != nil || !d.Complete || len(d.Sockets) > 0 {
		return false, err
	}
	typ := unix.SOCK_DGRAM
	if p == TCP {
		typ = unix.SOCK_STREAM
	}
	fd, err := unix.Socket(unix.AF_INET, typ|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(fd) }()
	err = unix.Bind(fd, &unix.SockaddrInet4{Addr: prober, Port: int(port)})
	if errors.Is(err, unix.EADDRINUSE) {
		return false, nil
	}
	return err == nil, err
}

// prober is a loopback address that no listener of a block uses.
var prober = [4]byte{127, 255, 255, 254}

type nlConn struct {
	f    *os.File
	rc   syscall.RawConn
	stop func() bool
}

func dialNetlink(ctx context.Context) (*nlConn, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.NETLINK_SOCK_DIAG)
	if err != nil {
		return nil, fmt.Errorf("sockdiag: %w", err)
	}
	f := os.NewFile(uintptr(fd), "sock_diag")
	rc, err := f.SyscallConn()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = f.SetDeadline(time.Now()) })
	return &nlConn{f: f, rc: rc, stop: stop}, nil
}

func (c *nlConn) send(b []byte) error {
	var serr error
	err := c.rc.Write(func(fd uintptr) bool {
		serr = unix.Sendto(int(fd), b, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK})
		return serr != unix.EAGAIN
	})
	if err == nil {
		err = serr
	}
	return err
}

func (c *nlConn) recv(b []byte) (int, bool, uint32, error) {
	var n, flags int
	var from unix.Sockaddr
	var rerr error
	err := c.rc.Read(func(fd uintptr) bool {
		n, _, flags, from, rerr = unix.Recvmsg(int(fd), b, nil, 0)
		return rerr != unix.EAGAIN
	})
	if err == nil {
		err = rerr
	}
	if err != nil {
		return 0, false, 0, err
	}
	sender := ^uint32(0)
	if sa, ok := from.(*unix.SockaddrNetlink); ok {
		sender = sa.Pid
	}
	return n, flags&unix.MSG_TRUNC != 0, sender, nil
}

func (c *nlConn) close() error {
	c.stop()
	return c.f.Close()
}

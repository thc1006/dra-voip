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
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	sizeofGenMsg    = 4 // struct nfgenmsg
	nlaTypeMask     = 0x3fff
	nfprotoInet     = 1 // NFPROTO_INET
	nftaObjHandle   = 6 // NFTA_OBJ_HANDLE
	nftaTableHandle = 4 // NFTA_TABLE_HANDLE
)

var native = binary.NativeEndian

var (
	// ErrNotFound means the table, or the counter in it, does not exist.
	ErrNotFound = errors.New("nftcount: not found")
	// ErrUnreferenced means no rule uses the counter, so it counts nothing.
	ErrUnreferenced = errors.New("nftcount: counter not used by any rule")
	errInterrupted  = errors.New("nftcount: dump interrupted by a ruleset change")
)

// Counter is a named counter object.
type Counter struct {
	Packets, Bytes uint64
	// Handle changes when the counter is deleted and added again.
	Handle uint64
	// Use is the number of rules that reference the counter.
	Use uint32
}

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

// objRequest dumps the counter objects of the inet table named table.
func objRequest(seq uint32, table string) []byte {
	return request(unix.NFT_MSG_GETOBJ, seq,
		attr(unix.NFTA_OBJ_TABLE, append([]byte(table), 0)),
		attr(unix.NFTA_OBJ_TYPE, binary.BigEndian.AppendUint32(nil, unix.NFT_OBJECT_COUNTER)))
}

// tableRequest dumps the tables of the inet family.
func tableRequest(seq uint32) []byte {
	return request(unix.NFT_MSG_GETTABLE, seq)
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

// parseCounters adds the counters named name in the inet table named table.
func parseCounters(b []byte, seq uint32, table, name string, found *[]Counter) (bool, error) {
	return parse(b, seq, unix.NFT_MSG_NEWOBJ, func(family uint8, a map[uint16][]byte) error {
		typ := a[unix.NFTA_OBJ_TYPE]
		if family != nfprotoInet || str(a[unix.NFTA_OBJ_TABLE]) != table || str(a[unix.NFTA_OBJ_NAME]) != name ||
			len(typ) != 4 || binary.BigEndian.Uint32(typ) != unix.NFT_OBJECT_COUNTER {
			return nil
		}
		d, err := attrs(a[unix.NFTA_OBJ_DATA])
		if err != nil {
			return err
		}
		p, b, h, u := d[unix.NFTA_COUNTER_PACKETS], d[unix.NFTA_COUNTER_BYTES], a[nftaObjHandle], a[unix.NFTA_OBJ_USE]
		if len(p) != 8 || len(b) != 8 || len(h) != 8 || len(u) != 4 {
			return fmt.Errorf("nftcount: counter %s %s without packets, bytes, handle or use", table, name)
		}
		*found = append(*found, Counter{
			Packets: binary.BigEndian.Uint64(p),
			Bytes:   binary.BigEndian.Uint64(b),
			Handle:  binary.BigEndian.Uint64(h),
			Use:     binary.BigEndian.Uint32(u),
		})
		return nil
	})
}

// parseTables sets handle if the inet table named table is in the datagram.
func parseTables(b []byte, seq uint32, table string, handle *uint64) (bool, error) {
	return parse(b, seq, unix.NFT_MSG_NEWTABLE, func(family uint8, a map[uint16][]byte) error {
		if family != nfprotoInet || str(a[unix.NFTA_TABLE_NAME]) != table {
			return nil
		}
		h := a[nftaTableHandle]
		if len(h) != 8 || binary.BigEndian.Uint64(h) == 0 {
			return fmt.Errorf("nftcount: table %s without a handle", table)
		}
		*handle = binary.BigEndian.Uint64(h)
		return nil
	})
}

// pick returns the one counter found. A counter that no rule uses is
// returned with ErrUnreferenced: its zero is not evidence of silence.
func pick(found []Counter) (Counter, error) {
	switch {
	case len(found) == 0:
		return Counter{}, ErrNotFound
	case len(found) > 1:
		return Counter{}, fmt.Errorf("nftcount: counter listed %d times", len(found))
	case found[0].Use == 0:
		return found[0], ErrUnreferenced
	}
	return found[0], nil
}

// Read returns the counter object named name in table inet <table>; see
// pick for ErrNotFound and ErrUnreferenced.
func Read(ctx context.Context, table, name string) (Counter, error) {
	var found []Counter
	err := dump(ctx, objRequest(1, table), func() { found = found[:0] }, func(b []byte) (bool, error) {
		return parseCounters(b, 1, table, name, &found)
	})
	if err != nil {
		return Counter{}, err
	}
	return pick(found)
}

// TableHandle returns the handle of table inet <table>, or ErrNotFound.
func TableHandle(ctx context.Context, table string) (uint64, error) {
	var h uint64
	err := dump(ctx, tableRequest(1), func() { h = 0 }, func(b []byte) (bool, error) {
		return parseTables(b, 1, table, &h)
	})
	switch {
	case err != nil:
		return 0, err
	case h == 0:
		return 0, ErrNotFound
	}
	return h, nil
}

// conn is an nf_tables netlink socket. recv reports the netlink port ID of
// the sender, which is 0 for the kernel.
type conn interface {
	send(b []byte) error
	recv(b []byte) (n int, trunc bool, sender uint32, err error)
	close() error
}

var dial = func(ctx context.Context) (conn, error) { return dialNetlink(ctx) }

// dump sends req and passes each datagram of the reply to parse until it
// reports the end. A dump that a ruleset change interrupted, or that lost
// datagrams to a full receive buffer (ENOBUFS), starts over on a new
// socket, three times at most; reset forgets what parse kept.
func dump(ctx context.Context, req []byte, reset func(), parse func([]byte) (bool, error)) error {
	var err error
	for range 3 {
		reset()
		err = dumpOnce(ctx, req, parse)
		if !errors.Is(err, errInterrupted) && !errors.Is(err, unix.ENOBUFS) {
			return err
		}
	}
	return err
}

func dumpOnce(ctx context.Context, req []byte, parse func([]byte) (bool, error)) error {
	c, err := dial(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = c.close() }()
	if err := c.send(req); err != nil {
		return err
	}
	buf := make([]byte, 64<<10)
	for {
		n, trunc, sender, err := c.recv(buf)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			return err
		case trunc:
			return errors.New("nftcount: truncated datagram")
		case sender != 0:
			return fmt.Errorf("nftcount: datagram from port %d, not the kernel", sender)
		}
		if end, err := parse(buf[:n]); err != nil || end {
			return err
		}
	}
}

type nlConn struct {
	f    *os.File
	rc   syscall.RawConn
	stop func() bool
}

func dialNetlink(ctx context.Context) (*nlConn, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.NETLINK_NETFILTER)
	if err != nil {
		return nil, fmt.Errorf("nftcount: %w", err)
	}
	f := os.NewFile(uintptr(fd), "nfnetlink")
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

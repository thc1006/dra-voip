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
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func nla(typ uint16, data []byte) []byte {
	b := binary.NativeEndian.AppendUint16(nil, uint16(4+len(data)))
	b = binary.NativeEndian.AppendUint16(b, typ)
	b = append(b, data...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

func cstr(s string) []byte { return append([]byte(s), 0) }

func be32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
func be64(v uint64) []byte { return binary.BigEndian.AppendUint64(nil, v) }

// msg is an nf_tables netlink message of family with attrs.
func msg(typ uint16, flags uint16, seq uint32, family uint8, attrs ...[]byte) []byte {
	b := make([]byte, unix.NLMSG_HDRLEN, 64)
	binary.NativeEndian.PutUint16(b[4:], typ)
	binary.NativeEndian.PutUint16(b[6:], flags)
	binary.NativeEndian.PutUint32(b[8:], seq)
	b = append(b, family, unix.NFNETLINK_V0, 0, 9)
	for _, a := range attrs {
		b = append(b, a...)
	}
	binary.NativeEndian.PutUint32(b, uint32(len(b)))
	return b
}

const inet, ip = 1, 2 // NFPROTO_INET, NFPROTO_IPV4

func done(seq uint32, code int32) []byte {
	b := msg(unix.NLMSG_DONE, unix.NLM_F_MULTI, seq, 0)
	b = binary.NativeEndian.AppendUint32(b[:unix.NLMSG_HDRLEN], uint32(code))
	binary.NativeEndian.PutUint32(b, uint32(len(b)))
	return b
}

func named(seq uint32, family uint8, name string) []byte {
	return msg(unix.NFNL_SUBSYS_NFTABLES<<8|unix.NFT_MSG_NEWOBJ, unix.NLM_F_MULTI, seq, family, nla(unix.NFTA_OBJ_NAME, cstr(name)))
}

func TestParseReply(t *testing.T) {
	req := request(unix.NFT_MSG_GETOBJ, 5, attr(unix.NFTA_OBJ_TABLE, cstr("dravoip")))
	if typ, flags := binary.NativeEndian.Uint16(req[4:]), binary.NativeEndian.Uint16(req[6:]); typ != 0x0a13 || flags != unix.NLM_F_REQUEST|unix.NLM_F_DUMP || int(binary.NativeEndian.Uint32(req)) != len(req) || req[unix.NLMSG_HDRLEN] != inet {
		t.Fatalf("request % x", req)
	}
	if a, err := attrs(req[unix.NLMSG_HDRLEN+4:]); err != nil || str(a[unix.NFTA_OBJ_TABLE]) != "dravoip" {
		t.Fatalf("request attributes %v, %v", a, err)
	}
	if s := str([]byte("dravoip")); s == "dravoip" {
		t.Error("a name without its NUL matched")
	}

	var seen []string
	each := func(family uint8, a map[uint16][]byte) error {
		seen = append(seen, fmt.Sprint(family, str(a[unix.NFTA_OBJ_NAME])))
		return nil
	}
	reply := append(named(5, inet, "media-a"), named(5, ip, "media-b")...)
	if end, err := parse(append(reply, done(5, 0)...), 5, unix.NFT_MSG_NEWOBJ, each); err != nil || !end || len(seen) != 2 || seen[0] != "1media-a" || seen[1] != "2media-b" {
		t.Fatalf("end %t, seen %q, %v", end, seen, err)
	}

	interrupted := named(5, inet, "media-a")
	binary.NativeEndian.PutUint16(interrupted[6:], unix.NLM_F_MULTI|unix.NLM_F_DUMP_INTR)
	bad := named(5, inet, "media-a")
	binary.NativeEndian.PutUint16(bad[unix.NLMSG_HDRLEN+4:], 200)
	for name, b := range map[string][]byte{
		"NLMSG_ERROR":         msg(unix.NLMSG_ERROR, 0, 5, 0, binary.NativeEndian.AppendUint32(nil, uint32(1<<32-1)), make([]byte, 12)),
		"NLMSG_DONE error":    done(5, -1),
		"dump interrupted":    interrupted,
		"other sequence":      named(6, inet, "media-a"),
		"other type":          msg(unix.NLMSG_NOOP, 0, 5, 0),
		"past the end":        named(5, inet, "media-a")[:20],
		"malformed attribute": bad,
	} {
		if _, err := parse(b, 5, unix.NFT_MSG_NEWOBJ, func(uint8, map[uint16][]byte) error { return nil }); err == nil {
			t.Errorf("%s: no error", name)
		} else if name == "dump interrupted" && !errors.Is(err, errInterrupted) {
			t.Errorf("%s: %v", name, err)
		}
	}
	stop := errors.New("stop")
	if _, err := parse(reply, 5, unix.NFT_MSG_NEWOBJ, func(uint8, map[uint16][]byte) error { return stop }); !errors.Is(err, stop) {
		t.Errorf("callback error: %v", err)
	}
}

// object is a NEWOBJ message as the kernel dumps a named object.
type object struct {
	family         uint8
	table, name    string
	typ, use       uint32
	handle         uint64
	packets, bytes uint64
	noPackets      bool
}

func (o object) msg(seq uint32) []byte {
	data := nla(unix.NFTA_COUNTER_BYTES, be64(o.bytes))
	if !o.noPackets {
		data = append(data, nla(unix.NFTA_COUNTER_PACKETS, be64(o.packets))...)
	}
	data = append(data, nla(unix.NFTA_COUNTER_PAD, nil)...)
	return msg(unix.NFNL_SUBSYS_NFTABLES<<8|unix.NFT_MSG_NEWOBJ, unix.NLM_F_MULTI, seq, o.family,
		nla(unix.NFTA_OBJ_TABLE, cstr(o.table)),
		nla(unix.NFTA_OBJ_NAME, cstr(o.name)),
		nla(6, be64(o.handle)), // NFTA_OBJ_HANDLE
		nla(unix.NFTA_OBJ_TYPE, be32(o.typ)),
		nla(unix.NFTA_OBJ_USE, be32(o.use)),
		nla(unix.NLA_F_NESTED|unix.NFTA_OBJ_DATA, data))
}

func counter(family uint8, table, name string, packets, bytes uint64) object {
	return object{family: family, table: table, name: name, typ: unix.NFT_OBJECT_COUNTER, use: 1, handle: 3, packets: packets, bytes: bytes}
}

func readCounters(t *testing.T, name string, datagrams ...[]byte) (Counter, error) {
	t.Helper()
	var found []Counter
	for _, b := range datagrams {
		if _, err := parseCounters(b, 5, "dravoip", name, &found); err != nil {
			return Counter{}, err
		}
	}
	return pick(found)
}

func TestParseCounterReply(t *testing.T) {
	req := objRequest(5, "dravoip")
	if typ, flags := binary.NativeEndian.Uint16(req[4:]), binary.NativeEndian.Uint16(req[6:]); typ != 0x0a13 || flags != unix.NLM_F_REQUEST|unix.NLM_F_DUMP || int(binary.NativeEndian.Uint32(req)) != len(req) {
		t.Fatalf("request header % x", req[:16])
	}
	if req[unix.NLMSG_HDRLEN] != inet {
		t.Errorf("request family %d, want inet", req[unix.NLMSG_HDRLEN])
	}
	a, err := attrs(req[unix.NLMSG_HDRLEN+4:])
	if err != nil || string(a[unix.NFTA_OBJ_TABLE]) != "dravoip\x00" || binary.BigEndian.Uint32(a[unix.NFTA_OBJ_TYPE]) != unix.NFT_OBJECT_COUNTER {
		t.Fatalf("request attributes %v, %v", a, err)
	}

	quota := counter(inet, "dravoip", "media-b", 0, 0)
	quota.typ = 2 // NFT_OBJECT_QUOTA
	reply := append(counter(inet, "dravoip", "media-a", 7, 1234).msg(5), counter(inet, "dravoip", "media-c", 1, 2).msg(5)...)
	reply = append(reply, counter(inet, "other", "media-a", 3, 4).msg(5)...)
	reply = append(reply, counter(ip, "dravoip", "media-a", 5, 6).msg(5)...)
	reply = append(reply, quota.msg(5)...)
	if c, err := readCounters(t, "media-a", reply, done(5, 0)); err != nil || c != (Counter{Packets: 7, Bytes: 1234, Handle: 3, Use: 1}) {
		t.Errorf("media-a: %+v, %v", c, err)
	}
	if c, err := readCounters(t, "media-b", reply); !errors.Is(err, ErrNotFound) {
		t.Errorf("a quota named media-b: %+v, %v", c, err)
	}
	unused := counter(inet, "dravoip", "media-a", 7, 1234)
	unused.use = 0
	if c, err := readCounters(t, "media-a", unused.msg(5)); !errors.Is(err, ErrUnreferenced) || c.Packets != 7 {
		t.Errorf("unused counter: %+v, %v", c, err)
	}
	if _, err := pick([]Counter{{Use: 1}, {Use: 1}}); err == nil {
		t.Error("two counters of one name")
	}

	noPackets := counter(inet, "dravoip", "media-a", 7, 1234)
	noPackets.noPackets = true
	if c, err := readCounters(t, "media-a", noPackets.msg(5)); err == nil {
		t.Errorf("counter without packets: %+v", c)
	}
}

func table(family uint8, name string, handle uint64) []byte {
	return msg(unix.NFNL_SUBSYS_NFTABLES<<8|unix.NFT_MSG_NEWTABLE, unix.NLM_F_MULTI, 8, family,
		nla(unix.NFTA_TABLE_NAME, cstr(name)),
		nla(unix.NFTA_TABLE_USE, be32(2)),
		nla(4, be64(handle))) // NFTA_TABLE_HANDLE
}

func TestParseTableReply(t *testing.T) {
	req := tableRequest(8)
	if typ := binary.NativeEndian.Uint16(req[4:]); typ != 0x0a01 || req[unix.NLMSG_HDRLEN] != inet {
		t.Fatalf("request % x", req)
	}
	reply := append(table(ip, "dravoip", 11), table(inet, "filter", 12)...)
	reply = append(reply, table(inet, "dravoip", 13)...)
	for _, tc := range []struct {
		name string
		want uint64
	}{{"dravoip", 13}, {"filter", 12}, {"dravoi", 0}} {
		var h uint64
		if _, err := parseTables(reply, 8, tc.name, &h); err != nil || h != tc.want {
			t.Errorf("table %s: handle %d, %v", tc.name, h, err)
		}
	}
	var h uint64
	if _, err := parseTables(table(ip, "kube-proxy", 11), 8, "kube-proxy", &h); err != nil || h != 0 {
		t.Errorf("ip table: handle %d, %v", h, err)
	}
	if _, err := parseTables(table(inet, "dravoip", 0), 8, "dravoip", &h); err == nil {
		t.Error("table without a handle")
	}
}

// fakeConn replays datagrams; after the last one it returns err, or times
// out like a socket that never gets NLMSG_DONE.
type fakeConn struct {
	replies [][]byte
	trunc   bool
	sender  uint32
	err     error
}

func (c *fakeConn) send([]byte) error { return nil }
func (c *fakeConn) close() error      { return nil }
func (c *fakeConn) recv(b []byte) (int, bool, uint32, error) {
	if len(c.replies) == 0 {
		return 0, false, 0, cmp.Or(c.err, os.ErrDeadlineExceeded)
	}
	n := copy(b, c.replies[0])
	c.replies = c.replies[1:]
	return n, c.trunc, c.sender, nil
}

// useConns makes each dial return the next of conns.
func useConns(t *testing.T, conns ...*fakeConn) {
	old := dial
	t.Cleanup(func() { dial = old })
	dial = func(context.Context) (conn, error) {
		if len(conns) == 0 {
			return nil, errors.New("no more sockets")
		}
		c := conns[0]
		conns = conns[1:]
		return c, nil
	}
}

func TestDumpOverFakeSockets(t *testing.T) {
	media := counter(inet, "dravoip", "media-a", 7, 1234).msg(1)
	interrupted := append([]byte(nil), media...)
	binary.NativeEndian.PutUint16(interrupted[6:], unix.NLM_F_MULTI|unix.NLM_F_DUMP_INTR)
	ok := func() *fakeConn { return &fakeConn{replies: [][]byte{media, done(1, 0)}} }

	// The first dump gets media-a in, then an interrupted datagram.
	other := counter(inet, "dravoip", "media-c", 1, 2).msg(1)
	binary.NativeEndian.PutUint16(other[6:], unix.NLM_F_MULTI|unix.NLM_F_DUMP_INTR)
	useConns(t, &fakeConn{replies: [][]byte{media, other}}, ok())
	if c, err := Read(t.Context(), "dravoip", "media-a"); err != nil || c.Packets != 7 {
		t.Errorf("after one interrupted dump: %+v, %v", c, err)
	}
	useConns(t, &fakeConn{replies: [][]byte{interrupted}}, &fakeConn{replies: [][]byte{interrupted}}, &fakeConn{replies: [][]byte{interrupted}}, ok())
	if c, err := Read(t.Context(), "dravoip", "media-a"); !errors.Is(err, errInterrupted) {
		t.Errorf("three interrupted dumps: %+v, %v", c, err)
	}
	// A full receive buffer drops datagrams; the dump starts over.
	useConns(t, &fakeConn{replies: [][]byte{media}, err: unix.ENOBUFS}, ok())
	if c, err := Read(t.Context(), "dravoip", "media-a"); err != nil || c.Packets != 7 {
		t.Errorf("after ENOBUFS: %+v, %v", c, err)
	}
	overrun := func() *fakeConn { return &fakeConn{err: unix.ENOBUFS} }
	useConns(t, overrun(), overrun(), overrun(), ok())
	if c, err := Read(t.Context(), "dravoip", "media-a"); !errors.Is(err, unix.ENOBUFS) {
		t.Errorf("three overruns: %+v, %v", c, err)
	}
	for name, c := range map[string]*fakeConn{
		"MSG_TRUNC":           {replies: [][]byte{media, done(1, 0)}, trunc: true},
		"not from the kernel": {replies: [][]byte{media, done(1, 0)}, sender: 4242},
		"no NLMSG_DONE":       {replies: [][]byte{media}},
		"permission":          {err: unix.EPERM},
	} {
		useConns(t, c)
		if got, err := Read(t.Context(), "dravoip", "media-a"); err == nil {
			t.Errorf("%s: %+v", name, got)
		}
	}

	nlerr := msg(unix.NLMSG_ERROR, 0, 1, 0, binary.NativeEndian.AppendUint32(nil, uint32(1<<32-1)), make([]byte, 12))
	dravoip := table(inet, "dravoip", 13)
	binary.NativeEndian.PutUint32(dravoip[8:], 1)
	useConns(t, &fakeConn{replies: [][]byte{dravoip, nlerr}})
	if h, err := TableHandle(t.Context(), "dravoip"); err == nil {
		t.Errorf("table, then an error: handle %d", h)
	}
	useConns(t, &fakeConn{replies: [][]byte{dravoip, done(1, 0)}})
	if h, err := TableHandle(t.Context(), "dravoip"); err != nil || h != 13 {
		t.Errorf("table: handle %d, %v", h, err)
	}
	useConns(t, &fakeConn{replies: [][]byte{dravoip, done(1, 0)}})
	if h, err := TableHandle(t.Context(), "other"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no table: handle %d, %v", h, err)
	}
}

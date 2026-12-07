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

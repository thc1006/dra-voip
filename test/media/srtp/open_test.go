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

package srtp

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/capture"
)

var (
	uaAddr    = netip.MustParseAddrPort("10.77.0.21:4000")
	relayAddr = netip.MustParseAddrPort("10.77.0.11:20000")
)

func rtpPkt(seq uint16, payload byte) []byte {
	b := append([]byte{0x80, 0, 0, 0, 0, 0, 0, 160, 0, 0, 0, 7}, payload)
	binary.BigEndian.PutUint16(b[2:], seq)
	return b
}

// Open reads a stream over its sequence numbers' wrap, a late packet of
// before the wrap included, and leaves out a packet under another key, one
// in the clear, and a copy, wherever they come.
func TestOpen(t *testing.T) {
	master := unhex(t, libsrtpKey)
	c, err := New(master)
	if err != nil {
		t.Fatal(err)
	}
	other, err := New(append([]byte{1}, master[1:]...))
	if err != nil {
		t.Fatal(err)
	}
	prot := func(c *Context, seq uint16, roc uint32, payload byte) []byte {
		b, err := c.Protect(rtpPkt(seq, payload), roc)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var udps []capture.UDP
	for _, p := range [][]byte{
		prot(other, 65533, 0, 0), prot(c, 65533, 0, 1), prot(c, 65535, 0, 2), prot(c, 0, 1, 3), prot(c, 65534, 0, 4),
		prot(c, 65535, 0, 2), rtpPkt(1, 5), prot(c, 1, 1, 6), prot(c, 1, 1, 6), unhex(t, libsrtcpProt), unhex(t, libsrtcpProt), {1},
	} {
		udps = append(udps, capture.UDP{Src: uaAddr, Dst: relayAddr, Payload: p})
	}
	clear := capture.UDP{Src: relayAddr, Dst: uaAddr, Payload: []byte("no key")}
	out, dropped, err := Open(append(udps, clear), Keys{uaAddr: master})
	if err != nil {
		t.Fatal(err)
	}
	var got [][]byte
	for _, u := range out {
		got = append(got, u.Payload)
	}
	want := [][]byte{rtpPkt(65533, 1), rtpPkt(65535, 2), rtpPkt(0, 3), rtpPkt(65534, 4), rtpPkt(1, 6), unhex(t, libsrtcpPlain), clear.Payload}
	if !slices.EqualFunc(got, want, bytes.Equal) {
		t.Errorf("Open = %x, want %x", got, want)
	}
	var why []bool
	for _, d := range dropped {
		why = append(why, d.Replay)
	}
	if want := []bool{false, true, false, true, true, false}; !slices.Equal(why, want) {
		t.Errorf("dropped, replays %v; want %v", why, want)
	}
}

// Open reads an address's packets under each of its keys, and takes the same
// index under another key for no copy.
func TestOpenTwoKeys(t *testing.T) {
	first := unhex(t, libsrtpKey)
	second := append([]byte{1}, first[1:]...)
	var udps []capture.UDP
	for i, master := range [][]byte{second, first, first, second, append([]byte{2}, first[1:]...)} {
		c, err := New(master)
		if err != nil {
			t.Fatal(err)
		}
		p, err := c.Protect(rtpPkt(1, byte(i)), 0)
		if err != nil {
			t.Fatal(err)
		}
		udps = append(udps, capture.UDP{Src: uaAddr, Dst: relayAddr, Payload: p})
	}
	out, dropped, err := Open(udps, Keys{uaAddr: slices.Concat(first, second)})
	if err != nil || len(out) != 2 || !bytes.Equal(out[0].Payload, rtpPkt(1, 0)) || !bytes.Equal(out[1].Payload, rtpPkt(1, 1)) {
		t.Errorf("Open = %v, %v; want the first packet of each key", out, err)
	}
	if len(dropped) != 3 || !dropped[0].Replay || !dropped[1].Replay || dropped[2].Replay {
		t.Errorf("dropped %+v, want two copies and one of another key", dropped)
	}
	if _, _, err := Open(udps, Keys{uaAddr: first[1:]}); err == nil {
		t.Error("Open took a key of 29 bytes")
	}
}

// Of an address whose key is not known, Open keeps the SRTP alone.
func TestOpenUnknownKey(t *testing.T) {
	var udps []capture.UDP
	for _, p := range [][]byte{{22, 254, 253, 0}, rtpPkt(1, 5), unhex(t, libsrtcpProt), {}} {
		udps = append(udps, capture.UDP{Src: uaAddr, Dst: relayAddr, Payload: p})
	}
	out, dropped, err := Open(udps, Keys{uaAddr: nil})
	if err != nil || len(dropped) > 0 || len(out) != 1 || !bytes.Equal(out[0].Payload, udps[1].Payload) {
		t.Errorf("Open = %v, %v, %v; want the SRTP packet", out, dropped, err)
	}
}

func TestSDESKeys(t *testing.T) {
	a, b := bytes.Repeat([]byte{1}, KeyLen), bytes.Repeat([]byte{2}, KeyLen)
	invite := func(master []byte, more string) capture.UDP {
		sdp := fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 10.77.0.21\r\ns=-\r\nc=IN IP4 10.77.0.21\r\nt=0 0\r\nm=audio 4000 RTP/SAVP 0\r\n%s"+
			"a=crypto:1 AES_CM_128_HMAC_SHA1_32 inline:%s\r\na=crypto:2 AES_CM_128_HMAC_SHA1_80 inline:%s\r\n",
			more, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, KeyLen)), base64.StdEncoding.EncodeToString(master))
		return capture.UDP{Payload: fmt.Appendf(nil, "INVITE sip:ua-b@10.77.0.22 SIP/2.0\r\nCall-ID: c1\r\nCSeq: 1 INVITE\r\nFrom: <sip:a@x>;tag=1\r\nTo: <sip:b@x>\r\n"+
			"Content-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s", len(sdp), sdp)}
	}
	for _, tc := range []struct {
		name string
		udps []capture.UDP
		rtcp uint16
	}{
		{"port plus one", []capture.UDP{{Payload: []byte("not SIP")}, invite(a, ""), invite(a, "")}, 4001},
		{"a=rtcp", []capture.UDP{invite(a, "a=rtcp:4100\r\n")}, 4100},
	} {
		keys, err := SDESKeys(tc.udps)
		if err != nil || len(keys) != 2 || !bytes.Equal(keys[uaAddr], a) || !bytes.Equal(keys[netip.AddrPortFrom(uaAddr.Addr(), tc.rtcp)], a) {
			t.Errorf("%s: SDESKeys = %x, %v; want the second key for ports 4000 and %d", tc.name, keys, err, tc.rtcp)
		}
	}
	if keys, err := SDESKeys([]capture.UDP{invite(a, ""), invite(b, "")}); err == nil {
		t.Errorf("SDESKeys of two keys for one address = %x, want an error", keys)
	}
}

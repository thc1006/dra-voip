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
	"regexp"
	"slices"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// Keys are master keys by the address whose SRTP and SRTCP they protect. An
// address may have several, one after the other, which Open tries in turn.
type Keys map[netip.AddrPort][]byte

var sdesKey = regexp.MustCompile(`(?im)^a=crypto:\d+ AES_CM_128_HMAC_SHA1_80 inline:([A-Za-z0-9+/]{40})`)

// SDESKeys returns the keys that the SDPs in udps name. The owner of an SDP
// sends under the key in it (RFC 4568 section 6.1), from the addresses it
// gives.
func SDESKeys(udps []capture.UDP) (Keys, error) {
	keys := Keys{}
	for _, u := range udps {
		m, err := sipmsg.Parse(u.Payload)
		if err != nil {
			continue
		}
		k := sdesKey.FindSubmatch(m.Body)
		if k == nil {
			continue
		}
		sdp, err := sipmsg.ParseSDP(m.Body)
		if err != nil || sdp.Audio == nil {
			return nil, fmt.Errorf("the SDP with a key from %v: no audio, %v", u.Src, err)
		}
		master, err := base64.StdEncoding.DecodeString(string(k[1]))
		if err != nil {
			return nil, err
		}
		rtcp := sdp.Audio.RTCPPort
		if rtcp == 0 {
			rtcp = sdp.Audio.Port + 1
		}
		for _, port := range []uint16{sdp.Audio.Port, rtcp} {
			at := netip.AddrPortFrom(sdp.ConnAddr, port)
			if had, ok := keys[at]; ok && !bytes.Equal(had, master) {
				return nil, fmt.Errorf("two keys for %v", at)
			}
			keys[at] = master
		}
	}
	return keys, nil
}

// Dropped is an SRTP or SRTCP packet that Open leaves out: Replay if its
// flow had that packet before, or else for its tag.
type Dropped struct {
	capture.UDP
	Replay bool
}

// stream is the state of one SSRC (RFC 3711 section 3.2.3).
type stream struct {
	highest uint64
	seen    map[uint64]bool
}

// Open returns udps with each packet from an address of keys decrypted,
// and apart from them those with a wrong tag and the replays. A DTLS record
// has no tag. From an address whose key is nil, not known, it returns the
// SRTP as it is, whose headers are in the clear, and nothing else.
func Open(udps []capture.UDP, keys Keys) ([]capture.UDP, []Dropped, error) {
	ctxs := map[netip.AddrPort][]*Context{}
	for at, k := range keys {
		ctxs[at] = nil
		for master := range slices.Chunk(k, KeyLen) {
			c, err := New(master)
			if err != nil {
				return nil, nil, err
			}
			ctxs[at] = append(ctxs[at], c)
		}
	}
	type key struct {
		c        *Context
		src, dst netip.AddrPort
		ssrc     string
		rtcp     bool
	}
	streams := map[key]*stream{}
	var out []capture.UDP
	var dropped []Dropped
	for _, u := range udps {
		cs, ok := ctxs[u.Src]
		if len(cs) == 0 {
			if !ok || IsSRTP(u.Payload) {
				out = append(out, u)
			}
			continue
		}
		if len(u.Payload) < 12 {
			dropped = append(dropped, Dropped{UDP: u})
			continue
		}
		k := key{src: u.Src, dst: u.Dst, ssrc: string(u.Payload[8:12]), rtcp: isRTCP(u.Payload)}
		if k.rtcp {
			k.ssrc = string(u.Payload[4:8])
		}
		var s *stream
		var pkt []byte
		var index uint64
		var err error
		for _, k.c = range cs {
			if s = streams[k]; s == nil {
				s = &stream{seen: map[uint64]bool{}}
				streams[k] = s
			}
			if k.rtcp {
				pkt, index, err = k.c.unprotectRTCP(u.Payload)
			} else {
				index = s.index(binary.BigEndian.Uint16(u.Payload[2:]))
				pkt, err = k.c.Unprotect(u.Payload, uint32(index>>16))
			}
			if err == nil {
				break
			}
		}
		if err != nil || s.seen[index] {
			dropped = append(dropped, Dropped{u, err == nil})
			continue
		}
		s.highest, s.seen[index] = max(s.highest, index), true
		u.Payload = pkt
		out = append(out, u)
	}
	return out, dropped, nil
}

// index is the packet index nearest the highest so far that has sequence
// number seq (RFC 3711 section 3.3.1).
func (s *stream) index(seq uint16) uint64 {
	if len(s.seen) == 0 {
		return uint64(seq)
	}
	roc, last := s.highest>>16, uint16(s.highest)
	switch {
	case last < 1<<15 && int(seq)-int(last) > 1<<15 && roc > 0:
		roc--
	case last >= 1<<15 && int(last)-1<<15 > int(seq):
		roc++
	}
	return roc<<16 | uint64(seq)
}

// IsSRTP reports whether pkt is SRTP by its first two bytes, which are in
// the clear. RFC 7983: a first byte of 128 to 191 is SRTP or SRTCP.
func IsSRTP(pkt []byte) bool {
	return len(pkt) > 0 && pkt[0]>>6 == 2 && !isRTCP(pkt)
}

// isRTCP tells RTCP from RTP by its packet type (RFC 5761 section 4).
func isRTCP(pkt []byte) bool { return len(pkt) > 1 && pkt[1] >= 192 && pkt[1] <= 223 }

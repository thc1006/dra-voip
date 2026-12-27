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

// Package srtp protects RTP packets, and checks SRTP and SRTCP packets, with
// AES_CM_128_HMAC_SHA1_80, the SDES crypto suite of the media tests
// (RFC 3711, RFC 4568), at key derivation rate 0.
package srtp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/test/media/rtp"
)

const (
	// KeyLen is the length of a master key followed by its master salt.
	KeyLen = 16 + saltLen
	// TagLen is the length of the authentication tag.
	TagLen = 10

	saltLen = 14
)

// errAuth is returned when the authentication tag is wrong.
var errAuth = errors.New("SRTP authentication failed")

// Context holds the session keys derived from one master key.
type Context struct{ rtp, rtcp session }

// session is the keys of a stream's SRTP or SRTCP.
type session struct {
	block cipher.Block
	salt  []byte
	auth  []byte
}

// New derives the session keys of master, a master key and salt of
// KeyLen bytes (RFC 3711 section 4.3).
func New(master []byte) (*Context, error) {
	if len(master) != KeyLen {
		return nil, fmt.Errorf("master key and salt of %d bytes, want %d", len(master), KeyLen)
	}
	mb, err := aes.NewCipher(master[:16])
	if err != nil {
		return nil, err
	}
	derive := func(label byte, n int) []byte {
		iv := make([]byte, aes.BlockSize)
		copy(iv, master[16:])
		iv[7] ^= label
		out := make([]byte, n)
		cipher.NewCTR(mb, iv).XORKeyStream(out, out)
		return out
	}
	var c Context
	for label, s := range map[byte]*session{0: &c.rtp, 3: &c.rtcp} {
		if s.block, err = aes.NewCipher(derive(label, 16)); err != nil {
			return nil, err
		}
		s.auth, s.salt = derive(label+1, 20), derive(label+2, saltLen)
	}
	return &c, nil
}

// Protect returns pkt, an RTP packet, encrypted and with its tag, for
// rollover counter roc.
func (c *Context) Protect(pkt []byte, roc uint32) ([]byte, error) {
	n, err := headerLen(pkt)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(pkt)
	c.rtp.crypt(out, n, out[8:12], rtpIndex(out, roc))
	return append(out, c.rtp.tag(out, binary.BigEndian.AppendUint32(nil, roc))...), nil
}

// Unprotect checks the tag of pkt, an SRTP packet, for rollover counter
// roc and returns the RTP packet in it.
func (c *Context) Unprotect(pkt []byte, roc uint32) ([]byte, error) {
	if len(pkt) < 12+TagLen {
		return nil, fmt.Errorf("SRTP packet of %d bytes", len(pkt))
	}
	body := pkt[:len(pkt)-TagLen]
	n, err := headerLen(body)
	if err != nil {
		return nil, err
	}
	if !hmac.Equal(c.rtp.tag(body, binary.BigEndian.AppendUint32(nil, roc)), pkt[len(body):]) {
		return nil, errAuth
	}
	out := slices.Clone(body)
	c.rtp.crypt(out, n, out[8:12], rtpIndex(out, roc))
	return out, nil
}

// unprotectRTCP checks the tag of pkt, an SRTCP packet, and returns the RTCP
// compound in it and its index (RFC 3711 section 3.4).
func (c *Context) unprotectRTCP(pkt []byte) ([]byte, uint64, error) {
	const header, trailer = 8, 4 + TagLen // the E flag and index, and the tag
	if len(pkt) < header+trailer {
		return nil, 0, fmt.Errorf("SRTCP packet of %d bytes", len(pkt))
	}
	body := pkt[:len(pkt)-TagLen]
	if !hmac.Equal(c.rtcp.tag(body, nil), pkt[len(body):]) {
		return nil, 0, errAuth
	}
	out := slices.Clone(pkt[:len(pkt)-trailer])
	e := binary.BigEndian.Uint32(pkt[len(out):])
	index := uint64(e &^ (1 << 31))
	if e>>31 == 1 {
		c.rtcp.crypt(out, header, out[4:8], index)
	}
	return out, index, nil
}

// rtpIndex is the packet index of pkt, an RTP packet, with roc.
func rtpIndex(pkt []byte, roc uint32) uint64 {
	return uint64(roc)<<16 | uint64(binary.BigEndian.Uint16(pkt[2:]))
}

// crypt encrypts or decrypts pkt, of ssrc and packet index index, after
// its header of n bytes in place (RFC 3711 section 4.1.1).
func (s *session) crypt(pkt []byte, n int, ssrc []byte, index uint64) {
	iv := make([]byte, aes.BlockSize)
	copy(iv, s.salt)
	for i, b := range ssrc {
		iv[4+i] ^= b
	}
	for i, b := range binary.BigEndian.AppendUint64(nil, index)[2:] {
		iv[8+i] ^= b
	}
	cipher.NewCTR(s.block, iv).XORKeyStream(pkt[n:], pkt[n:])
}

// tag is the authentication tag of body and then more, SRTP's rollover
// counter (RFC 3711 section 4.2).
func (s *session) tag(body, more []byte) []byte {
	m := hmac.New(sha1.New, s.auth)
	m.Write(body)
	m.Write(more)
	return m.Sum(nil)[:TagLen]
}

// headerLen returns the length of pkt's RTP header with its CSRCs and
// extension. rtp.Parse would take the last byte for a padding count, which
// in SRTP is encrypted or part of the tag.
func headerLen(pkt []byte) (int, error) {
	b := slices.Clone(pkt)
	if len(b) > 0 {
		b[0] &^= 0x20
	}
	_, payload, err := rtp.Parse(b)
	return len(b) - len(payload), err
}

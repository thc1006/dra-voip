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

// Package srtp protects and checks RTP packets with AES_CM_128_HMAC_SHA1_80,
// the SDES crypto suite of the media tests (RFC 3711, RFC 4568), at key
// derivation rate 0.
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

// errAuth is returned by Unprotect when the authentication tag is wrong.
var errAuth = errors.New("SRTP authentication failed")

// Context holds the session keys derived from one master key.
type Context struct {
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
	block, err := aes.NewCipher(derive(0, 16))
	if err != nil {
		return nil, err
	}
	return &Context{block: block, auth: derive(1, 20), salt: derive(2, saltLen)}, nil
}

// Protect returns pkt, an RTP packet, encrypted and with its tag, for
// rollover counter roc.
func (c *Context) Protect(pkt []byte, roc uint32) ([]byte, error) {
	n, err := headerLen(pkt)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(pkt)
	c.crypt(out, n, roc)
	return append(out, c.tag(out, roc)...), nil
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
	if !hmac.Equal(c.tag(body, roc), pkt[len(body):]) {
		return nil, errAuth
	}
	out := slices.Clone(body)
	c.crypt(out, n, roc)
	return out, nil
}

// crypt encrypts or decrypts pkt after its header of n bytes in place
// (RFC 3711 section 4.1.1).
func (c *Context) crypt(pkt []byte, n int, roc uint32) {
	iv := make([]byte, aes.BlockSize)
	copy(iv, c.salt)
	for i, b := range pkt[8:12] { // SSRC
		iv[4+i] ^= b
	}
	var index [6]byte
	binary.BigEndian.PutUint32(index[:], roc)
	copy(index[4:], pkt[2:4])
	for i, b := range index {
		iv[8+i] ^= b
	}
	cipher.NewCTR(c.block, iv).XORKeyStream(pkt[n:], pkt[n:])
}

// tag is the authentication tag of body with roc (RFC 3711 section 4.2).
func (c *Context) tag(body []byte, roc uint32) []byte {
	m := hmac.New(sha1.New, c.auth)
	m.Write(body)
	_ = binary.Write(m, binary.BigEndian, roc)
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

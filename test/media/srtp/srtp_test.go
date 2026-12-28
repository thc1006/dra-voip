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
	"crypto/aes"
	"encoding/hex"
	"errors"
	"testing"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// RFC 3711 appendix B.3.
func TestKeyDerivation(t *testing.T) {
	c, err := New(unhex(t, "E1F97A0D3E018BE0D64FA32C06DE4139"+"0EC675AD498AFEEBB6960B3AABE6"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := aes.NewCipher(unhex(t, "C61E7A93744F39EE10734AFE3FF7A087"))
	if err != nil {
		t.Fatal(err)
	}
	in := unhex(t, "000102030405060708090a0b0c0d0e0f")
	got, exp := make([]byte, 16), make([]byte, 16)
	c.rtp.block.Encrypt(got, in)
	want.Encrypt(exp, in)
	if !bytes.Equal(got, exp) {
		t.Errorf("cipher key: block encrypts to %x, want %x", got, exp)
	}
	if s := unhex(t, "30CBBC08863D8C85D49DB34A9AE1"); !bytes.Equal(c.rtp.salt, s) {
		t.Errorf("cipher salt %x, want %x", c.rtp.salt, s)
	}
	if a := unhex(t, "CEBE321F6FF7716B6FD4AB49AF256A156D38BAA4"); !bytes.Equal(c.rtp.auth, a) {
		t.Errorf("auth key %x, want %x", c.rtp.auth, a)
	}
}

// RFC 3711 appendix B.2: the first three keystream blocks for SSRC 0 and
// index 0.
func TestKeystream(t *testing.T) {
	block, err := aes.NewCipher(unhex(t, "2B7E151628AED2A6ABF7158809CF4F3C"))
	if err != nil {
		t.Fatal(err)
	}
	c := &session{block: block, salt: unhex(t, "F0F1F2F3F4F5F6F7F8F9FAFBFCFD")}
	pkt := make([]byte, 12+48)
	c.crypt(pkt, 12, make([]byte, 4), 0)
	want := unhex(t, "E03EAD0935C95E80E166B16DD92B4EB4"+"D23513162B02D0F72A43A2FE4A5F97AB"+"41E95B3BB0A2E8DD477901E4FCA894C0")
	if !bytes.Equal(pkt[12:], want) {
		t.Errorf("keystream %x, want %x", pkt[12:], want)
	}
}

// The default policy's packet of libsrtp v2.6.0 test/srtp_driver.c,
// srtp_validate.
var (
	libsrtpKey   = "e1f97a0d3e018be0d64fa32c06de4139" + "0ec675ad498afeebb6960b3aabe6"
	libsrtpPlain = "800f1234decafbadcafebabe" + "abababababababababababababababab"
	libsrtpProt  = "800f1234decafbadcafebabe" + "4e55dc4ce79978d88ca4d215949d2402" + "b78d6acc99ea179b8dbb"
)

func TestProtect(t *testing.T) {
	c, err := New(unhex(t, libsrtpKey))
	if err != nil {
		t.Fatal(err)
	}
	plain, prot := unhex(t, libsrtpPlain), unhex(t, libsrtpProt)
	got, err := c.Protect(plain, 0)
	if err != nil || !bytes.Equal(got, prot) {
		t.Errorf("Protect = %x, %v; want %x", got, err, prot)
	}
	back, err := c.Unprotect(prot, 0)
	if err != nil || !bytes.Equal(back, plain) {
		t.Errorf("Unprotect = %x, %v; want %x", back, err, plain)
	}
}

// The rollover counter is in the IV and in the tag: the libsrtp packet's
// header and payload at other counters, computed with OpenSSL's AES-CTR
// and HMAC-SHA1.
func TestProtectRolloverCounter(t *testing.T) {
	c, err := New(unhex(t, libsrtpKey))
	if err != nil {
		t.Fatal(err)
	}
	plain := unhex(t, libsrtpPlain)
	for _, tc := range []struct {
		roc  uint32
		prot string
	}{
		{roc: 1, prot: "179265c8bf303e4c24e7279f739bb5a6" + "f8b3916fd670057bf1dc"},
		{roc: 65536, prot: "8543cd29b9fb2f5107ad74d672ec9dbe" + "121d79631e30bfdf2840"},
		{roc: 4294967295, prot: "5da2ab10e64e77fbd5a7c616e6a8943d" + "60bc832bd56337da3f32"},
	} {
		want := unhex(t, "800f1234decafbadcafebabe"+tc.prot)
		if got, err := c.Protect(plain, tc.roc); err != nil || !bytes.Equal(got, want) {
			t.Errorf("Protect(roc %d) = %x, %v; want %x", tc.roc, got, err, want)
		}
		if back, err := c.Unprotect(want, tc.roc); err != nil || !bytes.Equal(back, plain) {
			t.Errorf("Unprotect(roc %d) = %x, %v; want %x", tc.roc, back, err, plain)
		}
	}
}

// The padding count is the last byte of the payload, which SRTP encrypts.
func TestProtectPadding(t *testing.T) {
	c, err := New(unhex(t, libsrtpKey))
	if err != nil {
		t.Fatal(err)
	}
	plain := unhex(t, "a00f1234decafbadcafebabe"+"abababababababababababab00000004")
	prot, err := c.Protect(plain, 0)
	if err != nil {
		t.Fatal(err)
	}
	if back, err := c.Unprotect(prot, 0); err != nil || !bytes.Equal(back, plain) {
		t.Errorf("Unprotect(Protect(%x)) = %x, %v; want it back", plain, back, err)
	}
}

func TestUnprotectRefuses(t *testing.T) {
	c, err := New(unhex(t, libsrtpKey))
	if err != nil {
		t.Fatal(err)
	}
	other := unhex(t, libsrtpKey)
	other[0] ^= 1
	o, err := New(other)
	if err != nil {
		t.Fatal(err)
	}
	flipped := unhex(t, libsrtpProt)
	flipped[20] ^= 1
	for _, tc := range []struct {
		name string
		c    *Context
		pkt  []byte
		roc  uint32
	}{
		{name: "other key", c: o, pkt: unhex(t, libsrtpProt)},
		{name: "changed payload", c: c, pkt: flipped},
		{name: "other rollover counter", c: c, pkt: unhex(t, libsrtpProt), roc: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := tc.c.Unprotect(tc.pkt, tc.roc); !errors.Is(err, errAuth) {
				t.Errorf("Unprotect = %x, %v; want %v", got, err, errAuth)
			}
		})
	}
	if _, err := c.Unprotect(make([]byte, 5), 0); err == nil || err.Error() != "SRTP packet of 5 bytes" {
		t.Errorf("Unprotect of 5 bytes: %v, want SRTP packet of 5 bytes", err)
	}
	if _, err := New(make([]byte, KeyLen-1)); err == nil {
		t.Error("New took a key of 29 bytes")
	}
}

// The SRTCP packet of libsrtp v2.6.0 test/srtp_driver.c, srtp_validate,
// under libsrtpKey.
var (
	libsrtcpPlain = "81c8000bcafebabe" + "abababababababababababababababab"
	libsrtcpProt  = "81c8000bcafebabe" + "7128035be487b9bdbef89041f977a5a8" + "80000001" + "993e08cd54d6c1230798"
)

func TestUnprotectRTCP(t *testing.T) {
	c, err := New(unhex(t, libsrtpKey))
	if err != nil {
		t.Fatal(err)
	}
	prot := unhex(t, libsrtcpProt)
	if got, index, err := c.unprotectRTCP(prot); err != nil || index != 1 || !bytes.Equal(got, unhex(t, libsrtcpPlain)) {
		t.Errorf("unprotectRTCP = %x, index %d, %v; want %s, index 1", got, index, err, libsrtcpPlain)
	}
	prot[10] ^= 1
	if _, _, err := c.unprotectRTCP(prot); err == nil {
		t.Error("unprotectRTCP took a changed packet")
	}
	if _, _, err := c.unprotectRTCP(prot[:20]); err == nil {
		t.Error("unprotectRTCP took 20 bytes")
	}
}

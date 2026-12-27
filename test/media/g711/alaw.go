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

package g711

import "math/bits"

// DecodeALaw expands one A-law byte to 16-bit linear.
func DecodeALaw(b byte) int16 {
	b ^= 0x55
	exp := (b >> 4) & 7
	m := int16(b&0x0F)<<4 + 8
	if exp > 0 {
		m = (m + 0x100) << (exp - 1)
	}
	if b&0x80 == 0 {
		return -m
	}
	return m
}

// EncodeALaw compresses one sample to an A-law byte. The input is first
// reduced to 14 bits with an arithmetic shift, as pjmedia indexes its table.
func EncodeALaw(s int16) byte {
	v := int(s >> 2)
	sign := byte(0x80)
	if v < 0 {
		v, sign = -v, 0
	}
	v = min(v>>1, 0xFFF)
	exp := max(bits.Len(uint(v))-5, 0)
	mant := byte(v>>max(exp, 1)) & 0x0F
	return (sign | byte(exp)<<4 | mant) ^ 0x55
}

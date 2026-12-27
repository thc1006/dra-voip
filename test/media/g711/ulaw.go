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

// Package g711 implements G.711 mu-law and A-law from the algorithms.
package g711

const (
	bias = 0x21 // 0x84 >> 2, the bias on the 14-bit magnitude
	clip = 8158 // largest magnitude that still fits segment 7 after the bias
)

// DecodeULaw expands one mu-law byte to 16-bit linear.
func DecodeULaw(b byte) int16 {
	b = ^b
	exp := (b >> 4) & 7
	m := (int16(b&0x0F)<<3 + 0x84) << exp
	if b&0x80 != 0 {
		return 0x84 - m
	}
	return m - 0x84
}

// EncodeULaw compresses one sample to a mu-law byte. The input is first
// reduced to 14 bits with an arithmetic shift, as pjmedia indexes its table.
func EncodeULaw(s int16) byte {
	v := int32(s >> 2)
	var sign byte
	if v < 0 {
		v = -v
		sign = 0x80
	}
	v = min(v, clip) + bias
	exp := byte(0)
	for t := v >> 6; t != 0; t >>= 1 {
		exp++
	}
	mant := byte(v>>(exp+1)) & 0x0F
	return ^(sign | exp<<4 | mant)
}

// Decode appends the linear samples for src to dst.
func Decode(dst []int16, src []byte) []int16 {
	for _, b := range src {
		dst = append(dst, DecodeULaw(b))
	}
	return dst
}

// Encode appends the mu-law bytes for src to dst.
func Encode(dst []byte, src []int16) []byte {
	for _, s := range src {
		dst = append(dst, EncodeULaw(s))
	}
	return dst
}

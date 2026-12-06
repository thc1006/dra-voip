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

package g711_test

import (
	"math"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g711"
)

func TestDecodeKnown(t *testing.T) {
	for _, c := range []struct {
		in   byte
		want int16
	}{{0xFF, 0}, {0x80, 32124}, {0x00, -32124}} {
		if got := g711.DecodeULaw(c.in); got != c.want {
			t.Errorf("DecodeULaw(%#x) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestEncodeNeverEmits7F(t *testing.T) {
	for s := math.MinInt16; s <= math.MaxInt16; s++ {
		if g711.EncodeULaw(int16(s)) == 0x7F {
			t.Fatalf("EncodeULaw(%d) = 0x7F", s)
		}
	}
}

func TestRoundTripIdempotent(t *testing.T) {
	for c := range 256 {
		want := byte(c)
		if c == 0x7F {
			want = 0xFF
		}
		if got := g711.EncodeULaw(g711.DecodeULaw(byte(c))); got != want {
			t.Errorf("code %#x round-trips to %#x, want %#x", c, got, want)
		}
	}
}

// Truncating s/4 instead of an arithmetic shift fails this test.
func TestEncodeShiftConsistency(t *testing.T) {
	for s := math.MinInt16; s <= math.MaxInt16; s++ {
		if a, b := g711.EncodeULaw(int16(s)), g711.EncodeULaw(int16(s)&^3); a != b {
			t.Fatalf("EncodeULaw(%d) = %#x, EncodeULaw(%d) = %#x", s, a, int16(s)&^3, b)
		}
	}
}

func TestEncodeDecodeSlices(t *testing.T) {
	in := []int16{0, -1, 1000, -1000, 32767, -32768}
	enc := g711.Encode(nil, in)
	if len(enc) != len(in) {
		t.Fatalf("len %d", len(enc))
	}
	dec := g711.Decode(nil, enc)
	for i, s := range in {
		if dec[i] != g711.DecodeULaw(g711.EncodeULaw(s)) {
			t.Errorf("index %d: %d", i, dec[i])
		}
	}
	// dst is appended to, not overwritten.
	if got := g711.Encode([]byte{9}, in[:1]); len(got) != 2 || got[0] != 9 {
		t.Errorf("Encode did not append: %v", got)
	}
}

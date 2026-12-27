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

func TestDecodeALawKnown(t *testing.T) {
	for _, c := range []struct {
		in   byte
		want int16
	}{{0xD5, 8}, {0x55, -8}, {0xAA, 32256}, {0x2A, -32256}} {
		if got := g711.DecodeALaw(c.in); got != c.want {
			t.Errorf("DecodeALaw(%#x) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestALawRoundTrip(t *testing.T) {
	for c := range 256 {
		if got := g711.EncodeALaw(g711.DecodeALaw(byte(c))); got != byte(c) {
			t.Errorf("code %#x round-trips to %#x", c, got)
		}
	}
}

// A code is at most half a step away, 512 in the top segment, and 3 for the
// shift to 14 bits.
func TestALawError(t *testing.T) {
	for i := math.MinInt16; i <= math.MaxInt16; i++ {
		s := int16(i)
		if d := i - int(g711.DecodeALaw(g711.EncodeALaw(s))); max(d, -d) > 515 || max(d, -d) > 11+max(i, -i)/32 {
			t.Fatalf("%d decodes %d away", i, d)
		}
	}
}

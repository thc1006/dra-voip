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

package playfile_test

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/playfile"
)

// seconds covers the longest play file g0a writes: a 30 min call plus 20 s.
const seconds = 30*60 + 20

var uas = []string{"ua-a", "ua-b", "ua-c", "ua-d"}

func TestMarkerVector(t *testing.T) {
	// From a separate implementation of the mapping. The hash of
	// "dra-voip marker v1\x00ua-a\x000" starts with a zero byte.
	if got := playfile.MarkerSeed("ua-a", 0); got != 0x00b6941748722690 {
		t.Errorf("MarkerSeed(ua-a, 0) = %#x, want 0xb6941748722690", got)
	}
	for _, c := range []struct {
		ua          string
		second, amp int
		want        []int16
	}{
		{"ua-a", 0, 8192, []int16{4457, 3247, -465, 5878}},
		{"ua-b", 7, 100, []int16{23, 29, -44, 85}},
		{"ua-c", 1819, 8192, []int16{-782, -5622, 7404, -3370}},
		{"ua-d", 1000, 32767, []int16{24504, -9518, 965, 23841}},
	} {
		m := playfile.Marker(c.ua, c.second, c.amp)
		if len(m) != playfile.MarkerSamples || !slices.Equal(m[:4], c.want) {
			t.Errorf("Marker(%s, %d, %d) = %d samples from %v, want %d from %v",
				c.ua, c.second, c.amp, len(m), m[:min(4, len(m))], playfile.MarkerSamples, c.want)
		}
	}
}

// corr is the Pearson correlation of x and y; NaN if either is constant.
func corr(x, y []int16) float64 {
	var mx, my float64
	for i := range x {
		mx += float64(x[i])
		my += float64(y[i])
	}
	mx /= float64(len(x))
	my /= float64(len(y))
	var sxy, sxx, syy float64
	for i := range x {
		dx, dy := float64(x[i])-mx, float64(y[i])-my
		sxy += dx * dy
		sxx += dx * dx
		syy += dy * dy
	}
	return sxy / math.Sqrt(sxx*syy)
}

func TestMarkerDistinct(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for n := 0; n < 2000; {
		ua1, s1, ua2, s2 := uas[r.IntN(4)], r.IntN(seconds), uas[r.IntN(4)], r.IntN(seconds)
		if ua1 == ua2 && s1 == s2 {
			continue
		}
		n++
		a, b := playfile.Marker(ua1, s1, 8192), playfile.Marker(ua2, s2, 8192)
		if c := corr(a, b); slices.Equal(a, b) || !(math.Abs(c) < 0.5) {
			t.Errorf("%s at %d and %s at %d: correlation %.3f", ua1, s1, ua2, s2, c)
		}
	}
}

// TestMarkerUnique checks every marker TestMarkerDistinct samples from: no
// two are equal, as sent or as the far end decodes them.
func TestMarkerUnique(t *testing.T) {
	sent, decoded := map[string]string{}, map[string]string{}
	for _, ua := range uas {
		for s := range seconds {
			name := fmt.Sprintf("%s at %d", ua, s)
			m := playfile.Marker(ua, s, 8192)
			for _, c := range []struct {
				seen map[string]string
				pcm  []int16
				as   string
			}{{sent, m, "sent"}, {decoded, playfile.Reference(m), "decoded"}} {
				var k []byte
				for _, v := range c.pcm {
					k = binary.LittleEndian.AppendUint16(k, uint16(v))
				}
				if other, ok := c.seen[string(k)]; ok {
					t.Fatalf("%s and %s have the same marker %s", other, name, c.as)
				}
				c.seen[string(k)] = name
			}
		}
	}
}

func TestMarkerNotConstant(t *testing.T) {
	for _, amp := range []int{1, 8192, math.MaxInt16} {
		m := playfile.Marker("ua-c", 3, amp)
		lo, hi := slices.Min(m), slices.Max(m)
		// 160 uniform draws from 2*amp+1 values.
		if lo == hi || int(lo) < -amp || int(hi) > amp {
			t.Errorf("amplitude %d: samples from %d to %d", amp, lo, hi)
		}
	}
}

func TestMarkerAmplitudeRange(t *testing.T) {
	for _, amp := range []int{0, -1, math.MaxInt16 + 1} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Marker with amplitude %d did not panic", amp)
				}
			}()
			playfile.Marker("ua-c", 3, amp)
		}()
	}
}

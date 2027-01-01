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

package gateway

import (
	"testing"

	"github.com/thc1006/dra-voip/test/media/inject"
)

func TestSpeech(t *testing.T) {
	loud, quiet := inject.PCMU(550, 8000, 1)[0], inject.PCMU(0, 0, 1)[0]
	type packet struct {
		payload []byte
		seq     int
		ssrc    uint32
	}
	run := func(from, n int, payload []byte, ssrc uint32) (out []packet) {
		for i := range n {
			out = append(out, packet{payload, from + i, ssrc})
		}
		return out
	}
	for _, tc := range []struct {
		name                 string
		packets              [][]packet
		wantBegins, wantEnds int
	}{
		{"tone", [][]packet{run(1, 5, loud, 1), run(6, 12, quiet, 1)}, 1, 1},
		{"short tone", [][]packet{run(1, 2, loud, 1), run(3, 9, quiet, 1)}, 0, 0},
		{"lost packet", [][]packet{run(1, 2, loud, 1), run(4, 2, loud, 1)}, 0, 0},
		{"two sources", [][]packet{run(1, 2, loud, 1), run(3, 2, loud, 2)}, 0, 0},
		{"tone of another source", [][]packet{run(1, 1, quiet, 1), run(2, 5, loud, 2), run(7, 12, quiet, 2)}, 0, 0},
		{"same tone twice", [][]packet{run(1, 3, loud, 1), run(4, 10, quiet, 1), run(1, 3, loud, 1), run(4, 10, quiet, 1)}, 1, 1},
		{"packets that come twice", [][]packet{run(1, 2, loud, 1), run(1, 2, loud, 1), run(3, 1, loud, 1)}, 1, 0},
		{"second tone", [][]packet{run(1, 3, loud, 1), run(4, 10, quiet, 1), run(14, 3, loud, 1), run(17, 10, quiet, 1)}, 2, 2},
		{"sequence wraps", [][]packet{run(65534, 4, loud, 1)}, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s speech
			begins, ends := 0, 0
			for _, run := range tc.packets {
				for _, p := range run {
					b, e := s.add(inject.Packet(false, uint16(p.seq), uint32(p.seq)*inject.Samples, p.ssrc, p.payload))
					if b {
						begins++
					}
					if e {
						ends++
					}
				}
			}
			if begins != tc.wantBegins || ends != tc.wantEnds {
				t.Errorf("%d begins and %d ends, want %d and %d", begins, ends, tc.wantBegins, tc.wantEnds)
			}
		})
	}
}

func FuzzSpeech(f *testing.F) {
	tone := inject.Packet(false, 1, inject.Samples, 0, inject.PCMU(550, 8000, 1)[0])
	f.Add(tone)
	f.Add(tone[:12])
	f.Add(append([]byte{0x90}, tone[1:]...))
	f.Fuzz(func(t *testing.T, p []byte) {
		var s speech
		if begins, ends := s.add(p); begins || ends {
			t.Errorf("one packet %x begins %v or ends %v the tone", p, begins, ends)
		}
	})
}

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
	"bytes"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g711"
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

func TestCommand(t *testing.T) {
	type packet struct {
		n    int // its place in the stream
		ssrc uint32
	}
	run := func(from, to int) (ps []packet) {
		for n := from; n < to; n++ {
			ps = append(ps, packet{n, 1})
		}
		return ps
	}
	for _, tc := range []struct {
		name    string
		packets []packet
		begin   int // of the command, or -1 if none
	}{
		{"whole", run(0, 60), 0},
		{"only the first", run(0, 130), 0},
		{"too short", run(0, 59), -1},
		{"gap", append(run(0, 59), run(60, 120)...), 60},
		{"gap and too short", append(run(0, 59), run(60, 119)...), -1},
		{"repeated packets", append(append(run(0, 30), run(0, 30)...), run(30, 60)...), 0},
		{"other source", append(append(run(0, 30), packet{30, 2}), run(30, 60)...), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c command
			var got [][]int16
			for _, p := range tc.packets {
				// Numbers and timestamps wrap in the first packets.
				b := inject.Packet(false, uint16(65530+p.n), uint32((p.n-3)*inject.Samples), p.ssrc, bytes.Repeat([]byte{byte(p.n)}, inject.Samples))
				if pcm := c.add(b); pcm != nil {
					got = append(got, pcm)
				}
			}
			if tc.begin < 0 {
				if len(got) != 0 {
					t.Errorf("%d commands, want none", len(got))
				}
				return
			}
			if len(got) != 1 || len(got[0]) != commandFrames*inject.Samples {
				t.Fatalf("%d commands, want one of %d frames", len(got), commandFrames)
			}
			for i, v := range got[0] {
				if want := g711.DecodeULaw(byte(tc.begin + i/inject.Samples)); v != want {
					t.Fatalf("sample %d is %d, want %d", i, v, want)
				}
			}
		})
	}
}

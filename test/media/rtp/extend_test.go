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

package rtp

import (
	"errors"
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)

// seqRun returns n packets sent every 20 ms from seq0 and ts0, each with a
// distinct payload.
func seqRun(seq0 uint16, ts0 uint32, at0 time.Time, n int) []Packet {
	pkts := make([]Packet, n)
	for i := range n {
		pkts[i] = Packet{
			At:        at0.Add(time.Duration(i) * 20 * time.Millisecond),
			Seq:       seq0 + uint16(i),
			Timestamp: ts0 + 160*uint32(i),
			Payload:   []byte{byte(i >> 16), byte(i >> 8), byte(i)},
		}
	}
	return pkts
}

// moveToEnd moves the packet with sequence number seq to the end, captured
// 1 ms after the last one.
func moveToEnd(pkts []Packet, seq uint16) []Packet {
	i := slices.IndexFunc(pkts, func(p Packet) bool { return p.Seq == seq })
	p := pkts[i]
	p.At = pkts[len(pkts)-1].At.Add(time.Millisecond)
	return append(slices.Delete(slices.Clone(pkts), i, i+1), p)
}

func mustExtend(t *testing.T, pkts []Packet) []Extended {
	t.Helper()
	ext, err := Extend(pkts, G0)
	if err != nil {
		t.Fatal(err)
	}
	if len(ext) != len(pkts) {
		t.Fatalf("%d results for %d packets", len(ext), len(pkts))
	}
	return ext
}

func checkExt(t *testing.T, ext []Extended, i int, want Extended) {
	t.Helper()
	if ext[i] != want {
		t.Errorf("packet %d: %+v, want %+v", i, ext[i], want)
	}
}

func TestExtendInOrder(t *testing.T) {
	ext := mustExtend(t, seqRun(1000, 0, t0, 100))
	checkExt(t, ext, 0, Extended{0, 1000})
	checkExt(t, ext, 99, Extended{0, 1099})
}

func TestExtendInvalidClock(t *testing.T) {
	for _, c := range []struct {
		name  string
		clock Clock
		want  string
	}{
		{"zero", Clock{}, "invalid clock {TSStep:0 Interval:0s}"},
		{"interval 0", Clock{TSStep: 160}, "invalid clock {TSStep:160 Interval:0s}"},
		{"tsstep 0", Clock{Interval: 20 * time.Millisecond}, "invalid clock {TSStep:0 Interval:20ms}"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Extend(seqRun(1000, 0, t0, 10), c.clock)
			if err == nil || err.Error() != c.want {
				t.Errorf("Extend = %v, want %s", err, c.want)
			}
		})
	}
}

func TestExtendWrap(t *testing.T) {
	ext := mustExtend(t, seqRun(65530, 7, t0, 17))
	checkExt(t, ext, 0, Extended{0, 65530})
	checkExt(t, ext, 16, Extended{0, 65546})
}

// 5001 arrives 99 behind the highest, inside A.1's misorder window.
func TestExtendLate99(t *testing.T) {
	pkts := moveToEnd(seqRun(5000, 0, t0, 101), 5001)
	pkts = append(pkts, Packet{At: t0.Add(101 * 20 * time.Millisecond), Seq: 5101, Timestamp: 101 * 160})
	ext := mustExtend(t, pkts)
	checkExt(t, ext, 100, Extended{0, 5001})
	checkExt(t, ext, 101, Extended{0, 5101})
}

// jumpAfter10 returns seqRun(1000, 0, t0, 10) followed by one packet whose
// sequence number jumps by jump, captured jump intervals later.
func jumpAfter10(jump uint16, ts uint32) []Packet {
	pkts := seqRun(1000, 0, t0, 10)
	return append(pkts, Packet{
		At:        pkts[9].At.Add(time.Duration(jump) * 20 * time.Millisecond),
		Seq:       1009 + jump,
		Timestamp: ts,
	})
}

// Below MAX_DROPOUT, A.1 takes the jump as is and the timestamp is not read.
func TestExtendSmallJump(t *testing.T) {
	for name, ts := range map[string]uint32{
		"continuous timestamp":    9*160 + 2999*160,
		"discontinuous timestamp": 9*160 + 777777,
	} {
		t.Run(name, func(t *testing.T) {
			ext := mustExtend(t, jumpAfter10(2999, ts))
			checkExt(t, ext, 10, Extended{0, 4008})
		})
	}
}

func TestExtendBigJump(t *testing.T) {
	for name, ts := range map[string]uint32{
		"continuous timestamp":    9*160 + 3000*160,
		"discontinuous timestamp": 9*160 + 777777,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Extend(jumpAfter10(3000, ts), G0); !errors.Is(err, ErrUnestimable) {
				t.Errorf("Extend = %v, want ErrUnestimable", err)
			}
		})
	}
}

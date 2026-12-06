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
	"strings"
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

// drop removes the packets at indexes from to to, inclusive.
func drop(pkts []Packet, from, to int) []Packet {
	return slices.Delete(slices.Clone(pkts), from, to+1)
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

// With TestExtendSmallJump, pins the boundary at MAX_DROPOUT.
func TestExtendBigJump(t *testing.T) {
	for _, c := range []struct {
		name string
		ts   uint32
		want Extended
	}{
		{"continuous timestamp", 9*160 + 3000*160, Extended{0, 4009}},
		{"discontinuous timestamp", 9*160 + 777777, Extended{1, 4009}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ext := mustExtend(t, jumpAfter10(3000, c.ts))
			checkExt(t, ext, 10, c.want)
		})
	}
}

// The sender's capture misses 4000 packets.
func TestExtendLongGap(t *testing.T) {
	ext := mustExtend(t, drop(seqRun(1000, 0, t0, 4200), 100, 4099))
	checkExt(t, ext, 99, Extended{0, 1099})
	checkExt(t, ext, 100, Extended{0, 5100})
	checkExt(t, ext, 199, Extended{0, 5199})
}

// The sender's capture misses 70000 packets, more than a cycle.
func TestExtendLongGapWithWrap(t *testing.T) {
	pkts := drop(seqRun(1000, 0, t0, 70200), 100, 70099)
	if pkts[100].Seq != 5564 {
		t.Fatalf("seq %d after the gap, want 5564", pkts[100].Seq)
	}
	ext := mustExtend(t, pkts)
	checkExt(t, ext, 100, Extended{0, 71100})
	checkExt(t, ext, 199, Extended{0, 71199})
}

// A.1 takes packets 100 and 150 behind the highest for big jumps; the
// timestamp places them late.
func TestExtendLateBeyondMisorder(t *testing.T) {
	pkts := moveToEnd(moveToEnd(seqRun(5000, 0, t0, 201), 5100), 5050)
	pkts = append(pkts, Packet{At: t0.Add(201 * 20 * time.Millisecond), Seq: 5201, Timestamp: 201 * 160})
	ext := mustExtend(t, pkts)
	checkExt(t, ext, 199, Extended{0, 5100})
	checkExt(t, ext, 200, Extended{0, 5050})
	checkExt(t, ext, 201, Extended{0, 5201})
}

func restart() []Packet {
	return append(seqRun(1000, 0, t0, 100), seqRun(40000, 123456789, t0.Add(3*time.Second), 100)...)
}

func TestExtendRestart(t *testing.T) {
	ext := mustExtend(t, restart())
	checkExt(t, ext, 99, Extended{0, 1099})
	checkExt(t, ext, 100, Extended{1, 40000})
	checkExt(t, ext, 199, Extended{1, 40099})
}

// lateAcrossRestart returns restart() with 1099 captured after 40000.
func lateAcrossRestart() []Packet {
	s := restart()
	late := s[99]
	late.At = s[100].At.Add(time.Millisecond)
	return slices.Concat(s[:99], []Packet{s[100], late}, s[101:])
}

// The late packet starts a segment of its own, and so does the next one.
func TestExtendLateAcrossRestart(t *testing.T) {
	ext := mustExtend(t, lateAcrossRestart())
	checkExt(t, ext, 98, Extended{0, 1098})
	checkExt(t, ext, 99, Extended{1, 40000})
	checkExt(t, ext, 100, Extended{2, 1099})
	checkExt(t, ext, 101, Extended{3, 40001})
	checkExt(t, ext, 199, Extended{3, 40099})
}

// The sender's capture misses 65541 packets, a jump of a cycle plus 6.
// Below 3000 the timestamp is not read, so the jump reads as 6, not 65542.
func TestExtendCycleGapLooksSmall(t *testing.T) {
	pkts := drop(seqRun(1000, 0, t0, 65800), 100, 65640)
	if pkts[100].Seq != 1105 {
		t.Fatalf("seq %d after the gap, want 1105", pkts[100].Seq)
	}
	checkExt(t, mustExtend(t, pkts), 100, Extended{0, 1105})
}

// cycleGapLooksLate returns packets whose capture misses 65436 packets
// after sequence number 1099, a jump of a cycle minus 99.
func cycleGapLooksLate() []Packet {
	return drop(seqRun(1000, 0, t0, 65800), 100, 65535)
}

// A known limit, not desired behavior: after a jump of a cycle minus 99, A.1
// takes the packets after it for late ones, and 1000 to 1099 are numbered
// twice.
func TestExtendCycleGapLooksLate(t *testing.T) {
	pkts := cycleGapLooksLate()
	if pkts[100].Seq != 1000 {
		t.Fatalf("seq %d after the gap, want 1000", pkts[100].Seq)
	}
	ext := mustExtend(t, pkts)
	checkExt(t, ext, 99, Extended{0, 1099})
	checkExt(t, ext, 100, Extended{0, 1000})
	checkExt(t, ext, 199, Extended{0, 1099})
	checkExt(t, ext, 200, Extended{0, 1100})
}

// unestimable returns 100 packets and one whose timestamp says a cycle
// passed while its capture time says none did.
func unestimable() []Packet {
	pkts := seqRun(1000, 0, t0, 100)
	return append(pkts, Packet{
		At:        pkts[99].At.Add(4001 * 20 * time.Millisecond),
		Seq:       uint16((1000 + 70100) % 65536),
		Timestamp: 70100 * 160,
	})
}

func TestExtendUnestimable(t *testing.T) {
	_, err := Extend(unestimable(), G0)
	if !errors.Is(err, ErrUnestimable) {
		t.Fatalf("Extend = %v, want ErrUnestimable", err)
	}
	if !strings.Contains(err.Error(), "timestamp 1, capture time 0") {
		t.Errorf("error %q does not give both cycle counts", err)
	}
}

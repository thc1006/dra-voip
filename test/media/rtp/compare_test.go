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
	"slices"
	"testing"
	"time"
)

// without removes the packets with the given sequence numbers.
func without(pkts []Packet, seqs ...uint16) []Packet {
	return slices.DeleteFunc(slices.Clone(pkts), func(p Packet) bool { return slices.Contains(seqs, p.Seq) })
}

func seqs(from, to uint16) []uint16 {
	var s []uint16
	for q := from; q <= to; q++ {
		s = append(s, q)
	}
	return s
}

// checkLoss compares the estimable counts of got and want.
func checkLoss(t *testing.T, got, want Result) {
	t.Helper()
	if got.Unestimable != "" {
		t.Fatalf("unestimable: %s", got.Unestimable)
	}
	if got.Lost != want.Lost || got.Denominator != want.Denominator || got.Extra != want.Extra || got.Segments != want.Segments {
		t.Errorf("Lost %d, Denominator %d, Extra %d, Segments %d; want %d, %d, %d, %d",
			got.Lost, got.Denominator, got.Extra, got.Segments, want.Lost, want.Denominator, want.Extra, want.Segments)
	}
}

func TestLossFirstLast(t *testing.T) {
	s := seqRun(1, 0, t0, 100)
	checkLoss(t, Compare(s, without(s, 1, 100), G0), Result{Lost: 2, Denominator: 100, Segments: 1})
}

func TestLossBlock(t *testing.T) {
	s := seqRun(1, 0, t0, 100)
	checkLoss(t, Compare(s, without(s, seqs(40, 59)...), G0), Result{Lost: 20, Denominator: 100, Segments: 1})
}

func TestLossAll(t *testing.T) {
	checkLoss(t, Compare(seqRun(1, 0, t0, 100), nil, G0), Result{Lost: 100, Denominator: 100, Segments: 1})
}

// Sender packets minus distinct receiver sequence numbers would give 1.
func TestLossBothSidesDuplicate(t *testing.T) {
	p := seqRun(100, 0, t0, 2)
	pkts := []Packet{p[0], p[0], p[1]}
	checkLoss(t, Compare(pkts, pkts, G0), Result{Denominator: 2, Segments: 1})
}

// Sender packets minus distinct receiver sequence numbers would give 0: the
// lost packet and the extra one cancel out.
func TestLossMissingAndExtra(t *testing.T) {
	p := seqRun(100, 0, t0, 4)
	r := Compare([]Packet{p[0], p[1], p[2]}, []Packet{p[0], p[2], p[3]}, G0)
	checkLoss(t, r, Result{Lost: 1, Extra: 1, Denominator: 3, Segments: 1})
}

func TestLossWrap(t *testing.T) {
	s := seqRun(65530, 7, t0, 17)
	checkLoss(t, Compare(s, s, G0), Result{Denominator: 17, Segments: 1})
	checkLoss(t, Compare(s, without(s, 0), G0), Result{Lost: 1, Denominator: 17, Segments: 1})
}

// Each side extending on its own would give Lost 500 and Extra 492.
func TestLossReceiverMissesPreWrap(t *testing.T) {
	s := seqRun(65530, 7, t0, 500)
	checkLoss(t, Compare(s, s[8:], G0), Result{Lost: 8, Denominator: 500, Segments: 1})
}

// The receiver misses 4000 packets across the wrap. Each side extending on
// its own would give Lost 7000 and Extra 3000 with A.1 restarting at the
// jump, or 7000 and 2999 restarting on the second packet as A.1 is written.
func TestLossLongGap(t *testing.T) {
	s := seqRun(62536, 7, t0, 10000)
	checkLoss(t, Compare(s, drop(s, 3000, 6999), G0), Result{Lost: 4000, Denominator: 10000, Segments: 1})
}

func TestLossRestart(t *testing.T) {
	s := restart()
	r := Compare(s, without(s, 1010, 1011, 40050, 40051, 40052), G0)
	checkLoss(t, r, Result{Lost: 5, Denominator: 200, Segments: 2})
}

// The sender's capture misses 4000 packets that the receiver has.
func TestLossSenderLongGap(t *testing.T) {
	all := seqRun(1000, 0, t0, 4200)
	r := Compare(drop(all, 100, 4099), drop(drop(all, 4150, 4150), 10, 11), G0)
	checkLoss(t, r, Result{Lost: 3, Extra: 4000, Denominator: 200, Segments: 1})
}

// The sender's capture misses sequence number 100 of the second cycle and the
// receiver that of the first. Matching across cycles would give Lost 0 and
// Extra 0.
func TestLossOtherCycleIsExtra(t *testing.T) {
	all := seqRun(0, 0, t0, 65700)
	r := Compare(drop(all, 65636, 65636), drop(all, 100, 100), G0)
	checkLoss(t, r, Result{Lost: 1, Extra: 1, Denominator: 65699, Segments: 1})
}

func TestLossUnestimable(t *testing.T) {
	r := Compare(unestimable(), unestimable(), G0)
	if r.Unestimable == "" || r != (Result{Unestimable: r.Unestimable}) {
		t.Errorf("%+v, want unestimable and nothing else", r)
	}
}

// TSStep 0 would divide by zero at the jump.
func TestLossInvalidClock(t *testing.T) {
	pkts := jumpAfter10(3000, 9*160+3000*160)
	r := Compare(pkts, pkts, Clock{Interval: 20 * time.Millisecond})
	if r.Unestimable == "" || r != (Result{Unestimable: r.Unestimable}) {
		t.Errorf("%+v, want unestimable and nothing else", r)
	}
}

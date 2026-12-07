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
	"fmt"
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

// Sender packets minus distinct receiver sequence numbers would give 1; the
// difference of the sets is 0.
func TestLossBothSidesDuplicate(t *testing.T) {
	p := seqRun(100, 0, t0, 2)
	pkts := []Packet{p[0], p[0], p[1]}
	checkSenderDuplicates(t, Compare(pkts, pkts, G0), 1, 0)
}

// A.1's expected minus received would be -1.
func TestLossDuplicate(t *testing.T) {
	s := seqRun(1, 0, t0, 100)
	r := Compare(s, slices.Insert(slices.Clone(s), 7, s[6]), G0)
	checkLoss(t, r, Result{Denominator: 100, Segments: 1})
	if want := (Side{Packets: 101, Duplicates: 1}); r.Receiver != want {
		t.Errorf("Receiver %+v, want %+v", r.Receiver, want)
	}
}

// swap56 swaps sequence numbers 5 and 6 of seqRun(1, ...) and keeps the
// capture times in order.
func swap56(pkts []Packet) []Packet {
	pkts = slices.Clone(pkts)
	pkts[4], pkts[5] = pkts[5], pkts[4]
	pkts[4].At, pkts[5].At = pkts[5].At, pkts[4].At
	return pkts
}

func TestLossReorder(t *testing.T) {
	s := seqRun(1, 0, t0, 100)
	t.Run("receiver", func(t *testing.T) {
		r := Compare(s, swap56(s), G0)
		checkLoss(t, r, Result{Denominator: 100, Segments: 1})
		if r.Receiver.Reordered != 1 || r.Sender.Reordered != 0 {
			t.Errorf("Receiver.Reordered %d, Sender.Reordered %d; want 1, 0", r.Receiver.Reordered, r.Sender.Reordered)
		}
	})
	t.Run("sender", func(t *testing.T) {
		r := Compare(swap56(s), s, G0)
		checkLoss(t, r, Result{Denominator: 100, Segments: 1})
		if r.Sender.Reordered != 1 || r.Receiver.Reordered != 0 {
			t.Errorf("Sender.Reordered %d, Receiver.Reordered %d; want 1, 0", r.Sender.Reordered, r.Receiver.Reordered)
		}
	})
}

// Sequence number 10 arrives 290 late, beyond A.1's misorder window; the
// receiver does not extend its own packets, so it is still matched.
func TestLossReceiverLate(t *testing.T) {
	s := seqRun(1, 0, t0, 300)
	r := Compare(s, moveToEnd(s, 10), G0)
	checkLoss(t, r, Result{Denominator: 300, Segments: 1})
	if r.Receiver.Reordered != 1 {
		t.Errorf("Receiver.Reordered %d, want 1", r.Receiver.Reordered)
	}
}

func TestLossConflict(t *testing.T) {
	p := seqRun(100, 0, t0, 3)
	changed := p[1]
	changed.Payload = []byte("changed")
	later := p[1]
	later.Timestamp += 8000
	for _, c := range []struct {
		name             string
		sender, receiver []Packet
		wantSnd, wantRcv Side
	}{
		{"receiver payload", p, []Packet{p[0], changed, p[2]},
			Side{Packets: 3}, Side{Packets: 3, Conflicts: 1}},
		{"receiver both payloads", p, []Packet{p[0], p[1], changed, p[2]},
			Side{Packets: 3}, Side{Packets: 4, Conflicts: 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := Compare(c.sender, c.receiver, G0)
			checkLoss(t, r, Result{Denominator: 3, Segments: 1})
			if r.Sender != c.wantSnd || r.Receiver != c.wantRcv {
				t.Errorf("Sender %+v, Receiver %+v; want %+v, %+v", r.Sender, r.Receiver, c.wantSnd, c.wantRcv)
			}
		})
	}
	// A conflict, not a duplicate; at the sender, the slot then stands for two packets.
	t.Run("sender timestamp", func(t *testing.T) {
		checkSenderConflicts(t, Compare([]Packet{p[0], p[1], later, p[2]}, p, G0), 1)
	})
}

// Extend splits the late packet and what follows into segments of their
// own; loss is still right and nothing counts as reordered.
func TestLossLateAcrossRestart(t *testing.T) {
	s := lateAcrossRestart()
	r := Compare(s, without(s, 1010, 40050), G0)
	checkLoss(t, r, Result{Lost: 2, Denominator: 200, Segments: 4})
	if r.Sender.Reordered != 0 || r.Receiver.Reordered != 0 {
		t.Errorf("Reordered %d and %d, want 0", r.Sender.Reordered, r.Receiver.Reordered)
	}
}

// restarts returns first, a packet of a restarted source and second after
// the source restarts again, with one SSRC: three segments.
func restarts(first, second Packet) []Packet {
	mid := Packet{At: t0.Add(20 * time.Millisecond), Seq: 5000, Timestamp: 9999, Payload: []byte("B")}
	second.At = t0.Add(40 * time.Millisecond)
	return []Packet{first, mid, second}
}

// After a restart, a source may reuse a sequence number, timestamp and
// payload. A receiver's copy then fits two sender packets equally, and
// which one it is decides what is lost or duplicated.
func TestLossAmbiguousAcrossRestart(t *testing.T) {
	a := Packet{At: t0, Seq: 1, Timestamp: 0, Payload: []byte("A")}
	changed := a
	changed.Payload = []byte("changed")
	s := restarts(a, a)
	for _, c := range []struct {
		name     string
		receiver []Packet
	}{
		{"same lists", s},
		{"one copy", s[:2]},
		{"changed copy", []Packet{changed, s[1]}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := Compare(s, c.receiver, G0)
			if r.Unestimable == "" || r != (Result{Unestimable: r.Unestimable}) {
				t.Errorf("%+v, want unestimable and nothing else", r)
			}
		})
	}
}

// The timestamp or the payload tells the segments apart, and a late copy of
// a packet sent once is a duplicate.
func TestLossUnambiguousAcrossRestart(t *testing.T) {
	a := Packet{At: t0, Seq: 1, Timestamp: 0, Payload: []byte("A")}
	otherTS, otherPayload := a, a
	otherTS.Timestamp = 160
	otherPayload.Payload = []byte("C")
	nearerAfterTie := slices.Concat(restarts(a, Packet{Seq: 1, Timestamp: 320, Payload: []byte("A")}),
		restarts(Packet{Seq: 5000, Timestamp: 9999, Payload: []byte("B")}, Packet{Seq: 1, Timestamp: 160, Payload: []byte("A")})[1:])
	for _, c := range []struct {
		name             string
		sender, receiver []Packet
		want             Result
		dups             int
	}{
		{"other timestamp", restarts(a, otherTS), restarts(a, otherTS), Result{Denominator: 3, Segments: 3}, 0},
		{"other payload", restarts(a, otherPayload), restarts(a, otherPayload), Result{Denominator: 3, Segments: 3}, 0},
		{"late copy", restarts(a, a)[:2], restarts(a, a), Result{Denominator: 2, Segments: 2}, 1},
		// Two earlier packets tie, and a later one is nearer.
		{"nearer after a tie", nearerAfterTie, nearerAfterTie[4:], Result{Lost: 4, Denominator: 5, Segments: 5}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := Compare(c.sender, c.receiver, G0)
			checkLoss(t, r, c.want)
			if r.Receiver.Duplicates != c.dups {
				t.Errorf("Receiver.Duplicates %d, want %d", r.Receiver.Duplicates, c.dups)
			}
		})
	}
}

// checkSenderConflicts checks that r is unestimable for n sender conflicts
// and nothing else.
func checkSenderConflicts(t *testing.T, r Result, n int) {
	t.Helper()
	want := fmt.Sprintf("unestimable: sender capture has sequence number conflicts (%d)", n)
	if r != (Result{Unestimable: want}) {
		t.Errorf("%+v, want Unestimable %q and nothing else", r, want)
	}
}

// checkSenderDuplicates checks that r is unestimable for dups sender
// duplicates, with lacks distinct sender packets missing at the receiver,
// and nothing else.
func checkSenderDuplicates(t *testing.T, r Result, dups, lacks int) {
	t.Helper()
	want := fmt.Sprintf("unestimable: sender capture has duplicates (%d); receiver lacks %d of the sender's distinct packets", dups, lacks)
	if r != (Result{Unestimable: want}) {
		t.Errorf("%+v, want Unestimable %q and nothing else", r, want)
	}
}

// After a jump of a cycle minus 99, 1000 to 1099 are numbered twice. Counted
// anyway, the denominator would shrink to 264 of 364 packets and a receiver
// that misses the old 1050 would show no loss.
func TestLossCycleGapLooksLate(t *testing.T) {
	s := cycleGapLooksLate()
	checkSenderConflicts(t, Compare(s, s, G0), 100)
	checkSenderConflicts(t, Compare(s, slices.Delete(slices.Clone(s), 50, 51), G0), 100)
}

// The source restarts 2 s later at the same sequence numbers, which look
// late, and the receiver has only the second ten. Counted anyway, Lost
// would be 0 of 10.
func TestLossShortRestart(t *testing.T) {
	first := seqRun(100, 0, t0, 10)
	second := seqRun(100, 8000, t0.Add(2*time.Second), 10)
	sender := slices.Concat(first, second)
	checkSenderConflicts(t, Compare(sender, second, G0), 10)
	d := Direction(Hop{Near: leg("a", ua, relayA, 7, sender)}, Hop{Far: leg("b", relayB, ub, 7, second)}, G0)
	checkSenderConflicts(t, d.EndToEnd, 10)
}

// The source sends the same packets twice, 2 s apart. Sequence number,
// timestamp and payload cannot tell a resend from a second generation of
// the source, and which it is decides the loss, so it is unestimable. The
// reason gives the difference of the sets, a lower bound, and so does the
// end to end result of Direction. lost and sent are the counts if the
// second time is a new generation.
func TestLossIdenticalGenerations(t *testing.T) {
	a := Packet{At: t0, Seq: 100, Timestamp: 0, Payload: []byte("A")}
	b := Packet{At: t0.Add(20 * time.Millisecond), Seq: 101, Timestamp: 160, Payload: []byte("B")}
	a2, b2 := a, b
	a2.At, b2.At = a.At.Add(2*time.Second), b.At.Add(2*time.Second)
	extra := Packet{At: b2.At.Add(20 * time.Millisecond), Seq: 200, Timestamp: 9999, Payload: []byte("X")}
	second := seqRun(100, 0, t0.Add(2*time.Second), 10)
	for _, c := range []struct {
		name             string
		sender, receiver []Packet
		dups, lacks      int
		lost, sent       int
	}{
		{"second pair", []Packet{a, b, a2, b2}, []Packet{a2, b2}, 2, 0, 2, 4},
		{"second 101", []Packet{a, b, a2, b2}, []Packet{b2}, 2, 1, 3, 4},
		{"second 101 and an extra", []Packet{a, b, a2, b2}, []Packet{b2, extra}, 2, 1, 3, 4},
		{"nothing received", []Packet{a, b, a2, b2}, nil, 2, 2, 4, 4},
		{"second ten", slices.Concat(seqRun(100, 0, t0, 10), second), second, 10, 0, 10, 20},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := Compare(c.sender, c.receiver, G0)
			if r.Unestimable == "" {
				t.Fatalf("Lost %d of %d; as two generations %d of %d", r.Lost, r.Denominator, c.lost, c.sent)
			}
			checkSenderDuplicates(t, r, c.dups, c.lacks)
			d := Direction(Hop{Near: leg("a", ua, relayA, 7, c.sender)}, Hop{Far: leg("b", relayB, ub, 7, c.receiver)}, G0)
			checkSenderDuplicates(t, d.EndToEnd, c.dups, c.lacks)
		})
	}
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

// A receiver timestamp less than half a cycle off matches; half a cycle
// off is the same number in another cycle.
func TestLossHalfCycleBound(t *testing.T) {
	half := uint32(1<<15) * G0.TSStep
	s := seqRun(100, 0, t0, 1)
	for _, c := range []struct {
		name string
		ts   uint32
		want Result
		conf int
	}{
		{"just inside", half - 1, Result{Denominator: 1, Segments: 1}, 1},
		{"just inside, earlier", -(half - 1), Result{Denominator: 1, Segments: 1}, 1},
		{"at half", half, Result{Lost: 1, Extra: 1, Denominator: 1, Segments: 1}, 0},
		{"at half, earlier", -half, Result{Lost: 1, Extra: 1, Denominator: 1, Segments: 1}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := s[0]
			p.Timestamp = c.ts
			r := Compare(s, []Packet{p}, G0)
			checkLoss(t, r, c.want)
			if r.Receiver.Conflicts != c.conf {
				t.Errorf("Receiver.Conflicts %d, want %d", r.Receiver.Conflicts, c.conf)
			}
		})
	}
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

// The receiver cannot see that 1 and 100 are missing.
func TestReceiverOnlyGap(t *testing.T) {
	r := ReceiverOnly(without(seqRun(1, 0, t0, 100), append(seqs(40, 59), 1, 100)...), G0)
	if want := (Result{ReceiverOnly: true, Gap: 20, Segments: 1, Receiver: Side{Packets: 78}}); r != want {
		t.Errorf("%+v, want %+v", r, want)
	}
}

func TestReceiverOnlyLongGap(t *testing.T) {
	r := ReceiverOnly(drop(seqRun(62536, 7, t0, 10000), 3000, 6999), G0)
	if !r.ReceiverOnly || r.Gap != 4000 || r.Segments != 1 {
		t.Errorf("%+v, want Gap 4000 in 1 segment", r)
	}
}

// One segment would give Gap 38900.
func TestReceiverOnlyRestart(t *testing.T) {
	r := ReceiverOnly(restart(), G0)
	if !r.ReceiverOnly || r.Gap != 0 || r.Segments != 2 {
		t.Errorf("%+v, want Gap 0 in 2 segments", r)
	}
}

// The same short restart seen only at the receiver: 100 to 104 are numbered
// twice, so the gap between first and last says nothing.
func TestReceiverOnlyShortRestart(t *testing.T) {
	r := ReceiverOnly(slices.Concat(seqRun(100, 0, t0, 5), seqRun(100, 8000, t0.Add(2*time.Second), 10)), G0)
	if want := "unestimable: receiver capture has sequence number conflicts (5)"; r != (Result{Unestimable: want}) {
		t.Errorf("%+v, want Unestimable %q and nothing else", r, want)
	}
}

// One packet with another payload is enough; duplicates alone are not.
func TestReceiverOnlyConflictOrDuplicates(t *testing.T) {
	s := seqRun(1, 0, t0, 10)
	other := s[3]
	other.At, other.Payload = other.At.Add(time.Millisecond), []byte("x")
	r := ReceiverOnly(slices.Concat(s[:4], []Packet{other}, s[4:]), G0)
	if want := "unestimable: receiver capture has sequence number conflicts (1)"; r != (Result{Unestimable: want}) {
		t.Errorf("one conflict: %+v, want Unestimable %q", r, want)
	}
	r = ReceiverOnly(slices.Concat(s[:5], []Packet{s[4], s[2]}, s[6:]), G0)
	if want := (Result{ReceiverOnly: true, Gap: 1, Segments: 1, Receiver: Side{Packets: 11, Duplicates: 2}}); r != want {
		t.Errorf("duplicates: %+v, want %+v", r, want)
	}
}

func TestReceiverOnlyEmpty(t *testing.T) {
	if r := ReceiverOnly(nil, G0); r.Unestimable == "" {
		t.Errorf("%+v, want unestimable", r)
	}
}

func TestReceiverOnlyInvalidClock(t *testing.T) {
	r := ReceiverOnly(seqRun(1, 0, t0, 10), Clock{})
	if r.Unestimable == "" || r != (Result{Unestimable: r.Unestimable}) {
		t.Errorf("%+v, want unestimable and nothing else", r)
	}
}

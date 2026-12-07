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
	"bytes"
	"fmt"
)

// Result is the RTP loss on one leg.
type Result struct {
	// Unestimable says why loss cannot be estimated; the other fields are
	// then zero.
	Unestimable string
	// Lost counts the sender's (segment, extended sequence number) pairs the
	// receiver lacks, out of Denominator.
	Lost, Denominator int
	// Extra counts distinct (sequence number, timestamp) pairs of receiver
	// packets that match no sender packet.
	Extra int
	// Segments counts the sender's source segments.
	Segments int
	// Sender and Receiver count each capture's own packets.
	Sender, Receiver Side
	// ReceiverOnly is set when the leg has no sender capture. Gap then counts
	// the extended numbers missing between the first and last of each
	// receiver segment, Segments counts the receiver's, and Lost,
	// Denominator and Extra are zero.
	ReceiverOnly bool
	Gap          int
}

// Side counts one capture's packets of a leg.
type Side struct {
	Packets int
	// Duplicates is Packets minus the number of distinct packets.
	Duplicates int
	// Reordered counts first copies captured after a higher extended
	// sequence number of their segment.
	Reordered int
	// Conflicts counts sequence numbers seen with two timestamps or
	// payloads, or at the receiver with one the sender's packet lacks.
	Conflicts int
}

// seqTS identifies a receiver packet that matches no sender packet.
type seqTS struct {
	seq uint16
	ts  uint32
}

// slot is an extended sequence number, or seqTS for an extra packet.
type slot struct {
	ext   Extended
	extra bool
	seqTS
}

type content struct {
	ts      uint32
	payload string
}

// tally collects one side's distinct packets per slot.
type tally struct {
	Side
	contents map[slot]map[content]bool
	high     map[int]int64 // highest extended number per segment
}

func newTally() *tally {
	return &tally{contents: map[slot]map[content]bool{}, high: map[int]int64{}}
}

func (t *tally) add(s slot, p Packet) {
	t.Packets++
	c := content{p.Timestamp, string(p.Payload)}
	cs := t.contents[s]
	if cs == nil {
		cs = map[content]bool{}
		t.contents[s] = cs
	}
	if cs[c] {
		t.Duplicates++
		return
	}
	cs[c] = true
	if s.extra {
		return
	}
	h, ok := t.high[s.ext.Segment]
	if ok && s.ext.Seq < h {
		t.Reordered++
	}
	if !ok || s.ext.Seq > h {
		t.high[s.ext.Segment] = s.ext.Seq
	}
}

// side returns t's counts, checking its contents against ref's if not nil.
func (t *tally) side(ref *tally) Side {
	sd := t.Side
	for s := range t.contents {
		if t.conflict(s, ref) {
			sd.Conflicts++
		}
	}
	return sd
}

// conflict reports whether t has two contents at s, or one that ref, if not
// nil, lacks there.
func (t *tally) conflict(s slot, ref *tally) bool {
	if len(t.contents[s]) > 1 {
		return true
	}
	if ref == nil || s.extra {
		return false
	}
	for c := range t.contents[s] {
		if !ref.contents[s][c] {
			return true
		}
	}
	return false
}

// Compare counts the loss between the sender's and the receiver's capture
// of one leg. Only the sender's packets are extended; each receiver packet
// takes the extended number of the sender packet it matches. Loss is
// unestimable if a receiver packet matches equally well two sender packets
// that Extend placed apart, as when a restarted source reuses a sequence
// number and timestamp: which one it is decides the loss. It is unestimable
// too if the sender's capture has sequence number conflicts: Extend numbered
// two different packets alike, as after a short restart, and one slot stands
// for both. Sender duplicates make it unestimable as well: a resend and a
// restarted source that repeats its packets look alike. The reason then
// counts them and the distinct sender packets the receiver lacks, a lower
// bound on the loss.
func Compare(sender, receiver []Packet, c Clock) Result {
	r, _, _ := compare(sender, receiver, c)
	return r
}

// compare is Compare that also counts the receiver's slots and those of them
// that are extra or conflict with the sender's.
func compare(sender, receiver []Packet, c Clock) (r Result, mismatched, slots int) {
	ext, err := Extend(sender, c)
	if err != nil {
		return Result{Unestimable: err.Error()}, 0, 0
	}
	snd, rcv := newTally(), newTally()
	bySeq := make(map[uint16][]int)
	for i, p := range sender {
		snd.add(slot{ext: ext[i]}, p)
		bySeq[p.Seq] = append(bySeq[p.Seq], i)
	}
	sndSide := snd.side(nil)
	if sndSide.Conflicts > 0 {
		return Result{Unestimable: fmt.Sprintf("%v: sender capture has sequence number conflicts (%d)", ErrUnestimable, sndSide.Conflicts)}, 0, 0
	}
	for i, p := range receiver {
		j, tie := match(p, sender, ext, bySeq[p.Seq], c)
		if tie >= 0 {
			return Result{Unestimable: fmt.Sprintf("%v: receiver packet %d matches sender packets %d (%+v) and %d (%+v) equally",
				ErrUnestimable, i, j, ext[j], tie, ext[tie])}, 0, 0
		}
		if j >= 0 {
			rcv.add(slot{ext: ext[j]}, p)
		} else {
			rcv.add(slot{extra: true, seqTS: seqTS{p.Seq, p.Timestamp}}, p)
		}
	}
	r = Result{Denominator: len(snd.contents), Sender: sndSide, Receiver: rcv.side(snd)}
	for s := range snd.contents {
		if rcv.contents[s] == nil {
			r.Lost++
		}
	}
	for s := range rcv.contents {
		if s.extra {
			r.Extra++
		}
		if s.extra || rcv.conflict(s, snd) {
			mismatched++
		}
	}
	if sndSide.Duplicates > 0 {
		return Result{Unestimable: fmt.Sprintf("%v: sender capture has duplicates (%d); receiver lacks %d of the sender's distinct packets",
			ErrUnestimable, sndSide.Duplicates, r.Lost)}, 0, 0
	}
	if len(ext) > 0 {
		r.Segments = ext[len(ext)-1].Segment + 1
	}
	return r, mismatched, len(rcv.contents)
}

// ReceiverOnly reports the gaps in the receiver's capture of a leg without a
// sender capture, extending the receiver's packets as Extend does. As in
// Compare, sequence number conflicts make them unestimable.
func ReceiverOnly(receiver []Packet, c Clock) Result {
	if len(receiver) == 0 {
		return Result{Unestimable: "no receiver packets and no sender capture"}
	}
	ext, err := Extend(receiver, c)
	if err != nil {
		return Result{Unestimable: err.Error()}
	}
	rcv := newTally()
	low := map[int]int64{}
	for i, p := range receiver {
		rcv.add(slot{ext: ext[i]}, p)
		if l, ok := low[ext[i].Segment]; !ok || ext[i].Seq < l {
			low[ext[i].Segment] = ext[i].Seq
		}
	}
	sd := rcv.side(nil)
	if sd.Conflicts > 0 {
		return Result{Unestimable: fmt.Sprintf("%v: receiver capture has sequence number conflicts (%d)", ErrUnestimable, sd.Conflicts)}
	}
	r := Result{ReceiverOnly: true, Segments: ext[len(ext)-1].Segment + 1, Receiver: sd}
	for seg, l := range low {
		r.Gap += int(rcv.high[seg]-l) + 1
	}
	r.Gap -= len(rcv.contents)
	return r
}

// match returns the index, among the sender packets at cands, of the one
// whose timestamp is nearest p's, preferring an equal payload. It returns -1
// if none is within half a sequence number cycle: one further off has the
// same sequence number in another cycle. tie is another candidate as good
// that Extend placed elsewhere, or -1.
func match(p Packet, sender []Packet, ext []Extended, cands []int, c Clock) (best, tie int) {
	best, tie = -1, -1
	bestDist, bestEq := int64(1<<15)*int64(c.TSStep), false
	for _, j := range cands {
		d := int64(int32(p.Timestamp - sender[j].Timestamp))
		d = max(d, -d)
		eq := bytes.Equal(sender[j].Payload, p.Payload)
		switch {
		case d < bestDist || d == bestDist && best >= 0 && eq && !bestEq:
			best, tie, bestDist, bestEq = j, -1, d, eq
		case d == bestDist && best >= 0 && eq == bestEq && ext[j] != ext[best]:
			tie = j
		}
	}
	return best, tie
}

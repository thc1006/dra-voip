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

import "bytes"

// Result is the RTP loss on one leg.
type Result struct {
	// Unestimable says why loss cannot be estimated; the other fields are
	// then zero.
	Unestimable string
	// Lost counts the sender's (segment, extended sequence number) pairs the
	// receiver lacks, out of Denominator.
	Lost, Denominator int
	// Extra counts distinct (sequence number, timestamp) pairs the receiver
	// has and the sender does not.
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
	for s, cs := range t.contents {
		if len(cs) > 1 {
			sd.Conflicts++
			continue
		}
		if ref == nil || s.extra {
			continue
		}
		for c := range cs {
			if !ref.contents[s][c] {
				sd.Conflicts++
			}
		}
	}
	return sd
}

// Compare counts the loss between the sender's and the receiver's capture
// of one leg. Only the sender's packets are extended; each receiver packet
// takes the extended number of the sender packet it matches.
func Compare(sender, receiver []Packet, c Clock) Result {
	ext, err := Extend(sender, c)
	if err != nil {
		return Result{Unestimable: err.Error()}
	}
	snd, rcv := newTally(), newTally()
	bySeq := make(map[uint16][]int)
	for i, p := range sender {
		snd.add(slot{ext: ext[i]}, p)
		bySeq[p.Seq] = append(bySeq[p.Seq], i)
	}
	for _, p := range receiver {
		if j := match(p, sender, bySeq[p.Seq], c); j >= 0 {
			rcv.add(slot{ext: ext[j]}, p)
		} else {
			rcv.add(slot{extra: true, seqTS: seqTS{p.Seq, p.Timestamp}}, p)
		}
	}
	r := Result{Denominator: len(snd.contents), Sender: snd.side(nil), Receiver: rcv.side(snd)}
	for s := range snd.contents {
		if rcv.contents[s] == nil {
			r.Lost++
		}
	}
	for s := range rcv.contents {
		if s.extra {
			r.Extra++
		}
	}
	if len(ext) > 0 {
		r.Segments = ext[len(ext)-1].Segment + 1
	}
	return r
}

// ReceiverOnly reports the gaps in the receiver's capture of a leg without a
// sender capture, extending the receiver's packets as Extend does.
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
	r := Result{ReceiverOnly: true, Segments: ext[len(ext)-1].Segment + 1, Receiver: rcv.side(nil)}
	for seg, l := range low {
		r.Gap += int(rcv.high[seg]-l) + 1
	}
	r.Gap -= len(rcv.contents)
	return r
}

// match returns the index, among the sender packets at cands, of the one
// whose timestamp is nearest p's, preferring an equal payload and then the
// earlier capture. It returns -1 if none is within half a sequence number
// cycle: one further off has the same sequence number in another cycle.
func match(p Packet, sender []Packet, cands []int, c Clock) int {
	best, bestDist := -1, int64(1<<15)*int64(c.TSStep)
	for _, j := range cands {
		d := int64(int32(p.Timestamp - sender[j].Timestamp))
		d = max(d, -d)
		if d < bestDist || d == bestDist && best >= 0 &&
			!bytes.Equal(sender[best].Payload, p.Payload) && bytes.Equal(sender[j].Payload, p.Payload) {
			best, bestDist = j, d
		}
	}
	return best
}

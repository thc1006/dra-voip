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
}

// seqTS identifies a receiver packet that matches no sender packet.
type seqTS struct {
	seq uint16
	ts  uint32
}

// Compare counts the loss between the sender's and the receiver's capture
// of one leg. Only the sender's packets are extended; each receiver packet
// takes the extended number of the sender packet it matches.
func Compare(sender, receiver []Packet, c Clock) Result {
	ext, err := Extend(sender, c)
	if err != nil {
		return Result{Unestimable: err.Error()}
	}
	received := make(map[Extended]bool, len(ext))
	bySeq := make(map[uint16][]int)
	for i, p := range sender {
		received[ext[i]] = false
		bySeq[p.Seq] = append(bySeq[p.Seq], i)
	}
	extra := make(map[seqTS]bool)
	for _, p := range receiver {
		if j := match(p, sender, bySeq[p.Seq], c); j >= 0 {
			received[ext[j]] = true
		} else {
			extra[seqTS{p.Seq, p.Timestamp}] = true
		}
	}
	r := Result{Denominator: len(received), Extra: len(extra)}
	for _, ok := range received {
		if !ok {
			r.Lost++
		}
	}
	if len(ext) > 0 {
		r.Segments = ext[len(ext)-1].Segment + 1
	}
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

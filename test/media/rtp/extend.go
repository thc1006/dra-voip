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
	"fmt"
	"time"
)

// Packet is one RTP packet as one capture point saw it. Slices of packets
// are in capture order.
type Packet struct {
	At          time.Time
	PayloadType uint8
	Seq         uint16
	Timestamp   uint32
	Payload     []byte
}

// Clock is how far the timestamp advances per packet and how often packets
// are sent.
type Clock struct {
	TSStep   uint32
	Interval time.Duration
}

// G0 is PCMU at 8000 Hz with 20 ms packets.
var G0 = Clock{TSStep: 160, Interval: 20 * time.Millisecond}

// Extended places a packet in a source segment and gives it an extended
// sequence number.
type Extended struct {
	Segment int
	Seq     int64
}

// ErrUnestimable is wrapped when loss cannot be estimated.
var ErrUnestimable = errors.New("unestimable")

// RFC 3550 A.1.
const (
	maxDropout  = 3000
	maxMisorder = 100
)

// Extend returns the segment and extended sequence number of each packet,
// as RFC 3550 A.1's update_seq extends them, without its probation and
// without its restart on a jump of 3000 (MAX_DROPOUT) or more.
//
// A jump of 3000 or more is read from the RTP timestamp. If it moved by the
// same number of packets, give or take whole cycles, the packet is numbered
// that far from the highest: ahead of it after a gap, behind it when late.
// Otherwise the jump is a restart that begins a new segment. A cycle count
// that the capture time contradicts is ErrUnestimable. A packet late across
// a restart is measured from the new source's highest; if that jump also
// reads as a restart, the packet starts a segment of its own, and so does
// the packet after it.
//
// Jumps below 3000 are taken as is, without reading the timestamp. A
// restart landing within one goes unseen; landing fewer than 100
// (MAX_MISORDER) behind the highest, it makes the old and new segments
// share extended numbers. A jump (the advance in sequence number from the
// highest) of whole cycles plus 0 to 2999 is counted as the remainder
// alone. A jump of whole cycles minus 1 to 99 makes the packets after it
// look late, so they share extended numbers with older packets and can
// hide a loss.
func Extend(pkts []Packet, c Clock) ([]Extended, error) {
	if c.TSStep == 0 || c.Interval <= 0 {
		return nil, fmt.Errorf("invalid clock %+v", c)
	}
	out := make([]Extended, len(pkts))
	var (
		seg  int
		high int64  // highest extended number in seg
		top  Packet // the packet that set high
	)
	for i, p := range pkts {
		udelta := p.Seq - top.Seq
		switch {
		case i == 0:
			high, top = int64(p.Seq), p
		case udelta == 0:
		case udelta < maxDropout:
			high, top = high+int64(udelta), p
		case udelta > 1<<16-maxMisorder:
			// Late; A.1 leaves it unextended. Negative if it falls in the
			// cycle before the segment's first packet.
			out[i] = Extended{seg, high + int64(udelta) - 1<<16}
			continue
		default:
			k, ok := cycles(p, top, udelta, c)
			if !ok {
				seg, high, top = seg+1, int64(p.Seq), p
				break
			}
			// Use capture time only to check k: it has half a cycle of slack.
			nt := int64(p.At.Sub(top.At).Round(c.Interval) / c.Interval)
			if kt := floorDiv(nt-int64(udelta)+1<<15, 1<<16); kt != k {
				return nil, fmt.Errorf("%w: sequence number jumps by %d at packet %d; cycles passed by timestamp %d, capture time %d",
					ErrUnestimable, udelta, i, k, kt)
			}
			ext := high + int64(udelta) + k<<16
			if ext <= high {
				out[i] = Extended{seg, ext}
				continue
			}
			high, top = ext, p
		}
		out[i] = Extended{seg, high}
	}
	return out, nil
}

// cycles returns how many sequence number cycles a jump of udelta from top
// to p spans by RTP timestamp, or false if the timestamp does not match the
// jump in any cycle, which Extend takes for a restart.
func cycles(p, top Packet, udelta uint16, c Clock) (int64, bool) {
	// Signed, so a late packet gives a negative count.
	dts := int64(int32(p.Timestamp - top.Timestamp))
	step := int64(c.TSStep)
	if dts%step != 0 {
		return 0, false
	}
	d := dts/step - int64(udelta)
	if d%(1<<16) != 0 {
		return 0, false
	}
	return d >> 16, true
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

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
	At        time.Time
	Seq       uint16
	Timestamp uint32
	Payload   []byte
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
// Jumps below 3000 are taken as is, without reading the timestamp. A
// restart landing within one goes unseen; landing fewer than 100
// (MAX_MISORDER) behind the highest, it makes the old and new segments
// share extended numbers.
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
			// Late; A.1 leaves it unextended. Negative if earlier than the
			// first packet.
			out[i] = Extended{seg, high + int64(udelta) - 1<<16}
			continue
		default:
			return nil, fmt.Errorf("%w: sequence number jumps by %d at packet %d; jumps of %d or more are not resolved",
				ErrUnestimable, udelta, i, maxDropout)
		}
		out[i] = Extended{seg, high}
	}
	return out, nil
}

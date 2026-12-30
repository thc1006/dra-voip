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

// Package ngstream splits the TCP NG connections of a capture into NG
// messages, a cookie, a space and a bencoded dictionary each.
package ngstream

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/offline"
)

// GateCookie is the form of the cookies the gate sends RTPengine: its
// epoch in hex, a dash and the request's number.
var GateCookie = regexp.MustCompile(`^[0-9a-f]{32}-[0-9]+$`)

// A Message is one NG message. At is the time of the segment that
// brought its last byte.
type Message struct {
	At     time.Time
	Cookie string
	Value  map[string]any
}

// A Direction is what one end of a TCP connection sent. Skipped counts
// the bytes before the first whole message, when the capture started, or
// went on after missed bytes, inside one; Cut the other bytes of no
// message, when the stream ended inside one or did not decode up to the
// next segment that begins one.
type Direction struct {
	Src, Dst netip.AddrPort
	Messages []Message
	Skipped  int
	Cut      int
}

// stream is a direction's bytes, with the offset and time of each
// segment's first byte.
type stream struct {
	d       Direction
	first   uint32 // sequence number of the first byte kept
	next    uint32 // and of the byte after the last
	started bool
	synced  bool // the stream starts at its SYN, so at a message
	ended   bool
	data    []byte
	offsets []int
	times   []time.Time
}

// Split returns the directions of the TCP connections in segs, in the
// order of their first segments, and the messages of each with a cookie
// that cookie matches in full. The segments must be in capture order: a
// retransmitted byte counts once. A capture that started on an open
// connection, with no SYN, starts at the first segment that begins a
// message. A SYN after a FIN or a reset starts a new direction, and so
// does a segment after bytes that the capture missed, whose messages count
// from the first segment that begins one. Missed bytes, and a segment
// before a direction's start, are an errMissed, beside the directions. When
// only an ACK shows the missed bytes, a message sent again after it counts
// twice.
func Split(segs []capture.TCP, cookie *regexp.Regexp) ([]Direction, error) {
	var order []*stream
	byEnds := map[[2]netip.AddrPort]*stream{}
	open := func(seg capture.TCP) *stream {
		s := &stream{d: Direction{Src: seg.Src, Dst: seg.Dst}}
		byEnds[[2]netip.AddrPort{seg.Src, seg.Dst}] = s
		order = append(order, s)
		return s
	}
	var first error
	for _, seg := range segs {
		s := byEnds[[2]netip.AddrPort{seg.Src, seg.Dst}]
		if s == nil || s.ended && seg.SYN {
			s = open(seg)
		}
		err := s.add(seg)
		if err != nil && int32(seg.Seq-s.first) > 0 {
			_ = open(seg).add(seg) // a new stream misses nothing
		}
		if err != nil && first == nil {
			first = fmt.Errorf("%v to %v: %w", seg.Src, seg.Dst, err)
		}
	}
	out := make([]Direction, 0, len(order))
	for _, s := range order {
		out = append(out, s.split(cookie))
	}
	return out, first
}

// errMissed is in Split's error: the capture missed bytes, so what it has
// may not be the first of its kind.
var errMissed = errors.New("the capture missed bytes")

func (s *stream) add(seg capture.TCP) error {
	switch {
	case s.ended:
		return nil
	case seg.SYN:
		s.first, s.next, s.started, s.synced = seg.Seq+1, seg.Seq+1, true, true
		return nil
	case !s.started && len(seg.Payload) > 0:
		s.first, s.next, s.started = seg.Seq, seg.Seq, true
	case !s.started:
		return nil
	}
	// Signed, so that a stream past 2^32 compares right.
	if int32(seg.Seq-s.first) < 0 {
		return fmt.Errorf("%w: a segment at sequence %d is before the stream's start at %d", errMissed, seg.Seq, s.first)
	}
	p := seg.Payload
	switch d := int32(s.next - seg.Seq); {
	case d < 0:
		return fmt.Errorf("%w: %d bytes before sequence %d", errMissed, -d, seg.Seq)
	case d > 0:
		p = p[min(int(d), len(p)):]
	}
	if len(p) > 0 {
		s.offsets, s.times = append(s.offsets, len(s.data)), append(s.times, seg.At)
		s.data = append(s.data, p...)
		s.next += uint32(len(p))
	}
	s.ended = seg.RST || seg.FIN
	return nil
}

// split decodes the stream's messages from its first message on.
func (s *stream) split(cookie *regexp.Regexp) Direction {
	// begin is where the first segment from pos on that begins a message does.
	begin := func(pos int) int {
		for _, off := range s.offsets {
			if _, _, err := message(s.data, off, cookie); off >= pos && err == nil {
				return off
			}
		}
		return len(s.data)
	}
	pos := 0
	if !s.synced {
		pos = begin(0)
		s.d.Skipped = pos
	}
	for pos < len(s.data) {
		m, next, err := message(s.data, pos, cookie)
		if err != nil {
			next = begin(pos)
			s.d.Cut += next - pos
			pos = next
			continue
		}
		// The segment of its last byte, next-1.
		i, _ := slices.BinarySearch(s.offsets, next)
		m.At = s.times[i-1]
		s.d.Messages = append(s.d.Messages, m)
		pos = next
	}
	return s.d
}

// message decodes the message at b[i:] and returns the index after it.
func message(b []byte, i int, cookie *regexp.Regexp) (Message, int, error) {
	sp := bytes.IndexByte(b[i:], ' ')
	if sp < 0 || !cookie.Match(b[i:i+sp]) {
		return Message{}, i, errors.New("no cookie")
	}
	v, next, err := offline.DecodeBencode(b, i+sp+1)
	if err != nil {
		return Message{}, i, err
	}
	d, ok := v.(map[string]any)
	if !ok {
		return Message{}, i, errors.New("not a dictionary")
	}
	return Message{Cookie: string(b[i : i+sp]), Value: d}, next, nil
}

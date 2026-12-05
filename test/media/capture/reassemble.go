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

package capture

import (
	"bytes"
	"encoding/binary"
	"slices"
	"time"
)

// fragTimeout is the Linux default of net.ipv4.ipfrag_time.
const fragTimeout = 30 * time.Second

// fragKey groups the fragments of one datagram. The interface is part of it,
// so that copies seen on two interfaces of an "any" capture stay apart.
type fragKey struct {
	src, dst            [4]byte
	proto               uint8
	id                  uint16
	ifIndex, captureIfc int
}

type fragPiece struct {
	off  int
	data []byte
}

type fragGroup struct {
	header []byte // of the fragment at offset 0
	total  int    // set by the fragment without MF; -1 until then
	maxEnd int
	pieces []fragPiece
	n      int // fragments seen
	first  time.Time
}

// reassembler collects IPv4 fragments within one read. The capture stands in
// for what the receiver got, so it gives up a datagram where Linux 6.12 does
// (net/ipv4/ip_fragment.c), after cutting a fragment with MF to a multiple of
// 8 bytes as Linux does: on an overlap other than a fragment inside an
// earlier one, which is ignored whatever its bytes; on an empty fragment; on
// a second end or data past the end; past 64 KiB; and 30 s after the first
// fragment. Unlike Linux, a fragment inside two adjacent earlier ones counts
// as an overlap, not a duplicate.
type reassembler struct {
	groups map[fragKey]*fragGroup
	lost   int // fragments of datagrams given up
}

func newReassembler() *reassembler { return &reassembler{groups: map[fragKey]*fragGroup{}} }

// add takes a fragment seen at at, with ip cut to its total length, and
// returns the whole IPv4 packet once every byte from 0 to the total length is
// there.
func (r *reassembler) add(ip []byte, ihl int, at time.Time, ifIndex, captureIfc int) []byte {
	k := fragKey{[4]byte(ip[12:16]), [4]byte(ip[16:20]), ip[9], binary.BigEndian.Uint16(ip[4:6]), ifIndex, captureIfc}
	g := r.groups[k]
	if g != nil && at.Sub(g.first) > fragTimeout {
		r.giveUp(k)
		g = nil
	}
	if g == nil {
		g = &fragGroup{total: -1, first: at}
		r.groups[k] = g
	}
	g.n++
	fo := binary.BigEndian.Uint16(ip[6:8])
	p := fragPiece{int(fo&0x1fff) * 8, bytes.Clone(ip[ihl:])}
	end, last := p.off+len(p.data), fo&0x2000 == 0
	if !last {
		end &^= 7
		p.data = p.data[:end-p.off]
	}
	if end == p.off || (last && (end < g.maxEnd || g.total >= 0 && end != g.total)) || (!last && g.total >= 0 && end > g.total) {
		r.giveUp(k)
		return nil
	}
	// As in Linux, the end counts even when the fragment is a duplicate.
	if last {
		g.total = end
	}
	g.maxEnd = max(g.maxEnd, end)
	for _, q := range g.pieces {
		qEnd := q.off + len(q.data)
		if p.off >= q.off && end <= qEnd {
			return nil // a duplicate; the first copy stays
		}
		if p.off < qEnd && q.off < end {
			r.giveUp(k)
			return nil
		}
	}
	if p.off == 0 {
		g.header = bytes.Clone(ip[:ihl])
	}
	g.pieces = append(g.pieces, p)
	if g.total < 0 || g.header == nil {
		return nil
	}
	slices.SortFunc(g.pieces, func(a, b fragPiece) int { return a.off - b.off })
	covered := 0
	for _, q := range g.pieces {
		if q.off > covered {
			return nil
		}
		covered = max(covered, q.off+len(q.data))
	}
	if len(g.header)+g.total > 0xffff {
		r.giveUp(k)
		return nil
	}
	delete(r.groups, k)
	whole := append(g.header, make([]byte, g.total)...)
	for _, q := range g.pieces {
		copy(whole[len(g.header)+q.off:], q.data)
	}
	binary.BigEndian.PutUint16(whole[2:4], uint16(len(whole)))
	binary.BigEndian.PutUint16(whole[6:8], 0)
	return whole
}

func (r *reassembler) giveUp(k fragKey) {
	r.lost += r.groups[k].n
	delete(r.groups, k)
}

// unreturned counts the fragments of datagrams given up or not complete.
func (r *reassembler) unreturned() int {
	n := r.lost
	for _, g := range r.groups {
		n += g.n
	}
	return n
}

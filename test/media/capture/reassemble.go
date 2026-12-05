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
	"fmt"
	"net/netip"
	"slices"
	"time"
)

// fragTimeout is the Linux default of net.ipv4.ipfrag_time.
const fragTimeout = 30 * time.Second

// fragMaxDist is the Linux default of net.ipv4.ipfrag_max_dist.
const fragMaxDist = 64

// Limits on what datagrams in progress hold at once. By default Linux holds
// 4 MiB per network namespace (net.ipv4.ipfrag_high_thresh).
const (
	maxFragHeld  = 1 << 16
	maxFragBytes = 64 << 20
)

// fragKey groups the fragments of one datagram. The interface is part of it,
// so that copies seen on two interfaces of an "any" capture stay apart.
type fragKey struct {
	src, dst            [4]byte
	host                [4]byte // dst's receiving host
	proto               uint8
	id                  uint16
	ifIndex, captureIfc int
}

// peer is k without destination, protocol and IP id. Linux counts fragments
// per source address and vif in each receiving host (inet_peer), and the
// capture interface keeps copies seen on two apart. This takes each host to
// have the addresses given to setHosts, or one, and nothing on the path to
// defragment before the capture point.
func (k fragKey) peer() fragKey {
	k.dst, k.proto, k.id = [4]byte{}, 0, 0
	return k
}

type fragPeer struct {
	seen   int // fragments added
	groups int // datagrams in progress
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
	seen   int // the peer's count at the last fragment
	bytes  int // of header and pieces
}

// reassembler collects IPv4 fragments within one read. The capture stands in
// for what the receiver got, so it gives up a datagram where Linux 6.12 does
// (net/ipv4/ip_fragment.c), after cutting a fragment with MF to a multiple of
// 8 bytes as Linux does: on an overlap other than a fragment inside an
// earlier one, which is ignored whatever its bytes; on an empty fragment; on
// a second end or data past the end; past 64 KiB; 30 s after the first
// fragment; and when more than 64 fragments from the peer came since the
// last one. Unlike Linux, a fragment inside two adjacent earlier ones counts
// as an overlap, not a duplicate.
type reassembler struct {
	groups map[fragKey]*fragGroup
	peers  map[fragKey]*fragPeer
	lost   int // fragments of datagrams given up
	// held and heldBytes count the pieces of datagrams in progress; past
	// maxHeld or maxBytes, err is set.
	held, heldBytes   int
	maxHeld, maxBytes int
	err               error
	nextSweep         time.Time
	hosts             map[[4]byte][4]byte // address to its host's first
}

func newReassembler() *reassembler {
	return &reassembler{groups: map[fragKey]*fragGroup{}, peers: map[fragKey]*fragPeer{}, maxHeld: maxFragHeld, maxBytes: maxFragBytes}
}

// add takes a fragment seen at at, with ip cut to its total length, and
// returns the whole IPv4 packet once every byte from 0 to the total length is
// there.
func (r *reassembler) add(ip []byte, ihl int, at time.Time, ifIndex, captureIfc int) []byte {
	k := r.key(ip, ifIndex, captureIfc)
	r.expire(at)
	pr := r.peers[k.peer()]
	if pr == nil {
		pr = &fragPeer{}
		r.peers[k.peer()] = pr
	}
	pr.seen++
	g := r.groups[k]
	if g == nil {
		pr.groups++
	}
	// Linux starts a datagram over 30 s after its first fragment, and when
	// more than fragMaxDist fragments from the peer came since its last one.
	if g == nil || at.Sub(g.first) > fragTimeout || pr.seen-g.seen > fragMaxDist {
		if g != nil {
			r.lost += g.n
			r.release(g)
		}
		g = &fragGroup{total: -1, first: at}
		r.groups[k] = g
	}
	g.n++
	g.seen = pr.seen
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
	n := len(p.data)
	if p.off == 0 {
		g.header = bytes.Clone(ip[:ihl])
		n += ihl
	}
	g.pieces = append(g.pieces, p)
	g.bytes += n
	r.held++
	r.heldBytes += n
	if r.held > r.maxHeld || r.heldBytes > r.maxBytes {
		r.err = fmt.Errorf("incomplete IPv4 datagrams hold %d fragments and %d bytes, over the limit of %d fragments or %d bytes",
			r.held, r.heldBytes, r.maxHeld, r.maxBytes)
		return nil
	}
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
	r.remove(k)
	whole := append(g.header, make([]byte, g.total)...)
	for _, q := range g.pieces {
		copy(whole[len(g.header)+q.off:], q.data)
	}
	binary.BigEndian.PutUint16(whole[2:4], uint16(len(whole)))
	binary.BigEndian.PutUint16(whole[6:8], 0)
	return whole
}

func (r *reassembler) key(ip []byte, ifIndex, captureIfc int) fragKey {
	dst := [4]byte(ip[16:20])
	host, ok := r.hosts[dst]
	if !ok {
		host = dst
	}
	return fragKey{[4]byte(ip[12:16]), dst, host, ip[9], binary.BigEndian.Uint16(ip[4:6]), ifIndex, captureIfc}
}

// cut takes a fragment whose header the capture holds but not all its data.
// The receiver had it whole, so it moves its peer's count and its
// datagram's last one, or starts that datagram over if too far behind; its
// bytes cannot be kept. A datagram past fragTimeout is the next add's.
func (r *reassembler) cut(ip []byte, ifIndex, captureIfc int) {
	k := r.key(ip, ifIndex, captureIfc)
	pr := r.peers[k.peer()]
	if pr == nil {
		return // no datagram in progress for the count to decide
	}
	pr.seen++
	if g := r.groups[k]; g != nil {
		if pr.seen-g.seen > fragMaxDist {
			r.giveUp(k)
			return
		}
		g.seen = pr.seen
	}
}

// setHosts says which addresses belong to one receiving host, a list per
// host; any other address is a host of its own.
func (r *reassembler) setHosts(hosts [][]netip.Addr) error {
	m := map[[4]byte][4]byte{}
	in := map[[4]byte]int{} // the host each address is listed for
	for i, h := range hosts {
		for _, a := range h {
			if !a.Is4() {
				return fmt.Errorf("host address %v is not IPv4", a)
			}
			switch j, dup := in[a.As4()]; {
			case dup && j == i:
				return fmt.Errorf("address %v given twice", a)
			case dup:
				return fmt.Errorf("address %v given for two hosts", a)
			}
			in[a.As4()] = i
			m[a.As4()] = h[0].As4()
		}
	}
	r.hosts = m
	return nil
}

func (r *reassembler) giveUp(k fragKey) {
	r.lost += r.groups[k].n
	r.remove(k)
}

func (r *reassembler) remove(k fragKey) {
	r.release(r.groups[k])
	delete(r.groups, k)
	pr := r.peers[k.peer()]
	if pr.groups--; pr.groups == 0 {
		delete(r.peers, k.peer())
	}
}

func (r *reassembler) release(g *fragGroup) {
	r.held -= len(g.pieces)
	r.heldBytes -= g.bytes
}

// expire gives up the datagrams that Linux would have timed out by at. It
// looks once per second of capture time; add checks a datagram's age itself.
func (r *reassembler) expire(at time.Time) {
	if at.Before(r.nextSweep) {
		return
	}
	r.nextSweep = at.Add(time.Second)
	for k, g := range r.groups {
		if at.Sub(g.first) > fragTimeout {
			r.giveUp(k)
		}
	}
}

// unreturned counts the fragments of datagrams given up or not complete.
func (r *reassembler) unreturned() int {
	n := r.lost
	for _, g := range r.groups {
		n += g.n
	}
	return n
}

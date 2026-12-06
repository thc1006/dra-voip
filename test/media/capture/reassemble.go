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

// fragKey groups the fragments of one datagram. The SLL2 ifindex and the
// pcapng interface are part of it, so that copies seen on two interfaces
// stay apart. In cooked v1 on "any", pcap or pcapng, the copies share a
// key and join one group.
type fragKey struct {
	src, dst            [4]byte
	host                [4]byte // dst's receiving host
	proto               uint8
	id                  uint16
	ifIndex, captureIfc int
}

// peer is k without destination, protocol, IP id and interface. Linux counts
// fragments per source address and vif, the ifindex of the L3 master device
// of the interface they came in on, in the receiving network namespace
// (net/ipv4/ip_fragment.c lines 91 to 92 and 487 in v6.12). A vif is 0 for
// an ordinary interface, and the readers take none other, so this counts per
// source and receiving host: one with the addresses given to setHosts, or
// one address. Copies of a fragment on interfaces the capture tells apart
// count once; see count. Nothing on the path is taken to defragment before
// the capture point.
func (k fragKey) peer() fragKey {
	k.dst, k.proto, k.id, k.ifIndex, k.captureIfc = [4]byte{}, 0, 0, 0, 0
	return k
}

// copyKey is what the copies of one fragment have in common: its addresses,
// protocol, IP id, total length, flags and offset.
type copyKey struct {
	src, dst  [4]byte
	proto     uint8
	id, n, fo uint16
}

// fragCopies counts a fragment on each capture interface that saw it.
type fragCopies struct {
	at    time.Time // when first seen
	peer  fragKey
	seens []int // the peer's count each time the host got it, as qp->rid
	ifcs  []ifcCount
}

type ifcCount struct{ ifIndex, captureIfc, n int }

type fragPeer struct {
	seen   int // fragments its host got; see count
	groups int // datagrams in progress
	copies int // fragments that count keeps
}

type fragPiece struct {
	off  int
	data []byte
}

// fragRun is [off, end) of fragments that arrived each at the highest end so
// far, or of one that did not (inet_frag_queue_insert).
type fragRun struct{ off, end int }

type fragGroup struct {
	header []byte // of the fragment at offset 0
	total  int    // set by the fragment without MF; -1 until then
	maxEnd int
	pieces []fragPiece
	runs   []fragRun
	tail   int   // index in runs of the run with the highest end
	ecn    uint8 // bit 1<<ECN of each fragment kept
	n      int   // fragments seen
	first  time.Time
	seen   int // the peer's count at the last fragment
	bytes  int // of header and pieces
}

// reassembler collects IPv4 fragments; a Follower keeps one across its reads.
// The capture stands in for what the receiver got, so it gives up a datagram
// where Linux 6.12 does (net/ipv4/ip_fragment.c), after cutting a fragment
// with MF to a multiple of 8 bytes as Linux does: on an overlap other than a
// fragment inside one earlier run (see fragRun), which is ignored whatever its
// bytes; on an empty fragment; on a second end or data past the end; past
// 64 KiB; 30 s after the first fragment; when more than 64 fragments from the
// peer came since the last one; and when its fragments mix ECN codepoint 0
// with another.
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
	// copies has the fragments that count keeps, oldest first in order.
	copies map[copyKey]*fragCopies
	order  []copyKey
}

func newReassembler() *reassembler {
	return &reassembler{groups: map[fragKey]*fragGroup{}, peers: map[fragKey]*fragPeer{}, maxHeld: maxFragHeld, maxBytes: maxFragBytes,
		copies: map[copyKey]*fragCopies{}}
}

// add takes a fragment seen at at, with ip cut to its total length, and
// returns the whole IPv4 packet once every byte from 0 to the total length is
// there.
func (r *reassembler) add(ip []byte, ihl int, at time.Time, ifIndex, captureIfc int) []byte {
	k := r.key(ip, ifIndex, captureIfc)
	r.expire(at)
	seen := r.count(ip, k, at)
	g := r.groups[k]
	if g == nil {
		r.peers[k.peer()].groups++
	}
	// Linux starts a datagram over 30 s after its first fragment, and when
	// more than fragMaxDist fragments from the peer came since its last one.
	if g == nil || at.Sub(g.first) > fragTimeout || seen-g.seen > fragMaxDist {
		if g != nil {
			r.lost += g.n
			r.release(g)
		}
		g = &fragGroup{total: -1, first: at}
		r.groups[k] = g
	}
	g.n++
	g.seen = seen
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
	if n := len(g.runs); n == 0 || end > g.runs[g.tail].end {
		// Past the highest end, only the last run is checked.
		switch {
		case n > 0 && p.off < g.runs[g.tail].end:
			r.giveUp(k)
			return nil
		case n > 0 && p.off == g.runs[g.tail].end:
			g.runs[g.tail].end = end
		default:
			g.runs = append(g.runs, fragRun{p.off, end})
			g.tail = n
		}
	} else {
		for _, q := range g.runs {
			if p.off < q.end && q.off < end {
				if p.off >= q.off && end <= q.end {
					return nil // a duplicate; the first copy stays
				}
				r.giveUp(k)
				return nil
			}
		}
		g.runs = append(g.runs, fragRun{p.off, end})
	}
	n := len(p.data)
	if p.off == 0 {
		g.header = bytes.Clone(ip[:ihl])
		n += ihl
	}
	g.pieces = append(g.pieces, p)
	g.ecn |= 1 << (ip[1] & 3)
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
	// Linux drops ECN codepoint 0 mixed with another (ip_frag_ecn_table).
	if len(g.header)+g.total > 0xffff || g.ecn&1 != 0 && g.ecn != 1 {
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
func (r *reassembler) cut(ip []byte, at time.Time, ifIndex, captureIfc int) {
	k := r.key(ip, ifIndex, captureIfc)
	seen := r.count(ip, k, at)
	if g := r.groups[k]; g != nil {
		if seen-g.seen > fragMaxDist {
			r.giveUp(k)
			return
		}
		g.seen = seen
	}
}

// count takes the fragment ip of datagram k, seen at at, toward its peer's
// count and returns the count it got, as Linux's qp->rid. The host got a
// fragment as often as the capture interface that saw it most, and the nth
// copy on an interface gets the count of the nth time the host got it.
// count keeps the fragments of the last fragTimeout, at most maxHeld, and
// their peers, so copies further apart count twice. A fragment's counts
// grow by one for each time the host got it, which maxHeld does not bound.
func (r *reassembler) count(ip []byte, k fragKey, at time.Time) int {
	for len(r.order) > 0 && at.Sub(r.copies[r.order[0]].at) > fragTimeout {
		r.dropCopy()
	}
	be := binary.BigEndian
	ck := copyKey{[4]byte(ip[12:16]), [4]byte(ip[16:20]), ip[9], be.Uint16(ip[4:6]), be.Uint16(ip[2:4]), be.Uint16(ip[6:8])}
	c := r.copies[ck]
	if c == nil {
		for len(r.order) > 0 && len(r.order) >= r.maxHeld {
			r.dropCopy()
		}
		pr := r.peers[k.peer()]
		if pr == nil {
			pr = &fragPeer{}
			r.peers[k.peer()] = pr
		}
		pr.copies++
		c = &fragCopies{at: at, peer: k.peer()}
		r.copies[ck] = c
		r.order = append(r.order, ck)
	}
	i := slices.IndexFunc(c.ifcs, func(x ifcCount) bool { return x.ifIndex == k.ifIndex && x.captureIfc == k.captureIfc })
	if i < 0 {
		i = len(c.ifcs)
		c.ifcs = append(c.ifcs, ifcCount{k.ifIndex, k.captureIfc, 0})
	}
	c.ifcs[i].n++
	if n := c.ifcs[i].n; n > len(c.seens) {
		pr := r.peers[c.peer]
		pr.seen++
		c.seens = append(c.seens, pr.seen)
	}
	return c.seens[c.ifcs[i].n-1]
}

// dropCopy forgets the oldest fragment that count keeps.
func (r *reassembler) dropCopy() {
	c := r.copies[r.order[0]]
	delete(r.copies, r.order[0])
	r.order = r.order[1:]
	pr := r.peers[c.peer]
	pr.copies--
	r.forget(c.peer, pr)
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
	pr.groups--
	r.forget(k.peer(), pr)
}

// forget drops the peer at key pk once nothing needs its count.
func (r *reassembler) forget(pk fragKey, pr *fragPeer) {
	if pr.groups == 0 && pr.copies == 0 {
		delete(r.peers, pk)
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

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

// Package sip judges the G2 lab cases whose calls are placed by scripted
// UAs.
package sip

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

// MaxGap is the longest time G0's oracle allows between two packets of a
// direction.
const MaxGap = 300 * time.Millisecond

// Packet is a line of a scripted UA's rtp-out.tsv or rtp-in.tsv.
type Packet struct {
	At       time.Time
	From, To netip.AddrPort
	SSRC     uint32
	Seq      uint16
	TS       uint32
	PT       uint8
	Marker   bool
	Sum      string // the payload's SHA-256, in hex
}

// wholeLines returns the lines of the log at path, without a last one
// that has no newline. That one and a failed read are its errors.
func wholeLines(path string) ([]string, []error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, []error{err}
	}
	lines := strings.Split(string(b), "\n")
	last := len(lines) - 1
	if lines[last] != "" {
		return lines[:last], []error{fmt.Errorf("%s line %d is cut short", path, last+1)}
	}
	return lines[:last], nil
}

// ReadPackets reads the rtp-out.tsv or rtp-in.tsv at path. With an error
// it returns the packets of the lines it could read.
func ReadPackets(path string) ([]Packet, error) {
	lines, bad := wholeLines(path)
	var ps []Packet
	for i, line := range lines {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 9 {
			bad = append(bad, fmt.Errorf("%s line %d: %d fields, want 9", path, i+1, len(f)))
			continue
		}
		var p Packet
		var ssrc, seq, ts, pt uint64
		var errs [8]error
		p.At, errs[0] = time.Parse(time.RFC3339Nano, f[0])
		p.From, errs[1] = netip.ParseAddrPort(f[1])
		p.To, errs[2] = netip.ParseAddrPort(f[2])
		ssrc, errs[3] = strconv.ParseUint(f[3], 10, 32)
		seq, errs[4] = strconv.ParseUint(f[4], 10, 16)
		ts, errs[5] = strconv.ParseUint(f[5], 10, 32)
		pt, errs[6] = strconv.ParseUint(f[6], 10, 7)
		p.Marker, errs[7] = strconv.ParseBool(f[7])
		if err := errors.Join(errs[:]...); err != nil {
			bad = append(bad, fmt.Errorf("%s line %d: %w", path, i+1, err))
			continue
		}
		p.SSRC, p.Seq, p.TS, p.PT, p.Sum = uint32(ssrc), uint16(seq), uint32(ts), uint8(pt), f[8]
		ps = append(ps, p)
	}
	return ps, errors.Join(bad...)
}

// ArrivalGap returns an error if from to to holds a time of more than
// MaxGap with no packet of in arriving.
func ArrivalGap(in []Packet, from, to time.Time) error {
	if gs := gaps(in, from, to); len(gs) > 0 {
		return errors.New(gs[0].String())
	}
	return nil
}

type gap struct{ from, to time.Time }

func (g gap) String() string {
	return fmt.Sprintf("no packet for %v from %s", g.to.Sub(g.from), g.from.Format("15:04:05.000"))
}

func gaps(in []Packet, from, to time.Time) []gap {
	at := []time.Time{from, to}
	for _, p := range in {
		if p.At.After(from) && p.At.Before(to) {
			at = append(at, p.At)
		}
	}
	slices.SortFunc(at, time.Time.Compare)
	var gs []gap
	for i := 1; i < len(at); i++ {
		if at[i].Sub(at[i-1]) > MaxGap {
			gs = append(gs, gap{at[i-1], at[i]})
		}
	}
	return gs
}

// A Way is one direction of a call's media in the bridge capture: from the
// UA Sender to the relay at Up, and from the relay to the other UA at Down.
type Way struct {
	Sender   string
	Up, Down netip.AddrPort
	Bridge   []capture.UDP
	Lost     string        // why the capture is not whole, or ""
	Bound    time.Duration // the most the relay may take, or 0 if unknown
}

// LogGaps judges the gaps of more than MaxGap from from to to in in, the
// receiving UA's log. Such a gap fails, unless the capture shows that it is
// not the relay's: Lost is empty, the capture has the packets logged before
// and after the gap and none between them that the UA did not log, and each
// gap of more than MaxGap from from to to in what the relay sent is the
// sender's own; a late read can hide one that follows it. The UA's gap is
// then void.
func (w Way) LogGaps(in []Packet, from, to time.Time) (fails, voids []string) {
	gs := gaps(in, from, to)
	if len(gs) == 0 {
		return nil, nil
	}
	up, down := w.packets(w.Up), w.packets(w.Down)
	held := slices.DeleteFunc(gaps(down, from, to), func(g gap) bool {
		i := slices.IndexFunc(down, func(p Packet) bool { return !p.At.Before(g.to) })
		return i > 0 && w.paused(up, down[i-1], down[i]) != nil
	})
	logged := sent(in)
	for _, g := range gs {
		between := around(down, in, g)
		unread := slices.DeleteFunc(slices.Clone(between), func(p Packet) bool { _, ok := logged[p.id()]; return ok })
		var most time.Duration
		var pause *gap    // of the sender
		relayGap := false // one that is not the sender's
		for i := 1; i < len(between); i++ {
			d := between[i].At.Sub(between[i-1].At)
			most = max(most, d)
			if d > MaxGap {
				pause = w.paused(up, between[i-1], between[i])
				relayGap = relayGap || pause == nil
			}
		}
		switch {
		case w.Lost != "" || between == nil || relayGap:
			fails = append(fails, g.String())
		case len(held) > 0:
			fails = append(fails, fmt.Sprintf("%v, and in the bridge capture %v", g, held[0]))
		case len(unread) > 0:
			fails = append(fails, fmt.Sprintf("%v, and packets of the bridge capture there that its log lacks: %d", g, len(unread)))
		case pause != nil:
			voids = append(voids, fmt.Sprintf("%v, but %s sent the relay %v", g, w.Sender, pause))
		default:
			d := g.to.Sub(g.from)
			voids = append(voids, fmt.Sprintf("%v, but at most %v without one in the bridge capture, %v less: the UA read them late", g, most, d-most))
		}
	}
	return fails, voids
}

// packets returns the RTP packets that the capture has to dst.
func (w Way) packets(dst netip.AddrPort) (ps []Packet) {
	for _, u := range w.Bridge {
		if h, _, err := rtp.Parse(u.Payload); err == nil && u.Dst == dst {
			ps = append(ps, Packet{At: u.At, SSRC: h.SSRC, Seq: h.Seq, TS: h.Timestamp})
		}
	}
	return ps
}

// paused returns the sender's gap between a and b, two packets that the
// relay sent one after the other, or nil if the time between them may be
// the relay's: the sender numbered another packet between them, wherever
// it went, the capture lacks one of the two from the sender, or the relay
// took more than Bound for b.
func (w Way) paused(up []Packet, a, b Packet) *gap {
	i := slices.IndexFunc(up, func(p Packet) bool { return p.id() == a.id() })
	j := slices.IndexFunc(up, func(p Packet) bool { return p.id() == b.id() })
	if b.Seq != a.Seq+1 || i < 0 || j < 0 || b.At.Sub(up[j].At) > w.Bound {
		return nil
	}
	return &gap{up[i].At, up[j].At}
}

// around returns seen from the last packet of in before g to the first
// after it, or nil if seen lacks one of the two. The relay may have sent
// either before too, so it takes the longest such part.
func around(seen, in []Packet, g gap) []Packet {
	after := slices.IndexFunc(in, func(p Packet) bool { return !p.At.Before(g.to) })
	if after < 1 {
		return nil
	}
	i := slices.IndexFunc(seen, func(p Packet) bool { return p.id() == in[after-1].id() })
	if i < 0 {
		return nil
	}
	for j := len(seen) - 1; j >= i; j-- {
		if seen[j].id() == in[after].id() {
			return seen[i : j+1]
		}
	}
	return nil
}

type packetID struct {
	ssrc uint32
	seq  uint16
	ts   uint32
}

func (p Packet) id() packetID { return packetID{p.SSRC, p.Seq, p.TS} }

func sent(out []Packet) map[packetID]Packet {
	m := map[packetID]Packet{}
	for _, p := range out {
		m[p.id()] = p
	}
	return m
}

// ErrUnpaired is Transit's error when no packet received was sent.
var ErrUnpaired = errors.New("no packet received was sent")

// Transit returns an error unless each packet of in that the peer's out
// sent, by SSRC, sequence number and timestamp, arrived no later than
// bound after it was sent and not before. eps is how far the two hosts'
// clocks may be apart, and widens both limits.
func Transit(out, in []Packet, bound, eps time.Duration) error {
	s := sent(out)
	paired := false
	for _, p := range in {
		o, ok := s[p.id()]
		if !ok {
			continue
		}
		paired = true
		if d := p.At.Sub(o.At); d-eps > bound || d+eps < 0 {
			return fmt.Errorf("packet %d of SSRC %d took %v, want 0 to %v within %v", p.Seq, p.SSRC, d, bound, eps)
		}
	}
	if !paired {
		return ErrUnpaired
	}
	return nil
}

// Payloads returns an error unless each packet of in carries the payload
// and payload type that the peer's out sent under its SSRC, sequence
// number and timestamp.
func Payloads(out, in []Packet) error {
	s := sent(out)
	for _, p := range in {
		o, ok := s[p.id()]
		switch {
		case !ok:
			return fmt.Errorf("packet %d of SSRC %d, timestamp %d, was never sent", p.Seq, p.SSRC, p.TS)
		case o.Sum != p.Sum || o.PT != p.PT:
			return fmt.Errorf("packet %d of SSRC %d arrived with payload type %d and payload %.12s, sent with %d and %.12s",
				p.Seq, p.SSRC, p.PT, p.Sum, o.PT, o.Sum)
		}
	}
	return nil
}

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
	"cmp"
	"errors"
	"fmt"
	"mime"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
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
		if len(f[8]) != 64 { // a write that failed may leave a part
			bad = append(bad, fmt.Errorf("%s line %d: a SHA-256 of %d digits, want 64", path, i+1, len(f[8])))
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
	Sender, Peer string
	SIP, PeerSIP netip.AddrPort // of Sender and Peer
	Call         string         // the Call-ID
	Holds        []uint32       // CSeqs of ua-a's INVITEs that plan a hold
	Up, Down     netip.AddrPort
	Bridge       []capture.UDP
	Lost         string        // why the capture is not whole, or ""
	Bound        time.Duration // the most the relay may take, or 0 if unknown
	held         []gap         // the planned holds, which Gaps sets
}

// Gaps judges the gaps of more than MaxGap in what the relay sent from
// from to to, and in in, the receiving UA's log, from from to end, where
// the log ends. Each counts: a late read can shorten the relay's gap in
// the log. The time of a planned hold is not judged.
func (w Way) Gaps(in []Packet, from, end, to time.Time) (fails, voids []string) {
	w.held = w.holds(to)
	known := w.Up.IsValid() && w.Down.IsValid()
	if !known {
		voids = append(voids, "the relay's address is not known")
	}
	for _, h := range append(slices.Clone(w.held), gap{to, to}) {
		if from.Before(h.from) {
			if known {
				f, v := w.relayGaps(in, from, h.from)
				fails, voids = append(fails, f...), append(voids, v...)
			}
			if end.Before(h.from) {
				h.from = end
			}
			f, v := w.logGaps(in, from, h.from)
			fails, voids = append(fails, f...), append(voids, v...)
		}
		if h.to.After(from) {
			from = h.to
		}
	}
	return fails, voids
}

// sdpID tells a message with an SDP from another of the same call.
func sdpID(m sipmsg.Message) string { return fmt.Sprint(m.Status, m.CSeqNum, m.CSeqMethod) }

// holds returns the planned holds of the sender before to: from when it
// got the SDP that asked for one to when the peer first sent one that did
// not, the resume. A hold with an SDP that the capture does not show
// whole, or that changed on its way, is left out. A message that came
// again does not count.
func (w Way) holds(to time.Time) (hs []gap) {
	var from time.Time
	came := map[bool]map[string]bool{true: {}, false: {}}
	for _, u := range w.Bridge {
		peer := u.Src == w.PeerSIP
		if !peer && u.Dst != w.SIP || !u.At.Before(to) {
			continue
		}
		m, err := sipmsg.Parse(u.Payload)
		if err != nil || m.CallID != w.Call || !hasSDP(m) || w.refused(m) {
			continue
		}
		k := sdpID(m)
		if came[peer][k] {
			continue
		}
		came[peer][k] = true
		got, stop, err := media(m)
		switch {
		case from.IsZero():
			if !peer && stop && w.planned(m) && w.unchanged(m, got, u.At) {
				from = u.At
			}
		case peer && err == nil && !stop:
			hs, from = append(hs, gap{from, u.At}), time.Time{}
		case !peer && !stop || !w.unchanged(m, got, u.At):
			from = time.Time{}
		}
	}
	return hs
}

// planned reports whether m, which the sender got, is a planned INVITE of
// ua-a or the answer to one.
func (w Way) planned(m sipmsg.Message) bool {
	return m.CSeqMethod == "INVITE" && slices.Contains(w.Holds, m.CSeqNum) && m.IsRequest == (w.Sender != "ua-a")
}

// unchanged reports whether the peer had sent m with the direction got
// and, if m is an answer, the offer reached the peer as it was sent.
func (w Way) unchanged(m sipmsg.Message, got string, at time.Time) bool {
	p, ok := w.seen(m, m.Status, at, func(u capture.UDP) bool { return u.Src == w.PeerSIP })
	sent, _, _ := media(p)
	if !ok || sent != got {
		return false
	}
	offer, reached := w.offer(m, at)
	return m.IsRequest || offer != "" && offer == reached
}

// relayGaps fails each gap in what the relay sent, unless the sender sent
// nothing either, untold, or the capture is not whole; the gap is then void.
func (w Way) relayGaps(in []Packet, from, to time.Time) (fails, voids []string) {
	up, down := w.packets(w.Up), w.packets(w.Down)
	relayed := sent(down)
	for _, g := range gaps(down, from, to) {
		why := "in the bridge capture, " + g.String()
		var pause *gap
		if i := slices.IndexFunc(down, func(p Packet) bool { return !p.At.Before(g.to) }); i > 0 {
			pause = w.paused(up, down[i-1], down[i])
		}
		missed := slices.ContainsFunc(in, func(p Packet) bool {
			_, ok := relayed[p.id()]
			return !ok && p.At.After(g.from) && p.At.Before(g.to)
		})
		switch {
		case w.Lost != "":
			voids = append(voids, why+", but "+w.Lost)
		case missed:
			voids = append(voids, why+", but the UA logged packets there that the capture lacks")
		case pause != nil:
			told, note := w.told(*pause)
			if told != "" {
				fails = append(fails, why+", as "+told)
				continue
			}
			voids = append(voids, fmt.Sprintf("%s, but %s sent the relay %v%s", why, w.Sender, pause, note))
		default:
			fails = append(fails, why)
		}
	}
	return fails, voids
}

// logGaps fails each gap in in, unless the capture shows that it is not the
// relay's: Lost is empty, and the capture has the packets logged before and
// after the gap, none between them that the UA did not log, and between
// them no gap that is not the sender's own. The gap is then void.
func (w Way) logGaps(in []Packet, from, end time.Time) (fails, voids []string) {
	if !end.After(from) {
		return nil, nil
	}
	up, down := w.packets(w.Up), w.packets(w.Down)
	logged := sent(in)
	for _, g := range gaps(in, from, end) {
		between := around(down, in, g)
		unread := slices.DeleteFunc(slices.Clone(between), func(p Packet) bool { _, ok := logged[p.id()]; return ok })
		var most time.Duration
		var pause *gap    // of the sender
		relayGap := false // one that is not the sender's
		var told, note string
		for i := 1; i < len(between); i++ {
			d := between[i].At.Sub(between[i-1].At)
			most = max(most, d)
			if d > MaxGap {
				pause = w.paused(up, between[i-1], between[i])
				relayGap = relayGap || pause == nil
				if pause != nil && told == "" {
					told, note = w.told(*pause)
				}
			}
		}
		switch {
		case w.Lost != "" || between == nil || relayGap:
			fails = append(fails, g.String())
		case len(unread) > 0:
			fails = append(fails, fmt.Sprintf("%v, and packets of the bridge capture there that its log lacks: %d", g, len(unread)))
		case told != "":
			fails = append(fails, fmt.Sprintf("%v, as %s", g, told))
		case pause != nil:
			voids = append(voids, fmt.Sprintf("%v, but %s sent the relay %v%s", g, w.Sender, pause, note))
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

// told returns which message asked the sender to send nothing in p, its
// pause, though the peer had sent it otherwise, or "", and a note of one
// that the peer sent so or that cannot be told. Only the last SDP before p
// and those in it count, less the offers it refused.
func (w Way) told(p gap) (told, note string) {
	for _, u := range w.Bridge {
		if u.Dst != w.SIP || !u.At.Before(p.to) {
			continue
		}
		at := u.At.Format("15:04:05.000")
		m, err := sipmsg.Parse(u.Payload)
		if errors.Is(err, sipmsg.ErrKeepAlive) {
			continue
		}
		if err != nil {
			note = fmt.Sprintf(", and the message it got at %s cannot be read: %v", at, err)
			continue
		}
		if m.CallID != w.Call || !hasSDP(m) && !accepts(m) || w.refused(m) {
			continue
		}
		if !u.At.After(p.from) {
			told, note = "", ""
		}
		if slices.ContainsFunc(w.held, func(h gap) bool { return h.from.Equal(u.At) }) {
			continue
		}
		name := cmp.Or(m.Method, fmt.Sprintf("%d to %s", m.Status, m.CSeqMethod))
		got, stop, err := media(m)
		if err != nil {
			note = fmt.Sprintf(", and the %s it got at %s cannot be read: %v", name, at, err)
		}
		if !stop {
			continue
		}
		asked := fmt.Sprintf(", as the %s at %s asked with %s, and ", name, at, got)
		peers, ok := w.seen(m, m.Status, u.At, func(u capture.UDP) bool { return u.Src == w.PeerSIP })
		sent, stop, err := media(peers)
		switch {
		case !ok:
			note = asked + "the capture lacks it as " + w.Peer + " sent it"
		case err != nil:
			note = fmt.Sprintf("%sas %s sent it, it cannot be read: %v", asked, w.Peer, err)
		case stop:
			if sent, reached := w.offer(m, u.At); sent != reached {
				told = fmt.Sprintf("%s's %s with %s reached %s with %s, and the %d to it at %s has %s", w.Sender, m.CSeqMethod, sent, w.Peer, reached, m.Status, at, got)
				continue
			}
			note = fmt.Sprintf(", as %s asked: its %s that %s got at %s has %s", w.Peer, name, w.Sender, at, sent)
		default:
			told = fmt.Sprintf("the %s at %s asked %s to send nothing: %s got %s, %s sent %s", name, at, w.Sender, w.Sender, got, w.Peer, sent)
		}
	}
	return told, note
}

// hasSDP reports whether m is a request or a 2xx with an SDP.
func hasSDP(m sipmsg.Message) bool {
	t, _, _ := mime.ParseMediaType(m.ContentType)
	return (m.IsRequest || m.Status/100 == 2) && t == "application/sdp" && len(m.Body) > 0
}

// accepts reports whether m is a 2xx to an INVITE.
func accepts(m sipmsg.Message) bool { return m.Status/100 == 2 && m.CSeqMethod == "INVITE" }

// seen returns the last message with m's IDs and this status, 0 for a
// request, that the capture has until at and side holds for.
func (w Way) seen(m sipmsg.Message, status int, at time.Time, side func(capture.UDP) bool) (last sipmsg.Message, ok bool) {
	for _, u := range w.Bridge {
		if u.At.After(at) || !side(u) {
			continue
		}
		s, err := sipmsg.Parse(u.Payload)
		if err == nil && s.CallID == m.CallID && s.Status == status && s.CSeqNum == m.CSeqNum && s.CSeqMethod == m.CSeqMethod {
			last, ok = s, true
		}
	}
	return last, ok
}

// offer returns what the sender's offer that m answers said as it was
// sent and as it reached the peer, or "" twice if that is not known.
func (w Way) offer(m sipmsg.Message, at time.Time) (sent, reached string) {
	o, ok := w.seen(m, 0, at, func(u capture.UDP) bool { return u.Src == w.SIP })
	p, got := w.seen(m, 0, at, func(u capture.UDP) bool { return u.Dst == w.PeerSIP })
	if m.IsRequest || !ok || !got {
		return "", ""
	}
	sent, _, err := media(o)
	reached, _, perr := media(p)
	if err != nil || perr != nil {
		return "", ""
	}
	return sent, reached
}

// refused reports whether the sender refused request m.
func (w Way) refused(m sipmsg.Message) bool {
	return m.IsRequest && slices.ContainsFunc(w.Bridge, func(u capture.UDP) bool {
		if u.Src != w.SIP {
			return false
		}
		a, err := sipmsg.Parse(u.Payload)
		return err == nil && a.CallID == w.Call && a.Status >= 300 && a.CSeqNum == m.CSeqNum && a.CSeqMethod == m.CSeqMethod
	})
}

// media returns what m says of the direction of its sender's audio, and
// whether that asks the UA that gets it to send nothing.
func media(m sipmsg.Message) (what string, stop bool, err error) {
	if !hasSDP(m) {
		return "no SDP", accepts(m), nil
	}
	s, err := sipmsg.ParseSDP(m.Body)
	if err != nil {
		return "", false, err
	}
	if s.Audio == nil {
		return "no audio stream", true, nil
	}
	what = "a=" + s.Audio.Dir
	stop = s.Audio.Dir == "inactive" || s.Audio.Dir == "sendonly"
	if s.Audio.Port == 0 {
		what, stop = what+", port 0", true
	}
	if s.ConnAddr.IsUnspecified() {
		what, stop = what+", c=0.0.0.0", true
	}
	return what, stop, nil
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

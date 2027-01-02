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
	"path/filepath"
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

// Established is what a capture shows of a call: when the caller got its
// 200 and sent its BYE, the CSeq of the caller's first re-INVITE, which in
// M05 holds the call, and where each UA sends its media, by the UA's SIP
// address.
type Established struct {
	From, To time.Time
	Hold     []uint32
	Relay    map[netip.AddrPort]netip.AddrPort
}

// Establish reads the call id of caller from bridge.
func Establish(bridge []capture.UDP, id string, caller, kamailio netip.AddrPort) Established {
	c := Established{Relay: map[netip.AddrPort]netip.AddrPort{}}
	for _, u := range bridge {
		m, err := sipmsg.Parse(u.Payload)
		if err != nil || m.CallID != id {
			continue
		}
		switch {
		// sipua counts from 1: a later 200 answers a re-INVITE.
		case u.Dst == caller && m.Status == 200 && m.CSeqMethod == "INVITE" && m.CSeqNum == 1 && c.From.IsZero():
			c.From = u.At
		case u.Src == caller && m.Method == "INVITE" && m.ToTag != "" && c.Hold == nil:
			c.Hold = []uint32{m.CSeqNum}
		case u.Src == caller && m.Method == "BYE" && c.To.IsZero():
			c.To = u.At
		}
		if s, err := sipmsg.ParseSDP(m.Body); err == nil && s.Audio != nil && u.Src == kamailio && !c.Relay[u.Dst].IsValid() {
			c.Relay[u.Dst] = netip.AddrPortFrom(s.ConnAddr, s.Audio.Port)
		}
	}
	return c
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
	Clock        time.Duration // how far the UAs' clocks may be from the capture's
	Pauses       bool          // Sender sends nothing in the hold: see unseenHold
	HoldLog      []SIPLine     // ua-a's log, as far as it can be read
	Covers       time.Time     // the SIP capture's last packet, or zero if its file or tcpdump shows a loss
	NoEnd        bool          // the capture lacks the call's end, so the sender or a hold may have gone on or not
	held         []gap         // the planned holds, which Gaps sets
	apart        bool          // the times of a log and the capture cannot be compared
	unseen       gap           // where the hold may be if the capture does not prove it, which Gaps sets
	doubt        string        // why it does not
}

// Ended returns why ps, the packet log of a UA whose sipua exited with
// exit, may be cut before to: it ends before, and exit is not 0 or 1, or
// the capture has a later packet to dst. With 1 the log may be cut unless
// the capture is whole.
func (w Way) Ended(ps []Packet, exit string, dst netip.AddrPort, from, to time.Time) string {
	last := from
	if len(ps) > 0 {
		last = ps[len(ps)-1].At
	}
	if !last.Before(to) {
		return ""
	}
	why := "ends at " + last.Format("15:04:05.000")
	if len(ps) == 0 {
		why = "is empty"
	}
	if exit != "0" && (exit != "1" || w.Lost != "") {
		return fmt.Sprintf("%s, and sipua exited with %q", why, exit)
	}
	seen := last.Add(w.Clock)
	if w.apart {
		seen = w.lastSeen(ps, dst)
	}
	for _, p := range w.Bridge {
		if p.Dst == dst && p.At.After(seen.Add(MaxGap)) {
			return fmt.Sprintf("%s, and the bridge capture has a packet at %s", why, p.At.Format("15:04:05.000"))
		}
	}
	return ""
}

// lastSeen returns when the capture has the last packet of ps to dst, or
// zero if it lacks that.
func (w Way) lastSeen(ps []Packet, dst netip.AddrPort) time.Time {
	if len(ps) == 0 {
		return time.Time{}
	}
	return sent(w.packets(dst))[ps[len(ps)-1].id()].At
}

// JudgeLog judges by Gaps the packet log of the receiving UA, whose files
// are in dir's directory out, up to where Ended says that it may be cut.
func (w Way) JudgeLog(dir, out string, from, to time.Time) (fails, voids []string) {
	log := filepath.Join(out, "rtp-in.tsv")
	in, err := ReadPackets(filepath.Join(dir, log))
	// Without an exit status, a log that ends early may be cut.
	exit, _ := os.ReadFile(filepath.Join(dir, out, "exit-status"))
	end := w.lastSent(to)
	if err != nil {
		// A line that cannot be read would look like a gap.
		voids, end = append(voids, err.Error()), from
	} else if cut := w.Ended(in, strings.TrimSpace(string(exit)), w.Down, from, end); cut != "" {
		voids, end = append(voids, log+" "+cut), from
		if len(in) > 0 {
			end = in[len(in)-1].At
		}
	}
	f, v := w.Gaps(in, from, end, to)
	return f, append(voids, v...)
}

// Gaps judges the gaps of more than MaxGap in what the relay sent from
// from to to, and in in, the receiving UA's log, from from to end, where
// the log ends. Each counts: a late read can shorten the relay's gap in
// the log. The time of a planned hold is not judged, only the way of the
// SDP that ends it, up to to. Gaps count only up to lastSent.
func (w Way) Gaps(in []Packet, from, end, to time.Time) (fails, voids []string) {
	last := w.lastSent(to)
	w.held, fails, voids = w.holds(to)
	w.unseen, w.doubt = w.unseenHold(to)
	known := w.Up.IsValid() && w.Down.IsValid()
	if !known {
		voids = append(voids, "the relay's address is not known")
	}
	for _, h := range append(slices.Clone(w.held), gap{last, last}) {
		if h.from.After(last) {
			h.from = last
		}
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

// apartGaps judges as Gaps does, when the clocks of in and the capture
// cannot be compared, in from from to end and the capture in bridge. It
// judges no gaps of a call with planned holds, which it could not place.
func (w Way) apartGaps(in []Packet, from, end time.Time, bridge window) (fails, voids []string) {
	if len(w.Holds) > 0 {
		return nil, nil
	}
	if w.Up.IsValid() && w.Down.IsValid() && !bridge.from.IsZero() {
		fails, voids = w.relayGaps(in, bridge.from, bridge.to)
	}
	f, v := w.logGaps(in, from, end)
	return append(fails, f...), append(voids, v...)
}

// sdpID tells a message with an SDP from another of the same call.
func sdpID(m sipmsg.Message) string { return fmt.Sprint(m.Status, m.CSeqNum, m.CSeqMethod) }

// holds returns the planned holds of the sender before to: from when it
// got the SDP that asked for one to its resume, the first SDP of the peer
// that did not. A resume that the sender did not accept does not end one,
// which then lasts until the sender sends again or accepts the next, or to
// to. fails and voids are of the way of each resume to the sender. A hold
// with an SDP that the capture does not show whole, or that changed on its
// way, is left out. A message that came again does not count.
func (w Way) holds(to time.Time) (hs []gap, fails, voids []string) {
	var from, asked time.Time // asked: when the peer sent a resume that the sender did not accept
	came := map[bool]map[string]bool{true: {}, false: {}}
	for _, u := range w.Bridge {
		peer := u.Src == w.PeerSIP
		if !peer && u.Dst != w.SIP || !u.At.Before(to) {
			continue
		}
		m, err := sipmsg.Parse(u.Payload)
		if err != nil || m.CallID != w.Call || !hasSDP(m) || w.final(m) >= 300 {
			continue
		}
		k := sdpID(m)
		if came[peer][k] {
			continue
		}
		came[peer][k] = true
		if again := w.sends(asked, u.At); !asked.IsZero() && again.Before(u.At) {
			hs, from, asked = append(hs, gap{from, again}), time.Time{}, time.Time{}
		}
		got, stop, err := media(m)
		switch {
		case from.IsZero():
			if !peer && stop && w.took(m) && w.planned(m) && w.unchanged(m, got, u.At) {
				from = u.At
			}
		case peer && err == nil && !stop:
			end, fail, void := w.resumed(m, got, u.At)
			fails, voids = append(fails, fail...), append(voids, void...)
			if asked = u.At; !end.IsZero() {
				hs, from, asked = append(hs, gap{from, end}), time.Time{}, time.Time{}
			}
		case !peer && err == nil && !stop:
			fail, void := w.unsent(m, got, u.At)
			fails, voids = append(fails, fail...), append(voids, void...)
			if w.took(m) {
				from, asked = time.Time{}, time.Time{}
			}
		case w.followed(m, err) && !w.unchanged(m, got, u.At):
			from, asked = time.Time{}, time.Time{}
		}
	}
	if !asked.IsZero() {
		hs = append(hs, gap{from, w.sends(asked, to)})
	}
	return hs, fails, voids
}

// holdSlack is how far outside the times of the hold's messages the sender
// may stop and go on: its packets may come late, after up to 220 ms under
// netem.
const holdSlack = 500 * time.Millisecond

// unseenHold returns when the sender's planned hold may be, and why the
// capture does not prove what happened in it. sipua counts from 1: ua-a's
// INVITE 2 asks for the hold, and the 200 to its INVITE 3 ends it. A time
// that HoldLog lacks is that of the capture's first message of the hold, or
// of the sender's 200 to the resume. Without that either, h starts before
// the call, or ends at to. h is empty if the sender does not pause, if the
// capture is whole up to the call's end, covers h, or shows that the hold or
// its resume reached the sender changed, or if HoldLog or the capture shows
// that one of them was refused.
func (w Way) unseenHold(to time.Time) (h gap, why string) {
	if !w.Pauses {
		return gap{}, ""
	}
	var first, answered [2]time.Time // of the hold and the resume, in the capture
	var missing []string
	for i, what := range []string{"hold", "resume"} {
		var sent, got, stops bool
		refused := final(w.HoldLog, false, uint32(i+2)).Status >= 300
		var asked, reached string // the directions
		for _, u := range w.Bridge {
			if m, err := sipmsg.Parse(u.Payload); err == nil && m.CallID == w.Call && m.CSeqMethod == "INVITE" && int(m.CSeqNum) == i+2 {
				first[i] = cmp.Or(first[i], u.At)
				switch dir, stop, err := media(m); {
				case m.Status >= 300:
					refused = true
				case m.Status == 200 && u.Src == w.SIP:
					answered[i] = cmp.Or(answered[i], u.At)
				case err != nil || !m.IsRequest:
				case u.Src == w.PeerSIP:
					sent, asked = true, dir
				case u.Dst == w.SIP:
					got, reached, stops = true, dir, stop
				}
			}
		}
		if refused || got && (stops != (what == "hold") || sent && asked != reached) {
			return gap{}, ""
		}
		if !sent {
			missing = append(missing, "the INVITE of the "+what+" from "+w.Peer)
		}
		if !got {
			missing = append(missing, "the INVITE of the "+what+" to "+w.Sender)
		}
		if answered[i].IsZero() {
			missing = append(missing, w.Sender+"'s 200 to the "+what)
		}
	}
	start, end := first[0], answered[1]
	where := "in what may be the hold, which " + w.Peer + "'s log does not show whole"
	asked := slices.IndexFunc(w.HoldLog, func(l SIPLine) bool { return l.Sent && l.Status == 0 && l.Method == "INVITE" && l.CSeq == 2 })
	if asked >= 0 {
		start = w.HoldLog[asked].At
	}
	if l := final(w.HoldLog, false, 3); l.Status == 200 {
		end = l.At
		if asked >= 0 && final(w.HoldLog, false, 2).Status == 200 {
			where = "in the hold that " + w.Peer + "'s log has"
		}
	}
	h = gap{start.Add(-holdSlack), to}
	if !end.IsZero() {
		h.to = end.Add(holdSlack)
	}
	open := w.NoEnd && !start.IsZero() && end.IsZero() // to is not its end
	switch {
	case w.Lost == "" && !w.NoEnd, w.Covers.After(h.to) && !open:
		return gap{}, ""
	case missing != nil:
		return h, where + ", and the bridge capture lacks " + strings.Join(missing, ", ")
	}
	return h, where + ", and the bridge capture may not cover it"
}

// inUnseenHold reports whether g may be the silence of a hold that the
// capture does not prove: the sender has one over MaxGap in g that is at
// most MaxGap shorter.
func (w Way) inUnseenHold(up []Packet, g gap) bool {
	return !g.from.Before(w.unseen.from) && !g.to.After(w.unseen.to) && slices.ContainsFunc(gaps(up, g.from, g.to), func(p gap) bool {
		return g.to.Sub(g.from)-p.to.Sub(p.from) <= MaxGap
	})
}

// lastSent returns when the sender sent the relay its last packet until to,
// if the capture is whole but for the call's end: the sender may have ended
// the call then. It returns to if not, or if the sender sent none, or if a
// message told it to stop that the peer had not sent so.
func (w Way) lastSent(to time.Time) time.Time {
	if !w.NoEnd || w.Lost != "" {
		return to
	}
	last := to
	for _, p := range w.packets(w.Up) {
		if !p.At.After(to) {
			last = p.At
		}
	}
	if told, _ := w.told(gap{last, to}); told != "" {
		return to
	}
	return last
}

// sends returns when the sender first sent media between from and to, or
// to if it did not.
func (w Way) sends(from, to time.Time) time.Time {
	for _, p := range w.packets(w.Up) {
		if p.At.After(from) && p.At.Before(to) {
			return p.At
		}
	}
	return to
}

// unsent judges m, which let the sender send again in a hold with the
// direction got, though the peer sent no such SDP in that time.
func (w Way) unsent(m sipmsg.Message, got string, at time.Time) (fails, voids []string) {
	why := fmt.Sprintf("%s got a resume with %s at %s, and ", w.Sender, got, at.Format("15:04:05.000"))
	p, ok := w.seen(m, m.Status, at, func(u capture.UDP) bool { return u.Src == w.PeerSIP })
	sent, _, err := media(p)
	switch {
	case !ok:
		what, proven := w.none(at)
		if proven {
			return []string{why + what}, nil
		}
		return nil, []string{why + what}
	case err != nil:
		return nil, []string{why + "it cannot be read as " + w.Peer + " sent it"}
	case sent == got: // before the hold
		return nil, nil
	}
	return []string{why + w.Peer + " sent it with " + sent}, nil
}

// resumed judges the way of the resume m to the sender. The peer sent it
// at at with the direction sent, and it must arrive so within MaxGap. end
// is when the hold ended: at, when m arrived if that took longer, or zero
// if the sender did not accept m, or got a 200 that cannot be read and sent
// no ACK to it.
func (w Way) resumed(m sipmsg.Message, sent string, at time.Time) (end time.Time, fails, voids []string) {
	if w.took(m) {
		end = at
	}
	const clock = "15:04:05.000"
	why := fmt.Sprintf("%s sent %s a resume with %s at %s", w.Peer, w.Sender, sent, at.Format(clock))
	for _, u := range w.Bridge {
		if u.Dst != w.SIP {
			continue
		}
		g, err := sipmsg.Parse(u.Payload)
		if err != nil || g.CallID != w.Call || sdpID(g) != sdpID(m) {
			continue
		}
		got, _, err := media(g)
		switch late := u.At.Sub(at); {
		case err != nil:
			if !w.followed(m, err) {
				end = time.Time{}
			}
			return end, nil, []string{fmt.Sprintf("%s, and what %s got at %s cannot be read: %v", why, w.Sender, u.At.Format(clock), err)}
		case got != sent:
			return end, []string{fmt.Sprintf("%s, and %s got it with %s", why, w.Sender, got)}, nil
		case end.IsZero():
			return end, nil, []string{fmt.Sprintf("%s, and %s got it at %s but the capture has no answer to it", why, w.Sender, u.At.Format(clock))}
		case late > MaxGap:
			return u.At, nil, []string{fmt.Sprintf("%s, and %s got it at %s, %v later", why, w.Sender, u.At.Format(clock), late)}
		}
		return end, nil, nil
	}
	if m.IsRequest && !end.IsZero() {
		return end, nil, []string{why + ", which " + w.Sender + " answered, but the capture lacks it as " + w.Sender + " got it"}
	}
	if u := w.unread(func(u capture.UDP) bool { return u.Dst == w.SIP && !u.At.Before(at) }); u != "" {
		return end, nil, []string{why + ", and " + w.Sender + " got " + u}
	}
	if w.Lost != "" {
		return end, nil, []string{why + ", which did not reach it, but " + w.Lost}
	}
	if !w.Covers.IsZero() && !w.Covers.After(at.Add(MaxGap)) {
		return end, nil, []string{why + ", which did not reach it, but the capture ends there"}
	}
	return end, []string{why + ", which did not reach it"}, nil
}

// unread names the first message that side holds for and that cannot be
// read, or returns "".
func (w Way) unread(side func(capture.UDP) bool) string {
	for _, u := range w.Bridge {
		if !side(u) {
			continue
		}
		if _, err := sipmsg.Parse(u.Payload); err != nil && !errors.Is(err, sipmsg.ErrKeepAlive) {
			return fmt.Sprintf("a message at %s that cannot be read: %v", u.At.Format("15:04:05.000"), err)
		}
	}
	return ""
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
// nothing either, untold, or in a hold that the capture does not prove, or
// the capture is not whole; the gap is then void.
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
			return !ok && (w.apart || p.At.After(g.from) && p.At.Before(g.to))
		})
		switch {
		case w.Lost != "":
			voids = append(voids, why+", but "+w.Lost)
		case !slices.ContainsFunc(w.Bridge, func(u capture.UDP) bool { return u.At.After(g.from.Add(MaxGap)) }):
			voids = append(voids, why+", but the capture ends there")
		case missed:
			voids = append(voids, why+", but the UA logged packets there that the capture lacks")
		case pause != nil:
			told, note := w.told(*pause)
			if told != "" {
				fails = append(fails, why+", as "+told)
				continue
			}
			voids = append(voids, fmt.Sprintf("%s, but %s sent the relay %v%s", why, w.Sender, pause, note))
		case w.inUnseenHold(up, g):
			voids = append(voids, why+", "+w.doubt)
		default:
			fails = append(fails, why)
		}
	}
	return fails, voids
}

// logGaps fails each gap in in, unless the capture shows that it is not the
// relay's: Lost is empty, and the capture has the packets logged before and
// after the gap, none between them that the UA did not log, and between
// them no gap that is not the sender's own. The gap is then void. So is one
// in a hold that the capture does not prove, if the sender has a silence
// over MaxGap in it that is at most MaxGap shorter.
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
		case w.inUnseenHold(up, g):
			voids = append(voids, fmt.Sprintf("%v, %s", g, w.doubt))
		case w.Lost != "" || between == nil || relayGap:
			fails = append(fails, g.String()+w.unproven(up, g))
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

// unproven says why the capture does not show that gap g of a UA's log is
// the sender's: it is not whole and shows no steady packets of the sender
// then either, it has packets that the sender sent then, or it lacks the
// packets around g.
func (w Way) unproven(up []Packet, g gap) string {
	n := 0
	for _, p := range up {
		if p.At.After(g.from) && p.At.Before(g.to) {
			n++
		}
	}
	switch {
	case w.Lost != "" && len(gaps(up, g.from, g.to)) > 0:
		return fmt.Sprintf(", and whether %s stopped sending is not known: %s", w.Sender, w.Lost)
	case n > 0:
		return fmt.Sprintf(", and packets of the bridge capture that %s sent the relay then: %d", w.Sender, n)
	}
	return fmt.Sprintf(", and the bridge capture does not show that %s stopped sending and went on", w.Sender)
}

// packets returns the RTP packets that the capture has to dst.
func (w Way) packets(dst netip.AddrPort) (ps []Packet) {
	for _, u := range w.Bridge {
		if u.Dst != dst {
			continue
		}
		if h, _, err := rtp.Parse(u.Payload); err == nil {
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
// and those in it count, less the offers it did not accept.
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
		if m.CallID != w.Call || !hasSDP(m) && !needsSDP(m) || !w.took(m) {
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
			what, proven := w.none(u.At)
			if proven {
				told = fmt.Sprintf("the %s at %s asked %s to send nothing: %s got %s, %s", name, at, w.Sender, w.Sender, got, what)
				continue
			}
			note = asked + what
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

// needsSDP reports whether m is an INVITE or a 2xx to one: a UA that gets
// one without an SDP sends nothing.
func needsSDP(m sipmsg.Message) bool {
	return (m.IsRequest || m.Status/100 == 2) && m.CSeqMethod == "INVITE"
}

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

// final returns the status of the sender's final response to request m, or
// 0 if m is no request or the capture has no such response.
func (w Way) final(m sipmsg.Message) int {
	for _, u := range w.Bridge {
		if !m.IsRequest || u.Src != w.SIP {
			continue
		}
		a, err := sipmsg.Parse(u.Payload)
		if err == nil && a.CallID == w.Call && a.Status >= 200 && a.CSeqNum == m.CSeqNum && a.CSeqMethod == m.CSeqMethod {
			return a.Status
		}
	}
	return 0
}

// took reports whether the sender follows m: a response, or a request that
// it accepted.
func (w Way) took(m sipmsg.Message) bool { return !m.IsRequest || w.final(m)/100 == 2 }

// followed is took for a message whose SDP was read with err: a 200 that
// cannot be read counts only if the capture has the sender's ACK to it.
func (w Way) followed(m sipmsg.Message, err error) bool {
	return w.took(m) && (err == nil || m.IsRequest || slices.ContainsFunc(w.Bridge, func(u capture.UDP) bool {
		a, err := sipmsg.Parse(u.Payload)
		return err == nil && u.Src == w.SIP && a.CallID == w.Call && a.Method == "ACK" && a.CSeqNum == m.CSeqNum
	}))
}

// none says that the capture lacks a message as the peer sent it until at.
// It is proven that the peer sent none if the capture lost nothing, has the
// first INVITE of the call as a UA sent it and one of the peer's messages,
// and all of the peer's until at can be read.
func (w Way) none(at time.Time) (what string, proven bool) {
	what = "the capture lacks it as " + w.Peer + " sent it"
	if u := w.unread(func(u capture.UDP) bool { return u.Src == w.PeerSIP && !u.At.After(at) }); u != "" {
		return what + ", but has " + u, false
	}
	var first, peer bool
	for _, u := range w.Bridge {
		m, err := sipmsg.Parse(u.Payload)
		if err != nil || m.CallID != w.Call || u.Src != w.SIP && u.Src != w.PeerSIP {
			continue
		}
		first = first || m.Method == "INVITE" && m.ToTag == ""
		peer = peer || u.Src == w.PeerSIP
	}
	if !first || !peer || w.Lost != "" {
		return what, false
	}
	byTime := func(x, y capture.UDP) int { return x.At.Compare(y.At) }
	from, to := slices.MinFunc(w.Bridge, byTime).At, slices.MaxFunc(w.Bridge, byTime).At
	return fmt.Sprintf("%s sent none in the capture, which is whole from %s to %s", w.Peer, from.Format("15:04:05.000"), to.Format("15:04:05.000")), true
}

// media returns what m says of the direction of its sender's audio, and
// whether that asks the UA that gets it to send nothing.
func media(m sipmsg.Message) (what string, stop bool, err error) {
	if !hasSDP(m) {
		return "no SDP", needsSDP(m), nil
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
	m := make(map[packetID]Packet, len(out))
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

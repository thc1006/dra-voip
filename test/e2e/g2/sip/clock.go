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

package sip

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// anyClock is a Run's Clock when nothing bounds it.
const anyClock = 24 * time.Hour

// clockRecords are the lab driver's probes of the clock of each UA's VM.
var clockRecords = map[string]string{"ua-a": "clock/probe-ua-1.txt", "ua-b": "clock/probe-ua-2.txt",
	"ua-c": "clock/probe-ua-1.txt", "ua-d": "clock/probe-ua-2.txt"}

// relayClock is the lab driver's probe of the clock of the relay's VM.
const relayClock = "clock/probe-worker-a.txt"

// unclocked returns why the times of r's UAs and of its bridge capture
// cannot be compared, or nil.
func (r Run) unclocked() []string {
	return r.unread(clockRecords[r.A.Name], clockRecords[r.B.Name])
}

// clockOff returns how far the clock of a VM may be off the lab host's at
// the times at, by the record of probes at path. With an error that is
// anyClock, or a bound over the lab's limit.
func clockOff(path string, at []time.Time) (time.Duration, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return anyClock, err
	}
	rec, err := clock.ParseProbes(bytes.NewReader(data))
	if err != nil {
		return anyClock, err
	}
	if len(at) == 0 {
		return anyClock, errors.New("no time in its logs to check")
	}
	most, near := 0.0, clock.Nearby(rec.Probes)
	for _, t := range at {
		_, _, eps, err := clock.Epsilon(near(t.UnixNano()), t.UnixNano(), lab.BuildRateBound)
		if err != nil {
			return anyClock, fmt.Errorf("at %s: %w", t.Format("15:04:05.000"), err)
		}
		most = max(most, eps)
	}
	off := time.Duration(math.Ceil(most))
	if off > lab.BuildEpsilonMax {
		return off, fmt.Errorf("the clock may be off by %v, want at most %v", off, lab.BuildEpsilonMax)
	}
	return off, nil
}

// times returns the times in u's logs.
func (u UA) times() (at []time.Time) {
	for _, l := range u.SIP {
		at = append(at, l.At)
	}
	for _, p := range slices.Concat(u.Out, u.In) {
		at = append(at, p.At)
	}
	return at
}

// window is the part of a call whose media is judged, by one clock. The
// zero window is not known and has no time.
type window struct{ from, to time.Time }

func (w window) has(at time.Time) bool {
	return !w.from.IsZero() && !at.Before(w.from) && !at.After(w.to)
}

// until returns w up to a second before end, or the zero window if none of
// it is left or w is not known.
func (w window) until(end time.Time) window {
	if end = end.Add(-time.Second); end.Before(w.to) {
		w.to = end
	}
	if w.from.IsZero() || !w.from.Before(w.to) {
		return window{}
	}
	return w
}

// windows are that part by the clocks of ua-a, ua-b and the bridge capture.
type windows struct{ a, b, bridge window }

// ownWindow returns the window of a call of length by the clock of lines,
// its messages as ua-a's sip.log would have them, and of both. ua-a got the
// 200 after the first copy of it here and before its ACK. The window starts
// no later than both does, and is both without a 200.
func ownWindow(lines []SIPLine, length time.Duration, both window) window {
	t0, _, ok := established(lines)
	if !ok {
		return both
	}
	w := window{both.from, t0.Add(length - time.Second)}
	if i := slices.IndexFunc(lines, func(l SIPLine) bool { return l.Sent && l.Method == "ACK" }); i >= 0 {
		if at := lines[i].At.Add(time.Second); w.from.IsZero() || at.Before(w.from) {
			w.from = at
		}
	}
	if w.from.IsZero() || !w.from.Before(w.to) {
		return window{}
	}
	return w
}

// last returns when u last sent or got a packet.
func (u UA) last() (at time.Time) {
	for _, ps := range [][]Packet{u.Out, u.In} {
		if n := len(ps); n > 0 && ps[n-1].At.After(at) {
			at = ps[n-1].At
		}
	}
	return at
}

// ownWindows returns the windows of c, a call of length, each by the
// messages and the media of its own place. What a UA got shows when the
// other had sent. A broken sip.log may lack the first 200. The capture tells
// how long after the 200 a Stopped run ends. Without a 200 there or the
// time of the stop, each window ends a second before its media first ends in
// one direction. If the clocks have a bound, all end a second before the last
// packet of the UA whose packets end first.
func (r Run) ownWindows(c call, length time.Duration) windows {
	bridge := Way{Bridge: r.Bridge}
	w := windows{
		a:      talk(r.A.Out, r.A.In),
		b:      talk(r.B.Out, r.B.In),
		bridge: talk(bridge.packets(c.Legs.RelayForCaller.RTP), bridge.packets(c.Legs.RelayForCallee.RTP)),
	}
	if r.Stopped != "" {
		t0, _, ok := established(r.onBridge(c.ID))
		if r.unclocked() == nil {
			// By one clock, all three end with the UA whose packets end first. A
			// UA still sends when the relay sends it nothing.
			end := r.A.last()
			if b := r.B.last(); end.IsZero() || !b.IsZero() && b.Before(end) {
				end = b
			}
			both := window{to: end}
			for _, x := range []window{w.a, w.b, w.bridge} {
				if both.from.IsZero() || !x.from.IsZero() && x.from.Before(both.from) {
					both.from = x.from
				}
			}
			both = both.until(end)
			return windows{both, both, both}
		}
		if !ok || r.Stop.IsZero() {
			return w
		}
		length = min(length, r.Stop.Sub(t0))
	}
	w.bridge = ownWindow(r.onBridge(c.ID), length, w.bridge)
	if r.Unread[r.A.Name+"/out/sip.log"] == "" {
		w.a = ownWindow(r.A.SIP, length, w.a)
	}
	if r.Unread[r.B.Name+"/out/sip.log"] == "" {
		w.b = ownWindow(peerOf(r.B.SIP), length, w.b)
	}
	return w
}

// ownBYE returns that ua-b got the BYE too early for a call of length by
// its own clock, if r is unclocked, and why it is.
func (r Run) ownBYE(length time.Duration) (fails, voids []string) {
	if voids = r.unclocked(); voids != nil {
		fails = r.shortAtB(length)
	}
	return fails, voids
}

// shortAtB returns that ua-b got the BYE too early for a call of length by
// its own clock, or nil.
func (r Run) shortAtB(length time.Duration) []string {
	// ua-b sent the 200 before ua-a got it. The second is for clocks that do
	// not run alike. A clock set back during the call is not told apart.
	t0, _, ok := established(peerOf(r.B.SIP))
	// Without the call's first INVITE, t0 may be that of a re-INVITE.
	if !ok || !reached(r.B.SIP, 1) || r.Unread["ua-b/out/sip.log"] != "" || byeFirst(r.B.SIP, false, time.Time{}) != nil {
		return nil
	}
	if err := byeFirst(r.B.SIP, false, t0.Add(length-time.Second)); err != nil {
		return []string{"ua-b, by its own clock: " + err.Error()}
	}
	return nil
}

// untilEnd returns in without the packets that go on from the last of out,
// the sender's log, which may be cut there.
func untilEnd(out, in []Packet) []Packet {
	if len(out) == 0 {
		return in
	}
	last := out[len(out)-1]
	return slices.DeleteFunc(in, func(p Packet) bool {
		n := p.Seq - last.Seq // wraps
		return p.SSRC == last.SSRC && n != 0 && p.TS-last.TS == 160*uint32(n)
	})
}

// sentIn returns when the sender sent the first and the last packet of in,
// by its log out.
func sentIn(out, in []Packet) window {
	var w window
	s := sent(out)
	for _, p := range in {
		o, ok := s[p.id()]
		switch {
		case !ok:
			continue
		case w.from.IsZero():
			w.from = o.At
		}
		w.to = o.At
	}
	return w
}

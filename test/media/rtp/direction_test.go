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
	"fmt"
	"net/netip"
	"testing"
	"time"
)

func leg(point string, src, dst netip.AddrPort, ssrc uint32, pkts []Packet) *Leg {
	return &Leg{Key{CapturePoint: point, IfIndex: -1, CaptureInterface: -1, Src: src, Dst: dst, SSRC: ssrc}, pkts}
}

func checkUnestimable(t *testing.T, name string, r Result, want string) {
	t.Helper()
	if r.Unestimable != want {
		t.Errorf("%s: Unestimable %q, want %q (%+v)", name, r.Unestimable, want, r)
	}
}

// A capture on the bridge is the only capture point.
func TestDirectionOneCapturePoint(t *testing.T) {
	s := seqRun(1, 0, t0, 100)
	up := leg("bridge", ua, relayA, 7, s)
	down := leg("bridge", relayB, ub, 7, without(s, 20, 21, 22))
	d := Direction(Hop{up, up}, Hop{down, down}, G0)
	checkUnestimable(t, "SenderToRelay", d.SenderToRelay, "one capture point")
	checkUnestimable(t, "RelayToReceiver", d.RelayToReceiver, "one capture point")
	checkLoss(t, d.EndToEnd, Result{Lost: 3, Denominator: 100, Segments: 1})
}

// threeTaps returns hops captured at three taps: A's sees 1 to 100, the
// worker's misses 10 and 11 from A and 50 more toward B, and B's misses 70
// to 73 more.
func threeTaps(downSSRC uint32) (up, down Hop) {
	s := seqRun(1, 0, t0, 100)
	up = Hop{leg("a", ua, relayA, 7, s), leg("worker", ua, relayA, 7, without(s, 10, 11))}
	down = Hop{
		leg("worker", relayB, ub, downSSRC, without(s, 10, 11, 50)),
		leg("b", relayB, ub, downSSRC, without(s, 10, 11, 50, 70, 71, 72, 73)),
	}
	return up, down
}

// The packet the relay drops shows only end to end.
func TestDirectionThreeCapturePoints(t *testing.T) {
	up, down := threeTaps(7)
	d := Direction(up, down, G0)
	checkLoss(t, d.SenderToRelay, Result{Lost: 2, Denominator: 100, Segments: 1})
	checkLoss(t, d.RelayToReceiver, Result{Lost: 4, Denominator: 97, Segments: 1})
	checkLoss(t, d.EndToEnd, Result{Lost: 7, Denominator: 100, Segments: 1})
}

func TestDirectionSSRCChanged(t *testing.T) {
	up, down := threeTaps(9)
	d := Direction(up, down, G0)
	checkUnestimable(t, "EndToEnd", d.EndToEnd, "SSRC changes at the relay")
	checkLoss(t, d.SenderToRelay, Result{Lost: 2, Denominator: 100, Segments: 1})
	checkLoss(t, d.RelayToReceiver, Result{Lost: 4, Denominator: 97, Segments: 1})
}

func TestDirectionNoSenderCapture(t *testing.T) {
	up, down := threeTaps(7)
	up.Near = nil
	d := Direction(up, down, G0)
	if r := d.SenderToRelay; !r.ReceiverOnly || r.Gap != 2 {
		t.Errorf("SenderToRelay %+v, want Gap 2", r)
	}
	if r := d.EndToEnd; !r.ReceiverOnly || r.Gap != 7 {
		t.Errorf("EndToEnd %+v, want Gap 7", r)
	}
	checkLoss(t, d.RelayToReceiver, Result{Lost: 4, Denominator: 97, Segments: 1})
}

// The direction carries no packets, as with a wrong advertised address. Each
// capture point that saw nothing has a Leg without packets and SSRC 0.
func TestDirectionEmptySender(t *testing.T) {
	zero := func(name string, r Result) {
		t.Helper()
		if r != (Result{}) {
			t.Errorf("%s: %+v, want all zero", name, r)
		}
	}
	t.Run("bridge only", func(t *testing.T) {
		up, down := leg("bridge", ua, relayA, 0, nil), leg("bridge", relayB, ub, 0, nil)
		d := Direction(Hop{up, up}, Hop{down, down}, G0)
		checkUnestimable(t, "SenderToRelay", d.SenderToRelay, "one capture point")
		checkUnestimable(t, "RelayToReceiver", d.RelayToReceiver, "one capture point")
		zero("EndToEnd", d.EndToEnd)
	})
	t.Run("three taps", func(t *testing.T) {
		d := Direction(
			Hop{leg("a", ua, relayA, 0, nil), leg("worker", ua, relayA, 0, nil)},
			Hop{leg("worker", relayB, ub, 0, nil), leg("b", relayB, ub, 0, nil)}, G0)
		zero("SenderToRelay", d.SenderToRelay)
		zero("RelayToReceiver", d.RelayToReceiver)
		zero("EndToEnd", d.EndToEnd)
	})
	// Unless both ends have packets, SSRCs are not compared.
	t.Run("receiver has SSRC 7", func(t *testing.T) {
		s := seqRun(1, 0, t0, 100)
		d := Direction(
			Hop{leg("a", ua, relayA, 0, nil), leg("worker", ua, relayA, 0, nil)},
			Hop{leg("worker", relayB, ub, 7, s), leg("b", relayB, ub, 7, s)}, G0)
		zero("SenderToRelay", d.SenderToRelay)
		checkLoss(t, d.RelayToReceiver, Result{Denominator: 100, Segments: 1})
		checkLoss(t, d.EndToEnd, Result{Extra: 100})
	})
}

// The rewrite test counts the receiver's slots: a duplicate counts once,
// and a slot with a changed copy is a conflict.
func TestDirectionRewriteCounts(t *testing.T) {
	s := seqRun(10, 1600, t0, 3)
	changed := func(p Packet) Packet {
		p.Payload = []byte("changed")
		return p
	}
	extra := Packet{At: t0.Add(60 * time.Millisecond), Seq: 40, Timestamp: 6400, Payload: []byte("extra")}
	for _, c := range []struct {
		name             string
		sender, receiver []Packet
		rewrites         bool
	}{
		{"conflict and extra", s, []Packet{s[0], changed(s[1]), extra}, true},
		{"changed twice", s[:1], []Packet{changed(s[0]), changed(s[0])}, true},
		{"duplicates count once", s, []Packet{s[0], s[0], s[0], s[0], changed(s[1]), extra}, true},
		{"changed copy among good ones", s, []Packet{s[0], s[1], changed(s[1]), s[2]}, false},
		{"one conflict of three", s, []Packet{s[0], changed(s[1]), s[2]}, false},
		// Exactly half is not more than half.
		{"half extra", s, []Packet{s[0], extra}, false},
		{"half conflict", s, []Packet{s[0], changed(s[1])}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := Direction(Hop{Near: leg("a", ua, relayA, 7, c.sender)}, Hop{Far: leg("b", relayB, ub, 7, c.receiver)}, G0)
			if got := d.EndToEnd.Unestimable == "most receiver packets conflict with or are missing from the sender"; got != c.rewrites {
				t.Errorf("EndToEnd %+v, want rewrites %v", d.EndToEnd, c.rewrites)
			}
		})
	}
}

// When the sender's capture already holds two contents for a slot, the
// relay is not to blame for the receiver's.
func TestDirectionSenderConflictNotRewrite(t *testing.T) {
	a := Packet{At: t0, Seq: 10, Timestamp: 1600, Payload: []byte("A")}
	b := a
	b.At, b.Payload = t0.Add(time.Millisecond), []byte("B")
	for name, rcv := range map[string][]Packet{"both": {a, b}, "first": {a}, "second": {b}} {
		d := Direction(Hop{Near: leg("a", ua, relayA, 7, []Packet{a, b})}, Hop{Far: leg("b", relayB, ub, 7, rcv)}, G0)
		checkUnestimable(t, name, d.EndToEnd, "unestimable: sender capture has sequence number conflicts (1)")
	}
}

// The relay keeps SSRC and sequence numbers but shifts timestamps, as a
// transcoding relay may.
func TestDirectionRelayRewrites(t *testing.T) {
	s := seqRun(1, 1000, t0, 100)
	up := leg("bridge", ua, relayA, 7, s)
	for _, c := range []struct {
		off                    uint32
		lost, extra, conflicts int
	}{
		{80, 3, 0, 97},
		{160, 3, 0, 97},
		{6000000, 100, 97, 0}, // beyond half a cycle
	} {
		t.Run(fmt.Sprintf("offset %d", c.off), func(t *testing.T) {
			rewritten := without(s, 20, 21, 22)
			for i := range rewritten {
				rewritten[i].At = rewritten[i].At.Add(5 * time.Millisecond)
				rewritten[i].Timestamp += c.off
			}
			down := leg("bridge", relayB, ub, 7, rewritten)
			d := Direction(Hop{up, up}, Hop{down, down}, G0)
			checkUnestimable(t, fmt.Sprintf("offset %d: EndToEnd", c.off), d.EndToEnd, "most receiver packets conflict with or are missing from the sender")
			checkUnestimable(t, fmt.Sprintf("offset %d: SenderToRelay", c.off), d.SenderToRelay, "one capture point")
			checkUnestimable(t, fmt.Sprintf("offset %d: RelayToReceiver", c.off), d.RelayToReceiver, "one capture point")

			// Compared directly, as a count it would mislead.
			r := Compare(s, rewritten, G0)
			if r.Lost != c.lost || r.Extra != c.extra || r.Receiver.Conflicts != c.conflicts {
				t.Errorf("offset %d: Compare %+v, want Lost %d, Extra %d, Receiver.Conflicts %d", c.off, r, c.lost, c.extra, c.conflicts)
			}
		})
	}
}

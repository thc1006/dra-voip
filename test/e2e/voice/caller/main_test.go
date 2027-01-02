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

package main

import (
	"context"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"
)

// reply is n packets of a reply, the first at start ms after the answer.
func reply(start, n int) []got {
	packets := make([]got, n)
	for i := range packets {
		packets[i] = got{At: int64(time.Duration(start+20*i) * time.Millisecond), Marker: i == 0,
			SSRC: 1, Seq: uint16(start/20 + i), TS: uint32(8*start + 160*i)}
	}
	return packets
}

// interruption is its three loud packets, the first at start ms after the
// answer, and the quiet one after them.
func interruption(start int, ssrc uint32) []sent {
	packets := make([]sent, 4)
	for i := range packets {
		packets[i] = sent{At: int64(time.Duration(start+20*i) * time.Millisecond), Seq: uint16(start/20 + i), SSRC: ssrc, Loud: i < 3}
	}
	return packets
}

func TestJudge(t *testing.T) {
	short := append(reply(0, 6), reply(320, 30)...) // to 900 ms
	for _, tc := range []struct {
		name string
		c    *caller
		got  []got
		bye  int // ms after the answer
		ok   bool
	}{
		{"two replies", &caller{}, short, 1050, true},
		{"no sound", &caller{}, nil, 8000, false},
		{"one reply", &caller{}, reply(0, 36), 8000, false},
		{"second reply cut short", &caller{}, short[:35], 8000, false},
		{"peer hung up", &caller{rep: report{PeerBye: 1}}, short, 1050, false},
		{"failed write", &caller{rep: report{Unsent: 1}}, short, 1050, false},
		{"long with sound", &caller{length: time.Minute}, append(reply(0, 6), reply(320, 250)...), 5400, true},
		{"long with sound that ends", &caller{length: time.Minute}, short, 1950, false},
		{"long with a gap", &caller{length: time.Minute}, append(short[:36:36], reply(1950, 30)...), 2600, false},
		{"long without its relay", &caller{length: time.Minute, lost: true}, short, 60000, true},
		{"no sound without its relay", &caller{length: time.Minute, lost: true}, nil, 60000, false},
		{"other SSRC", &caller{length: time.Minute, reseed: true, rep: report{Barges: []barge{{Due: 1}, {Due: 3e9}}}}, short, 20000, true},
		{"reply to the other SSRC", &caller{length: time.Minute, reseed: true, rep: report{Barges: []barge{{Due: 1}, {Due: 3e9}}}}, append(short[:36:36], reply(3260, 30)...), 20000, false},
		{"no other SSRC", &caller{length: time.Minute, reseed: true, rep: report{Barges: []barge{{Due: 1}}}}, short, 20000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.c.rep.Sent = interruption(110, 7)
			tc.c.rep.Got, tc.c.rep.Bye = tc.got, int64(time.Duration(tc.bye)*time.Millisecond)
			if err := tc.c.judge(); (err == nil) != tc.ok {
				t.Errorf("judge() = %v, want ok %v", err, tc.ok)
			}
		})
	}
}

func TestSecondReply(t *testing.T) {
	first, second, loud := reply(0, 6), reply(320, 30), interruption(110, 7)
	join := func(parts ...[]got) []got { return slices.Concat(parts...) }
	lateMarker, late, otherSSRC, otherTS := first[0], first[4], second[29], second[29]
	lateMarker.At, late.At = second[0].At-1, second[29].At
	otherSSRC.SSRC++
	otherTS.TS++
	wrapped := join(first, second)
	for i := range wrapped {
		wrapped[i].Seq += 65510 // the second reply has 65526 to 65535 and 0 to 19
		wrapped[i].TS -= 4000   // and wraps too
	}
	wrapped[20], wrapped[21] = wrapped[21], wrapped[20]
	lost, otherSource := slices.Clone(loud), slices.Clone(loud)
	lost[2].Seq++
	otherSource[2].SSRC++
	for _, tc := range []struct {
		name string
		sent []sent
		got  []got
		ok   bool
	}{
		{"whole", loud, join(first, second), true},
		{"wrapped and out of order", loud, wrapped, true},
		{"marker twice", loud, join(first, second[:1], second), true},
		{"marker of the first reply late and twice", loud, join(first, []got{lateMarker}, second), true},
		{"marker of the first reply twice", loud, join(first[:1], first[:1], reply(20, 35)[1:]), false},
		{"packet twice and one lost", loud, join(first, second[:29], second[15:16]), false},
		{"late packet of the first reply and one lost", loud, join(first, second[:29], []got{late}), false},
		{"packet of another SSRC and one lost", loud, join(first, second[:29], []got{otherSSRC}), false},
		{"packet with another timestamp and one lost", loud, join(first, second[:29], []got{otherTS}), false},
		{"reply without an interruption", nil, join(first, second), false},
		{"reply before the interruption", interruption(340, 7), join(first, second), false},
		{"reply after the next interruption", slices.Concat(loud, interruption(200, 7)), join(first, second), false},
		{"short reply and another", loud, join(first, second[:29], reply(900, 30)), false},
		{"interruption cut short", loud[:2], join(first, second), false},
		{"interruption with a gap", lost, join(first, second), false},
		{"interruption from two SSRCs", otherSource, join(first, second), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := caller{rep: report{Sent: tc.sent, Got: tc.got}}
			if err := c.judge(); (err == nil) != tc.ok {
				t.Errorf("judge() = %v, want ok %v", err, tc.ok)
			}
			if heard := c.heardTwo(); heard != tc.ok {
				t.Errorf("heardTwo() = %v, want %v", heard, tc.ok)
			}
		})
	}
}

// TestInterruptAfterTalk has nobody take the interruptions.
func TestInterruptAfterTalk(t *testing.T) {
	c := caller{barging: make(chan time.Time, 1), rng: rand.New(rand.NewPCG(1, 1))}
	for range 2 {
		c.interrupt(0)
	}
	if n := len(c.rep.Barges); n != 1 {
		t.Errorf("%d interruptions kept, want the one that talk could take", n)
	}
}

// TestFailedWrite has talk send from a closed socket.
func TestFailedWrite(t *testing.T) {
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	c := caller{rtp: conn}
	c.talk(ctx, netip.MustParseAddrPort("127.0.0.1:9"))
	if len(c.rep.Sent) != 0 || c.rep.Unsent == 0 {
		t.Errorf("%d packets sent and %d not, want none and some", len(c.rep.Sent), c.rep.Unsent)
	}
}

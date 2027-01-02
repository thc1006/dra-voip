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
	"cmp"
	"context"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/inject"
)

// reply is n packets of a reply, the first at start ms after the answer.
func reply(start, n int) []got {
	packets := make([]got, n)
	for i := range packets {
		packets[i] = got{At: int64(time.Duration(start+20*i) * time.Millisecond), Marker: i == 0,
			Tone: "660", SSRC: 1, Seq: uint16(start/20 + i), TS: uint32(8*start + 160*i)}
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
	even, fallback, noise := slices.Clone(short), slices.Clone(short), slices.Clone(short)
	for i := range even[6:] {
		even[6+i].Tone = "880"
	}
	fallback[2].Tone, noise[35].Tone = "440", "other"
	otherSSRC, repeated := reply(920, 50), reply(920, 50)
	for i := range repeated {
		otherSSRC[i].SSRC++
		at := repeated[i].At
		repeated[i] = short[35]
		repeated[i].At = at
	}
	for _, tc := range []struct {
		name string
		c    *caller
		got  []got
		bye  int // ms after the answer
		ok   bool
	}{
		{"two replies", &caller{}, short, 1050, true},
		{"replies of two tones", &caller{}, even, 1050, true},
		{"the gateway's fallback", &caller{}, fallback, 1050, false},
		{"no tone of the gateway", &caller{}, noise, 1050, false},
		{"a packet from elsewhere", &caller{rep: report{Strangers: 1}}, short, 1050, false},
		{"another answer to the BYE", &caller{rep: report{ByeReply: "481 Call/Transaction Does Not Exist"}}, short, 1050, false},
		{"no sound", &caller{}, nil, 8000, false},
		{"one reply", &caller{}, reply(0, 36), 8000, false},
		{"second reply cut short", &caller{}, short[:35], 8000, false},
		{"peer hung up", &caller{rep: report{PeerBye: 1}}, short, 1050, false},
		{"failed write", &caller{rep: report{Unsent: 1}}, short, 1050, false},
		{"long with sound", &caller{length: time.Minute}, append(reply(0, 6), reply(320, 250)...), 5400, true},
		{"long with sound that ends", &caller{length: time.Minute}, short, 1950, false},
		{"long with a gap", &caller{length: time.Minute}, append(short[:36:36], reply(1950, 30)...), 2600, false},
		{"long with another SSRC in a gap", &caller{length: time.Minute}, slices.Concat(short, otherSSRC), 1950, false},
		{"long with one packet again and again in a gap", &caller{length: time.Minute}, slices.Concat(short, repeated), 1950, false},
		{"long without its relay", &caller{length: time.Minute, lost: true}, short, 60000, true},
		{"no sound without its relay", &caller{length: time.Minute, lost: true}, nil, 60000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.c.rep.Sent, tc.c.rep.ByeReply = interruption(110, 7), cmp.Or(tc.c.rep.ByeReply, "200 OK")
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
		{"marker after the next packet", loud, join(first, second[1:2], second[:1], second[2:]), true},
		{"marker twice", loud, join(first, second[:1], second), true},
		{"marker of the first reply late and twice", loud, join(first, []got{lateMarker}, second), true},
		{"marker of the first reply lost", loud, join(first[1:], second), true},
		{"marker of the first reply late", loud, join(first[1:], []got{lateMarker}, second), true},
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
			c := caller{rep: report{Sent: tc.sent, Got: tc.got, ByeReply: "200 OK"}}
			if err := c.judge(); (err == nil) != tc.ok {
				t.Errorf("judge() = %v, want ok %v", err, tc.ok)
			}
			if heard := c.heardTwo(); heard != tc.ok {
				t.Errorf("heardTwo() = %v, want %v", heard, tc.ok)
			}
		})
	}
}

func TestOtherSSRC(t *testing.T) {
	short := append(reply(0, 6), reply(320, 30)...)
	for _, tc := range []struct {
		name   string
		length time.Duration
		due    int64
		sent   []sent // from the second interruption on
		got    []got
		bye    int64
		ok     bool
	}{
		{"silence after it", time.Minute, 3e9, interruption(3000, 8), short, 4040e6, true},
		{"hung up too early after it", time.Minute, 3e9, interruption(3000, 8), short, 4040e6 - 1, false},
		{"sent late, after the last packet", time.Minute, 890e6, interruption(910, 8), short, 20e9, true},
		{"reply to it", time.Minute, 3e9, interruption(3000, 8), append(short[:36:36], reply(3260, 30)...), 20e9, false},
		{"not sent", time.Minute, 3e9, nil, short, 20e9, false},
		{"not sent in a call without a length", 0, 3e9, nil, short, 20e9, false},
		{"cut short", time.Minute, 3e9, interruption(3000, 8)[:2], short, 20e9, false},
		{"from the same SSRC", time.Minute, 3e9, interruption(3000, 7), short, 20e9, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := caller{length: tc.length, reseed: true, rep: report{Barges: []barge{{Due: 110e6}, {Due: tc.due}},
				Sent: append(interruption(110, 7), tc.sent...), Got: tc.got, Bye: tc.bye, ByeReply: "200 OK"}}
			if err := c.judge(); (err == nil) != tc.ok {
				t.Errorf("judge() = %v, want ok %v", err, tc.ok)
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

// TestTalkOtherSSRC interrupts twice and reads the packets that talk sends.
func TestTalkOtherSSRC(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	c := caller{rtp: conn, reseed: true, barging: make(chan time.Time, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	var talk sync.WaitGroup
	talk.Go(func() { c.talk(ctx, conn.LocalAddr().(*net.UDPAddr).AddrPort()) })
	if err := conn.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		c.barging <- time.Now()
		for range 8 {
			if _, err := conn.Read(make([]byte, 2048)); err != nil {
				t.Error(err)
			}
		}
	}
	cancel()
	talk.Wait()
	loud := c.rep.interruptions()
	if len(loud) != 2 || len(loud[0]) != 3 || len(loud[1]) != 3 || loud[1][0].SSRC == loud[0][0].SSRC {
		t.Errorf("interruptions %+v, want two of three packets from two SSRCs", loud)
	}
}

func TestArrived(t *testing.T) {
	gateway, relay := netip.MustParseAddrPort("192.0.2.22:4000"), netip.MustParseAddrPort("192.0.2.11:20000")
	first, second := interruption(110, 7), interruption(910, 8)
	to := func(dst netip.AddrPort, packets ...sent) (udps []capture.UDP) {
		for _, p := range packets {
			udps = append(udps, capture.UDP{Dst: dst, Payload: inject.Packet(false, p.Seq, 0, p.SSRC, make([]byte, inject.Samples))})
		}
		return udps
	}
	other := interruption(910, 7)
	for _, tc := range []struct {
		name string
		sent []sent
		udps []capture.UDP
		ok   bool
	}{
		{"all", slices.Concat(first, second), to(gateway, slices.Concat(first, second)...), true},
		{"only its loud packets", slices.Concat(first, second), to(gateway, second[:3]...), true},
		{"one packet lost", slices.Concat(first, second), to(gateway, second[0], second[2], second[3]), false},
		{"only to the relay", slices.Concat(first, second), to(relay, slices.Concat(first, second)...), false},
		{"with another SSRC", slices.Concat(first, second), to(gateway, slices.Concat(first, other)...), false},
		{"an empty capture", slices.Concat(first, second), nil, false},
		{"no second interruption", first, to(gateway, first...), false},
	} {
		if err := (&report{Sent: tc.sent}).arrived(tc.udps, gateway); (err == nil) != tc.ok {
			t.Errorf("%s: arrived() = %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}

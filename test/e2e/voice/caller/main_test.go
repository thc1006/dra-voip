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
	"testing"
	"time"
)

// reply is n packets of a reply, the first at start ms after the answer.
func reply(start, n int) []got {
	packets := make([]got, n)
	for i := range packets {
		packets[i] = got{At: int64(time.Duration(start+20*i) * time.Millisecond), Marker: i == 0}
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
			tc.c.rep.Got, tc.c.rep.Bye = tc.got, int64(time.Duration(tc.bye)*time.Millisecond)
			if err := tc.c.judge(); (err == nil) != tc.ok {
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

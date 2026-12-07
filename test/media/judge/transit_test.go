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

package judge_test

import (
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

var (
	aRTP, bRTP     = ap("10.77.10.21:4000"), ap("10.77.10.22:4000")
	relayA, relayB = ap("10.77.10.11:20144"), ap("10.77.10.11:20170")
)

// leg returns n packets from src to dst of ssrc, sequence numbers from
// seq, timestamps 160 apart from 1000, the k-th captured 20k ms after start
// plus delay(k).
func leg(src, dst string, ssrc uint32, seq uint16, n int, start time.Duration, delay func(int) time.Duration) rtp.Leg {
	l := rtp.Leg{Key: rtp.Key{CapturePoint: "bridge", Src: ap(src), Dst: ap(dst), SSRC: ssrc}}
	for k := range n {
		l.Packets = append(l.Packets, rtp.Packet{At: t0.Add(start + time.Duration(k)*20*time.Millisecond + delay(k)),
			Seq: seq + uint16(k), Timestamp: 1000 + 160*uint32(k)})
	}
	return l
}

func none(int) time.Duration { return 0 }

func TestDirKey(t *testing.T) {
	if got := judge.DirKey("ua-a", "relay-1", "ua-b"); got != "ua-a/relay-1/ua-b" {
		t.Errorf("key %q, want ua-a/relay-1/ua-b", got)
	}
}

func TestTransitPairs(t *testing.T) {
	sent := leg("10.77.10.21:4000", "10.77.10.11:20144", 7, 100, 4, 0, none)
	delays := []time.Duration{1000000, 3000000, 2000000, 1000000}
	recv := leg("10.77.10.11:20170", "10.77.10.22:4000", 7, 100, 4, 0, func(k int) time.Duration { return delays[k] })
	got := judge.DirTransit("ua-a/relay-1/ua-b", []rtp.Leg{recv, sent}, "bridge", relayA, "bridge", bRTP)
	if !slices.Equal(got.Times, delays) || got.Max != 3*time.Millisecond {
		t.Errorf("times %v max %v, want %v max 3ms", got.Times, got.Max, delays)
	}
	if got.Key != "ua-a/relay-1/ua-b" || got.SentOnly != 0 || got.ReceivedOnly != 0 {
		t.Errorf("transit %+v, want key ua-a/relay-1/ua-b and every packet paired", got)
	}
}

// A packet lost on the way pairs with nothing, nor does one of another
// SSRC with its sequence number and timestamp.
func TestTransitUnpaired(t *testing.T) {
	sent := leg("10.77.10.21:4000", "10.77.10.11:20144", 7, 100, 4, 0, none)
	recv := leg("10.77.10.11:20170", "10.77.10.22:4000", 7, 100, 3, 0, none)
	other := leg("10.77.10.30:4000", "10.77.10.22:4000", 9, 103, 1, 0, none)
	other.Packets[0].Timestamp = sent.Packets[3].Timestamp
	got := judge.DirTransit("k", []rtp.Leg{sent, recv, other}, "bridge", relayA, "bridge", bRTP)
	if len(got.Times) != 3 || got.SentOnly != 1 || got.ReceivedOnly != 1 {
		t.Errorf("transit %+v, want 3 paired, one sent only, one received only", got)
	}
	early := leg("10.77.10.11:20170", "10.77.10.22:4000", 7, 100, 3, -2*time.Millisecond, none)
	if got := judge.DirTransit("k", []rtp.Leg{sent, early}, "bridge", relayA, "bridge", bRTP); got.Max != -2*time.Millisecond {
		t.Errorf("max %v of packets captured 2ms early, want -2ms", got.Max)
	}
	if got := judge.DirTransit("k", []rtp.Leg{recv}, "bridge", relayA, "bridge", bRTP); got.Times != nil || got.Max != 0 || got.ReceivedOnly != 3 {
		t.Errorf("without the sender: %+v, want no times, max 0 and 3 received only", got)
	}
}

// The other direction takes longer; neither direction's bound takes the
// other's packets.
func TestTransitReverseLarger(t *testing.T) {
	legs := []rtp.Leg{
		leg("10.77.10.21:4000", "10.77.10.11:20144", 7, 100, 3, 0, none),
		leg("10.77.10.11:20170", "10.77.10.22:4000", 7, 100, 3, 2*time.Millisecond, none),
		leg("10.77.10.22:4000", "10.77.10.11:20170", 7, 100, 3, 0, none),
		leg("10.77.10.11:20144", "10.77.10.21:4000", 7, 100, 3, 15*time.Millisecond, none),
	}
	if ab := judge.DirTransit("ab", legs, "bridge", relayA, "bridge", bRTP); ab.Max != 2*time.Millisecond || len(ab.Times) != 3 {
		t.Errorf("a to b: %+v, want 3 packets, max 2ms", ab)
	}
	if ba := judge.DirTransit("ba", legs, "bridge", relayB, "bridge", aRTP); ba.Max != 15*time.Millisecond || len(ba.Times) != 3 {
		t.Errorf("b to a: %+v, want 3 packets, max 15ms", ba)
	}
}

// A copy counts from its first capture.
func TestTransitDuplicate(t *testing.T) {
	sent := leg("10.77.10.21:4000", "10.77.10.11:20144", 7, 100, 2, 0, none)
	recv := leg("10.77.10.11:20170", "10.77.10.22:4000", 7, 100, 2, time.Millisecond, none)
	recv.Packets = append(recv.Packets, recv.Packets[1])
	recv.Packets[2].At = recv.Packets[2].At.Add(50 * time.Millisecond)
	sent.Packets = append(sent.Packets, sent.Packets[0])
	sent.Packets[2].At = sent.Packets[2].At.Add(30 * time.Millisecond)
	got := judge.DirTransit("k", []rtp.Leg{sent, recv}, "bridge", relayA, "bridge", bRTP)
	if want := []time.Duration{time.Millisecond, time.Millisecond}; !slices.Equal(got.Times, want) || got.SentOnly != 0 || got.ReceivedOnly != 0 {
		t.Errorf("transit %+v, want %v", got, want)
	}
}

// After the sequence numbers wrap, the timestamp tells the packets apart.
func TestTransitWrap(t *testing.T) {
	sent := leg("10.77.10.21:4000", "10.77.10.11:20144", 7, 100, 1, 0, none)
	again := sent.Packets[0]
	again.At, again.Timestamp = again.At.Add(1310720*time.Millisecond), again.Timestamp+65536*160
	sent.Packets = append(sent.Packets, again)
	recv := sent
	recv.Key.Src, recv.Key.Dst = relayB, bRTP
	recv.Packets = []rtp.Packet{sent.Packets[0], again}
	recv.Packets[0].At = recv.Packets[0].At.Add(time.Millisecond)
	recv.Packets[1].At = recv.Packets[1].At.Add(4 * time.Millisecond)
	got := judge.DirTransit("k", []rtp.Leg{sent, recv}, "bridge", relayA, "bridge", bRTP)
	if want := []time.Duration{time.Millisecond, 4 * time.Millisecond}; !slices.Equal(got.Times, want) {
		t.Errorf("times %v, want %v", got.Times, want)
	}
}

// G0b sees the leg to B at the worker's tap and later at B's: the transit
// is to B's. A copy captured earlier counts even if its leg comes later.
func TestTransitCapturePoints(t *testing.T) {
	sent := leg("10.77.10.21:4000", "10.77.10.11:20144", 7, 100, 3, 0, none)
	sent.Key.CapturePoint = "ua-a"
	worker := leg("10.77.10.11:20170", "10.77.10.22:4000", 7, 100, 3, time.Millisecond, none)
	worker.Key.CapturePoint = "worker"
	tapB := leg("10.77.10.11:20170", "10.77.10.22:4000", 7, 100, 3, 5*time.Millisecond, none)
	tapB.Key.CapturePoint = "ua-b"
	early := leg("10.77.10.11:20170", "10.77.10.22:4000", 7, 100, 1, 4*time.Millisecond, none)
	early.Key.CapturePoint = "ua-b"
	got := judge.DirTransit("k", []rtp.Leg{sent, worker, tapB, early}, "ua-a", relayA, "ua-b", bRTP)
	if want := []time.Duration{4 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond}; !slices.Equal(got.Times, want) {
		t.Errorf("times %v, want %v", got.Times, want)
	}
}

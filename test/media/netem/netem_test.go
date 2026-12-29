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

package netem

import (
	"encoding/binary"
	"math"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/lab"
)

var (
	probeSrc = netip.MustParseAddr("10.77.0.11")
	probeDst = netip.MustParseAddrPort("10.77.0.22:4000")
)

// rtpTo is an RTP datagram from probeSrc's port 40000 to dst with seq,
// at t.
func rtpTo(dst netip.AddrPort, seq uint16, t time.Time) capture.UDP {
	b := make([]byte, 172)
	b[0], b[1] = 0x80, 0
	binary.BigEndian.PutUint16(b[2:], seq)
	return capture.UDP{At: t, Src: netip.AddrPortFrom(probeSrc, 40000), Dst: dst, Payload: b}
}

func TestDelays(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	other := netip.MustParseAddrPort("10.77.0.22:4002")
	send := []capture.UDP{rtpTo(probeDst, 1, t0), rtpTo(probeDst, 2, t0.Add(20*time.Millisecond)), rtpTo(other, 1, t0),
		{At: t0, Src: netip.AddrPortFrom(probeSrc, 40000), Dst: probeDst, Payload: []byte("not rtp")}}
	// Seq 1 comes again, with another timestamp and with another SSRC.
	wrapped, stream := rtpTo(probeDst, 1, t0.Add(time.Second)), rtpTo(probeDst, 1, t0.Add(2*time.Second))
	wrapped.Payload[7], stream.Payload[11] = 1, 1
	send = append(send, wrapped, stream)
	// The receiving tap has them out of order, misses seq 1 to other and
	// sees seq 3, which the sending tap did not.
	recv := []capture.UDP{rtpTo(probeDst, 2, t0.Add(30*time.Millisecond)), rtpTo(probeDst, 1, t0.Add(250*time.Millisecond)),
		rtpTo(probeDst, 3, t0.Add(260*time.Millisecond))}
	wrapped.At, stream.At = wrapped.At.Add(40*time.Millisecond), stream.At.Add(50*time.Millisecond)
	recv = append(recv, wrapped, stream)
	if got := Delays(send, recv, probeSrc, probeDst); !slices.Equal(got, []float64{10, 250, 40, 50}) {
		t.Errorf("delays %v, want [10 250 40 50]", got)
	}
	if got := Delays(send, recv, probeSrc, other); len(got) != 0 {
		t.Errorf("delays to %v: %v, want none", other, got)
	}
}

func TestJudge(t *testing.T) {
	// 250 delays spread evenly over netem's 10 to 290 ms.
	even := make([]float64, 250)
	for i := range even {
		even[i] = 10 + 280*(float64(i)+0.5)/250
	}
	with := func(i int, v float64) []float64 { d := slices.Clone(even); d[i] = v; return d }
	same := slices.Repeat([]float64{150}, 250)
	for _, tc := range []struct {
		name    string
		sent    int
		ds      []float64
		control bool
		why     string
	}{
		{"uniform", 250, even, false, ""},
		{"edges", 250, with(0, 10.0), false, ""},
		{"slack", 250, with(249, 290.9), false, ""},
		{"lost", 251, even, false, "250 of 251 datagrams seen on both taps"},
		{"under", 250, with(0, 9.9), false, "a delay of 9.9 ms, under 10 ms"},
		{"over", 250, with(249, 291.2), false, ""},
		{"three over", 250, slices.Concat(even[:247], []float64{291.1, 291.2, 291.3}), false, "3 delays over 291 ms, the largest 291.3 ms"},
		{"no jitter", 250, same, false, "delays 0.500 from uniform in 10 to 290 ms, over 0.123"},
		{"control", 250, slices.Repeat([]float64{0.05}, 250), true, ""},
		{"control delayed", 250, append(slices.Repeat([]float64{0.05}, 249), 1.5), true, "a delay of 1.5 ms, over 1 ms"},
		{"nothing", 0, nil, false, "0 of 0 datagrams seen on both taps"},
	} {
		s, why := Judge(lab.DefaultNetem, probeDst, tc.sent, tc.ds, tc.control)
		got := strings.Join(why, "; ")
		if tc.why == "" && got != "" || tc.why != "" && !strings.Contains(got, tc.why) {
			t.Errorf("%s: why %q, want %q", tc.name, got, tc.why)
		}
		if tc.sent > 0 && (s.Seen != len(tc.ds) || s.Sent != tc.sent || s.Dst != probeDst.String()) {
			t.Errorf("%s: stream %+v", tc.name, s)
		}
	}
}

// Delays spread evenly over the lower or the upper 1-a of netem's range
// are a+(1-a)/2n from its uniform delay, just within the bound for a of
// 0.12 and just past it for 0.123.
func TestJudgeKS(t *testing.T) {
	const n = 250
	for _, tc := range []struct {
		a     float64
		upper bool
		holds bool
	}{{0.12, false, true}, {0.123, false, false}, {0.12, true, true}, {0.123, true, false}} {
		ds := make([]float64, n)
		for i := range ds {
			u := (1 - tc.a) * (float64(i) + 0.5) / n
			if tc.upper {
				u += tc.a
			}
			ds[i] = 10 + 280*u
		}
		s, why := Judge(lab.DefaultNetem, probeDst, n, ds, false)
		d, bound := tc.a+(1-tc.a)/(2*n), 1.95/math.Sqrt(n)
		if math.Abs(s.KSD-d) > 1e-9 || math.Abs(s.KSMax-bound) > 1e-9 || (len(why) == 0) != tc.holds {
			t.Errorf("a %g, upper %v: distance %.6f of %.6f, why %q; want %.6f of %.6f, holds %v", tc.a, tc.upper, s.KSD, s.KSMax, why, d, bound, tc.holds)
		}
	}
}

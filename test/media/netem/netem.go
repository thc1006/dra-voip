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

// Package netem checks the delays G0b's netem jitter gave the probe
// streams of a calibration.
package netem

import (
	"fmt"
	"math"
	"net/netip"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

// What a calibration holds each tap to: no delay under netem's range
// and at most netemLate over it by more than netemSlack of bridge
// forwarding and timer latency; none over controlMax for what netem must
// not delay; and a Kolmogorov distance from netem's uniform delay of at
// most ksC/√n, alpha 0.001.
const (
	netemSlack = time.Millisecond
	controlMax = time.Millisecond
	ksC        = 1.95
	// netem released 4 of 12778 datagrams over 1 ms late on the lab
	// (150 ms, no jitter): 3 in 250 has a chance of about 8e-5.
	netemLate = 2
)

// Stream is what a calibration saw of one probe stream to Dst.
// KSD is the Kolmogorov distance of its delays from netem's uniform
// delay and KSMax its bound; the control stream has neither.
type Stream struct {
	Dst   string  `json:"dst"`
	Sent  int     `json:"sent"`
	Seen  int     `json:"seen"`
	MinMs float64 `json:"minMs"`
	P50Ms float64 `json:"p50Ms"`
	MaxMs float64 `json:"maxMs"`
	KSD   float64 `json:"ksD,omitempty"`
	KSMax float64 `json:"ksMax,omitempty"`
}

// Delays returns the delay of each RTP datagram from src to dst
// between the sending tap and the receiving one, matched by SSRC, sequence
// number and timestamp, in ms; a datagram the receiving tap missed has none.
func Delays(send, recv []capture.UDP, src netip.Addr, dst netip.AddrPort) []float64 {
	// The timestamp separates sequence numbers that wrapped.
	type packetID struct {
		ssrc uint32
		seq  uint16
		ts   uint32
	}
	at := map[packetID]time.Time{}
	var ds []float64
	for i, us := range [][]capture.UDP{send, recv} {
		for _, u := range us {
			h, _, err := rtp.Parse(u.Payload)
			if err != nil || u.Src.Addr() != src || u.Dst != dst {
				continue
			}
			id := packetID{h.SSRC, h.Seq, h.Timestamp}
			if t, ok := at[id]; ok && i == 1 {
				ds = append(ds, msOf(u.At.Sub(t)))
				delete(at, id)
			} else if i == 0 {
				at[id] = u.At
			}
		}
	}
	return ds
}

func msOf(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// Judge sums up the delays ds of the sent datagrams to dst, and
// says why they do not hold: a datagram not seen on both taps, and for a
// probe a delay outside the range of netem nm or a distance from its
// uniform delay over the bound; for the control, a delay over controlMax.
func Judge(nm lab.Netem, dst netip.AddrPort, sent int, ds []float64, control bool) (Stream, []string) {
	s := Stream{Dst: dst.String(), Sent: sent, Seen: len(ds)}
	var why []string
	if sent == 0 || len(ds) < sent {
		why = append(why, fmt.Sprintf("%s: %d of %d datagrams seen on both taps", dst, len(ds), sent))
	}
	if len(ds) == 0 {
		return s, why
	}
	xs := slices.Sorted(slices.Values(ds))
	s.MinMs, s.P50Ms, s.MaxMs = xs[0], xs[len(xs)/2], xs[len(xs)-1]
	if control {
		if s.MaxMs > msOf(controlMax) {
			why = append(why, fmt.Sprintf("%s: a delay of %g ms, over %g ms", dst, s.MaxMs, msOf(controlMax)))
		}
		return s, why
	}
	lo, hi := float64(nm.DelayMs-nm.JitterMs), msOf(nm.Hold())
	if s.MinMs < lo {
		why = append(why, fmt.Sprintf("%s: a delay of %g ms, under %g ms", dst, s.MinMs, lo))
	}
	late := 0
	for _, x := range xs {
		if x > hi+msOf(netemSlack) {
			late++
		}
	}
	if late > netemLate {
		why = append(why, fmt.Sprintf("%s: %d delays over %g ms, the largest %g ms", dst, late, hi+msOf(netemSlack), s.MaxMs))
	}
	// Without jitter the range is the whole check.
	if hi == lo {
		return s, why
	}
	n := float64(len(xs))
	for i, x := range xs {
		f := min(max((x-lo)/(hi-lo), 0), 1)
		s.KSD = max(s.KSD, float64(i+1)/n-f, f-float64(i)/n)
	}
	if s.KSMax = ksC / math.Sqrt(n); s.KSD > s.KSMax {
		why = append(why, fmt.Sprintf("%s: delays %.3f from uniform in %g to %g ms, over %.3f", dst, s.KSD, lo, hi, s.KSMax))
	}
	return s, why
}

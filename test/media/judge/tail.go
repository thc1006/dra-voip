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

package judge

import (
	"fmt"

	"github.com/thc1006/dra-voip/test/media/anchors"
)

const (
	msNs    = 1_000_000
	frameNs = 125_000 // one frame at 8 kHz
	earlyNs = msNs    // a callback may run up to 1 ms before its schedule
	// callbackFrames is what the bridge hands the recorder per 20 ms tick.
	callbackFrames = 160
)

// Media is the pjmedia timing, in ms, that tail bounds are built from.
type Media struct {
	JBMaxMs, WSOLADelayMs, FrameMs, PLCMaxMs, BridgePtimeMs int
}

// Clocks says how a recording's clock relates to the main time line. In
// G0a both are one kernel's; in G0b the recording runs on the UA VM's
// clock, within EpsilonRel ns of the host's.
type Clocks struct {
	VM         bool
	EpsilonRel int64
}

func (c Clocks) epsilon() int64 {
	if c.VM {
		return c.EpsilonRel
	}
	return 0
}

// LastPacket is a direction's last RTP before an injection: its arrival
// at the receiving capture point, ns on the main time line, and the frame
// of its first sample in the recording. Lo and Hi bound that frame and are
// equal unless it is bracketed. Placed is false if it is neither placed
// nor bracketed.
type LastPacket struct {
	Arrival int64
	Placed  bool
	Lo, Hi  int64
}

// framesUp converts ns to frames, rounding up.
func framesUp(ns int64) int64 {
	if ns <= 0 {
		return ns / frameNs
	}
	return (ns + frameNs - 1) / frameNs
}

// MeasuredTail returns the first frame of the negative window when p's
// jitter buffer delay was measured: p's frame, the later end if bracketed,
// plus eMax less p's arrival, the transit bound dDir, the PLC's longest
// fill, a bridge period and the 1 ms a callback may run early. eMax and
// the arrival are on one time line, so the offset of the recording's clock
// cancels; on a VM's clock it may drift by twice epsilon in between.
func MeasuredTail(p LastPacket, eMax, dDir int64, m Media, c Clocks) int64 {
	ns := eMax - p.Arrival + dDir + int64(m.PLCMaxMs+m.BridgePtimeMs)*msNs + earlyNs + 2*c.epsilon()
	return p.Hi + framesUp(ns)
}

// Tail is where a direction's negative window starts.
type Tail struct {
	Frame int64
	// Derived is set when the jitter buffer delay was not measured. Anchor
	// then bounds the deadline and Lag is its lag in callbacks.
	Derived bool
	Anchor  anchors.Bound
	Lag     int64
}

// DerivedTail returns the negative window's first frame from the derived
// jitter buffer delay. The deadline eMax + dDir goes into the recording by
// the first anchor written after it, plus the 160 frames of its callback;
// then come the frames of the jitter buffer's most, WSOLA's delay and a
// frame, the PLC's fill, a bridge period and 1 ms, and the anchor's lag in
// callbacks, which covers callbacks run late to catch up. Only the
// deadline is ordered against the polls, so only it takes epsilon. Callers
// check r.Void first.
func DerivedTail(r anchors.Result, eMax, dDir, frameCount int64, m Media, c Clocks) Tail {
	_, hi := anchors.EventBounds(r, eMax+dDir, eMax+dDir, c.epsilon(), frameCount)
	t := Tail{Derived: true, Anchor: hi}
	if hi.Anchor != nil {
		t.Lag = anchors.Lag(r, *hi.Anchor)
	}
	ms := int64(m.JBMaxMs+m.WSOLADelayMs+m.FrameMs+m.PLCMaxMs+m.BridgePtimeMs) * msNs
	t.Frame = hi.Frames + framesUp(ms+earlyNs) + t.Lag*callbackFrames
	return t
}

// NegativeStart returns the measured tail of p, or the derived one when p
// is not placed or its bracket is wider than bracketTol ns.
func NegativeStart(r anchors.Result, p LastPacket, eMax, dDir, frameCount, bracketTol int64, m Media, c Clocks) Tail {
	if !p.Placed || (p.Hi-p.Lo)*frameNs > bracketTol {
		return DerivedTail(r, eMax, dDir, frameCount, m, c)
	}
	return Tail{Frame: MeasuredTail(p, eMax, dDir, m, c)}
}

// Delay bounds a measured jitter buffer delay, in frames, against the
// derived one: the jitter buffer's most, WSOLA's delay and a frame.
type Delay struct {
	Least, Most int64
	// Derived is the derived delay, in frames.
	Derived int64
	// Exceeds is set when even Least is over the derived delay: the
	// derivation, or its assumption on the receiving host, does not hold.
	Exceeds bool
	// Maybe is set when Most is over it. It is only recorded.
	Maybe bool
}

// CheckDelay bounds the delay of p, a placed packet, by the anchors around
// its arrival. Least is p's earlier frame less the first anchor written
// after the arrival, plus 160, and less that anchor's lag in callbacks: the
// anchor holds no fewer frames than the recorder had taken in, and the lag
// takes out callbacks run late to catch up. Most is p's later frame less
// the frames at the last anchor read before the arrival, which holds no
// more. With no anchor after the arrival, Least is taken against the
// frame count and never exceeds. Callers check r.Void first.
func CheckDelay(r anchors.Result, p LastPacket, frameCount int64, m Media, c Clocks) Delay {
	lo, hi := anchors.EventBounds(r, p.Arrival, p.Arrival, c.epsilon(), frameCount)
	var lag int64
	if hi.Anchor != nil {
		lag = anchors.Lag(r, *hi.Anchor)
	}
	derived := framesUp(int64(m.JBMaxMs+m.WSOLADelayMs+m.FrameMs) * msNs)
	d := Delay{Least: p.Lo - hi.Frames - lag*callbackFrames, Most: p.Hi - lo.Frames, Derived: derived}
	d.Exceeds, d.Maybe = d.Least > derived, d.Most > derived
	return d
}

// Void returns why the timing of a direction is void: its tail is derived
// while d, the measured delay of its packet seq, exceeded the derived one.
func (t Tail) Void(d Delay, seq uint16) []string {
	if t.Derived && d.Exceeds {
		return []string{DerivationTailBoundExceeded.Reason(fmt.Sprintf("a jitter buffer delay of at least %d frames (%g ms) for packet %d, over the derived %d (%g ms)",
			d.Least, float64(d.Least*frameNs)/msNs, seq, d.Derived, float64(d.Derived*frameNs)/msNs))}
	}
	return nil
}

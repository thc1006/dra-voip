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

const (
	msNs    = 1_000_000
	frameNs = 125_000 // one frame at 8 kHz
	earlyNs = msNs    // a callback may run up to 1 ms before its schedule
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
// equal unless it is bracketed.
type LastPacket struct {
	Arrival int64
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

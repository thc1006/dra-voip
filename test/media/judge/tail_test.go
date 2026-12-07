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
	"testing"

	"github.com/thc1006/dra-voip/test/media/judge"
)

// media is the pjmedia timing of the G0 pjsua image.
var media = judge.Media{JBMaxMs: 500, WSOLADelayMs: 5, FrameMs: 10, PLCMaxMs: 240, BridgePtimeMs: 20}

// frames8k converts ms to frames at 8 kHz.
func frames8k(ms int64) int64 { return ms * 8 }

// TestTailMeasured adds eMax less the arrival, the transit bound, the
// PLC's fill, a bridge period and 1 ms to the packet's frame.
func TestTailMeasured(t *testing.T) {
	p := judge.LastPacket{Arrival: 4000 * ms, Lo: 30000, Hi: 30000}
	got := judge.MeasuredTail(p, 4100*ms, 20*ms, media, judge.Clocks{})
	terms := int64(100 + 20 + media.PLCMaxMs + media.BridgePtimeMs + 1)
	if want := 30000 + frames8k(terms); got != want {
		t.Errorf("tail %d, want %d", got, want)
	}
}

// TestTailRoundsUp rounds a part of a frame up, so the window never starts
// before the legal sound may end.
func TestTailRoundsUp(t *testing.T) {
	p := judge.LastPacket{Arrival: 4000*ms - 1, Lo: 30000, Hi: 30000}
	got := judge.MeasuredTail(p, 4100*ms, 20*ms, media, judge.Clocks{})
	terms := int64(100 + 20 + media.PLCMaxMs + media.BridgePtimeMs + 1)
	if want := 30000 + frames8k(terms) + 1; got != want {
		t.Errorf("tail %d, want %d", got, want)
	}
}

// TestTailBracketUsesHi takes the later end of a bracketed packet.
func TestTailBracketUsesHi(t *testing.T) {
	p := judge.LastPacket{Arrival: 4000 * ms, Lo: 29000, Hi: 30000}
	exact := p
	exact.Lo = exact.Hi
	got := judge.MeasuredTail(p, 4100*ms, 20*ms, media, judge.Clocks{})
	if want := judge.MeasuredTail(exact, 4100*ms, 20*ms, media, judge.Clocks{}); got != want {
		t.Errorf("bracketed tail %d, want %d from the bracket's later end", got, want)
	}
}

// TestTailG0aNoEps adds twice epsilon only where the recording runs on a
// VM's clock: G0a records and captures on one kernel.
func TestTailG0aNoEps(t *testing.T) {
	p := judge.LastPacket{Arrival: 4000 * ms, Lo: 30000, Hi: 30000}
	g0a := judge.MeasuredTail(p, 4100*ms, 20*ms, media, judge.Clocks{EpsilonRel: 3 * ms})
	if want := judge.MeasuredTail(p, 4100*ms, 20*ms, media, judge.Clocks{}); g0a != want {
		t.Errorf("G0a tail %d, want %d with no epsilon", g0a, want)
	}
	g0b := judge.MeasuredTail(p, 4100*ms, 20*ms, media, judge.Clocks{VM: true, EpsilonRel: 3 * ms})
	if want := g0a + frames8k(2*3); g0b != want {
		t.Errorf("G0b tail %d, want %d with twice epsilon", g0b, want)
	}
}

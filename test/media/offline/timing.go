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

package offline

import (
	"fmt"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// timing judges the timing of direction d, heard as h, of a run of a
// condition item (8.1, 11.1): w0 less the causal bound of the frames
// placed by content must lie in b's w0CausalMs, and T1's first real
// sample goes to m. jb, T2's jitter buffer delay of this direction, if
// set, must pass. A part that cannot be measured voids it, with why.
func timing(d judge.Direction, h heard, p oracle.Params, b oracle.Batch, m *analysis.Direction, jb *runjson.JBDelay) judge.Judgment {
	j := judge.Judgment{Direction: d, Kind: judge.Timing, Result: judge.Holds, Evidence: append(h.evidence(d), d.To+"-log")}
	void := func(why string) judge.Judgment {
		j.Result, j.Reasons = judge.Void, []string{why}
		return j
	}
	if h.w0.IsZero() {
		return void(judge.ObservationW0Log.Reason("no w0 in " + d.To + "/out/pjsua.log"))
	}
	if why := playoutOrder(h); why != nil {
		return void(why[0])
	}
	_, _, placed, err := place(h, p)
	if err != nil {
		return void(judge.ObservationInput.Reason(err.Error()))
	}
	c, ok := align.CausalBound(h.recv, placed, h.w0)
	if !ok {
		return void(judge.ObservationInput.Reason("no frame placed by content, so no causal bound"))
	}
	m.W0MinusBoundMs = calib.Ms(c.W0MinusBound)
	if lo, hi := ms(b.W0CausalMs.Lo), ms(b.W0CausalMs.Hi); !c.Within(lo, hi) {
		return void(judge.ToleranceW0Causal.Reason(fmt.Sprintf("w0 less the causal bound is %v, outside %v to %v", c.W0MinusBound, lo, hi)))
	}
	if f, ok := judge.FirstSample(h.recv, placed, h.w0, c); ok {
		m.FirstSample = &analysis.FirstSample{Pos: f.Pos, RMs: calib.Ms(f.R), XMs: calib.Ms(f.X)}
	}
	if jb == nil {
		return j
	}
	switch jb.Outcome {
	case "pass":
	case "fail":
		j.Result, j.Reasons = judge.Fail, []string{judge.Content(judge.Timing).Reason("T2's jitter buffer delay: " + jb.Reason)}
		j.EvidenceFrom, j.EvidenceTo = *jb.Arrival, *jb.Empty
	default:
		return void(judge.ObservationInput.Reason(fmt.Sprintf("T2's jitter buffer delay is %s: %s", jb.Outcome, jb.Reason)))
	}
	return j
}

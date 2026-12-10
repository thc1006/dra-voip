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
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/grid"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/pjlog"
)

// measure returns what h, a direction's recording, shows for calibration:
// its length less the disconnect; its anchor gaps, over the whole call if
// clean, or over the range the anchors check if the injection at inj cut
// it; then, with its packets placed, the bracket width, w0 less its
// causal bound, the least jitter buffer delays and, in a clean call, the
// tone levels of the PASS window from connect to bye, or after a cut
// those from E_max to half a second before bye. peer indexes the
// sender's tone. It also returns the packets of a clean call not held
// sample for sample.
func measure(h heard, p oracle.Params, b oracle.Batch, clean bool, inj *judge.Interval, connect, bye time.Time, peer int) (calib.Direction, []int) {
	var m calib.Direction
	if h.length.Void == "" {
		m.LengthMinusDisconnectMs = new(calib.Ms(h.length.MinusDisconnect))
	}
	n := int64(len(h.wav))
	if h.r.Void != "" || n == 0 {
		return m, nil
	}
	switch {
	case clean:
		m.AnchorGapMaxMs = calib.Ms(calib.AnchorGapMax(h.r, h.reads, nil))
	case inj != nil:
		span := anchors.Span{Lower: inj.From.UnixNano(), Upper: inj.To.Add(ms(b.Derivation.TotalMs)).UnixNano()}
		m.AnchorGapMaxMs = calib.Ms(calib.AnchorGapMax(h.r, h.reads, &span))
	}
	if len(h.recv.Pkts) == 0 {
		return m, nil
	}
	play, hits, placed, err := place(h, p)
	if err != nil {
		return m, nil
	}
	m.BracketWidthMaxMs = calib.Ms(calib.BracketWidthMax(placed))
	if cb, ok := align.CausalBound(h.recv, placed, h.w0); ok && !h.w0.IsZero() {
		m.W0MinusBoundMs = new(calib.Ms(cb.W0MinusBound))
	}
	for _, pl := range placed {
		if pl.Frame == 0 && pl.Pos >= 0 {
			last := judge.LastPacket{Arrival: h.recv.Pkts[pl.Pkt].At.UnixNano(), Placed: true, Lo: pl.Lo, Hi: pl.Hi}
			m.DelayLeastMaxMs = max(m.DelayLeastMaxMs, float64(judge.CheckDelay(h.r, last, n, media(p), judge.Clocks{}).Least)/8)
		}
	}
	levels := func(from, to int64) ([]grid.Cell, grid.Levels) {
		cells := grid.Plan(n, grid.Span{From: from, To: to}, excludes(play, hits, placed), p.Grid)
		return cells, grid.Measure(h.wav, cells, p.Tone.Frequencies, p.Tone.Amplitude)
	}
	var bad []int
	if clean {
		if w, ok := judge.PassWindow(h.r, connect.UnixNano(), bye.UnixNano(), 0, n); ok {
			cells, l := levels(w.From, w.To)
			m.PeerCells, m.Cell, m.Subwindow = calib.PassLevels(cells, l, roles(p, peer))
		}
		if !h.disc.IsZero() {
			bad = cleanMismatch(h, placed, p, b)
		}
	}
	if inj != nil && !bye.IsZero() {
		eMax := judge.ToWAV(h.r, judge.At(inj.To.UnixNano()), 0, n).Hi.Frames
		end := judge.ToWAV(h.r, judge.At(bye.Add(-500*time.Millisecond).UnixNano()), 0, n).Lo.Frames
		if eMax < end && end <= n {
			cells, l := levels(eMax, end)
			m.NegativeCells = calib.NegativeLevels(cells, l, peer, eMax)
		}
	}
	return m, bad
}

// sendErrorGap returns, in ms, the longest time between two of connect,
// the Error sending RTP lines of stdout.log in a UA's out directory and
// bye, or 0 without both ends or such a line.
func sendErrorGap(out string, connect, bye time.Time) (float64, error) {
	if connect.IsZero() || bye.IsZero() {
		return 0, nil
	}
	lines, err := readLog(out, "stdout.log", bye)
	if err != nil {
		return 0, err
	}
	errs, err := pjlog.SendErrors(lines)
	if err != nil || len(errs) == 0 {
		return 0, err
	}
	ends := append(append([]time.Time{connect}, errs...), bye)
	var most time.Duration
	for i := 1; i < len(ends); i++ {
		most = max(most, ends[i].Sub(ends[i-1]))
	}
	return calib.Ms(most), nil
}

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
	"slices"

	"github.com/thc1006/dra-voip/test/media/grid"
)

// Audio splits a direction's PASS over its window, res, into its three
// kinds; own indexes the receiver's own tone and over is the call on the
// main time line, their evidence span. The peer's tone short of P% fails
// pass. The own tone in a cell or subwindow fails own-frequency, and the
// third or fourth tone fails crosstalk. A check with nothing seen but
// short coverage is void. inEvent are the tones that must be absent
// heard between an event's bounds, in no cell for sure; the check of
// each is marked.
func Audio(d Direction, wav string, over Interval, res grid.PassResult, own int, inEvent []int) []Judgment {
	var cover []string
	for _, r := range res.Reasons {
		if k := Key(r); k == ObservationCoverage || k == LimitGap {
			cover = append(cover, k.Reason(fmt.Sprintf("%d of %d nominal cells take part, %d with the peer's tone, %d in a marker's bracket, longest unchecked run %d frames",
				res.Participating, res.Nominal, res.WithPeer, res.Bracketed, res.LongestUnchecked)))
		}
	}
	pass := Judgment{Direction: d, Kind: Pass, Result: Holds, Evidence: []string{wav}, EvidenceFrom: over.From, EvidenceTo: over.To}
	if slices.Contains(res.Reasons, string(AcceptancePPercent)) {
		pass.Result, pass.Reasons = Fail, []string{AcceptancePPercent.Reason(fmt.Sprintf("%d of %d participating cells hold the peer's tone", res.WithPeer, res.Participating))}
	} else if cover != nil {
		pass.Result, pass.Reasons = Void, cover
	}
	out := []Judgment{pass}
	for _, k := range []Kind{OwnFrequency, Crosstalk} {
		j := Judgment{Direction: d, Kind: k, Result: Holds, Evidence: []string{wav}, EvidenceFrom: over.From, EvidenceTo: over.To}
		var hits []grid.Hit
		for _, h := range res.Hits {
			if toneKind(h.Tone, own) == k {
				hits = append(hits, h)
			}
		}
		switch {
		case hits != nil:
			j.Result, j.Reasons = Fail, []string{Content(k).Reason(fmt.Sprintf("%d hits, first tone %d in cell %d, subwindow %d, at %.1f dB",
				len(hits), hits[0].Tone, hits[0].Cell, hits[0].Sub, hits[0].LevelDb))}
		case cover != nil:
			j.Result, j.Reasons = Void, cover
		}
		for _, t := range inEvent {
			j.InEventUncertainty = j.InEventUncertainty || toneKind(t, own) == k
		}
		out = append(out, j)
	}
	return out
}

// toneKind is the check a tone that must be absent belongs to.
func toneKind(tone, own int) Kind {
	if tone == own {
		return OwnFrequency
	}
	return Crosstalk
}

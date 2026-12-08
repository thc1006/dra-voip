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
	"slices"
	"strings"
)

// Combine returns a direction's judgments in the order of the kinds,
// each kept as it is: a void does not undo a fail of another kind. The
// one exception is the checks placed in the recording. Void WAV anchors,
// or a timing void because no marker anchored the recording, leave
// nothing to place the cells by, so PASS, own-frequency, crosstalk and
// negative-audio are void for the same reasons, whatever they found; any
// other timing void moves only the negative window. What they found is
// kept in their notes. A direction with noRTP is not aligned, so its
// timing judgment is dropped and its negative check, over the whole
// recording, depends only on the WAV anchors.
func Combine(js []Judgment, noRTP bool) []Judgment {
	if noRTP {
		js = slices.DeleteFunc(slices.Clone(js), func(j Judgment) bool { return j.Kind == Timing })
	}
	out := slices.Clone(js)
	order := Kinds()
	slices.SortStableFunc(out, func(a, b Judgment) int { return slices.Index(order, a.Kind) - slices.Index(order, b.Kind) })
	for _, v := range js {
		if v.Result != Void || v.Kind != WAVAnchors && v.Kind != Timing {
			continue
		}
		placed := []Kind{NegativeAudio}
		if v.Kind == WAVAnchors || unanchored(v) {
			placed = append(placed, Pass, OwnFrequency, Crosstalk)
		}
		for i, j := range out {
			if !slices.Contains(placed, j.Kind) || j.Result == Void {
				continue
			}
			if j.Result != Holds {
				out[i].Notes = append(slices.Clone(j.Notes), "found "+string(j.Result)+" before "+string(v.Kind)+" was void: "+strings.Join(j.Reasons, "; "))
			}
			out[i].Result, out[i].Reasons = Void, slices.Clone(v.Reasons)
		}
	}
	return out
}

// unanchored reports whether a timing void is for want of markers.
func unanchored(j Judgment) bool {
	for _, r := range j.Reasons {
		if k := KeyOf(r); k == ObservationMarkers || k == ObservationRTPAnchor {
			return true
		}
	}
	return false
}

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

package runjson

import "testing"

func jdg(r *Run) *Judgment { return &r.Judgments[0] }

// failing makes the first judgment a failure of kind k.
func failing(r *Run, k JudgmentKind, reasons ...Reason) {
	j := jdg(r)
	j.Kind, j.Result, j.Reasons = k, "fail", reasons
	j.MaintenanceSensitive = sensitive(*j)
}

func TestJudgmentRefs(t *testing.T) {
	const p = "judgments[0]"
	checkChanges(t, "g0b-baseline", []change{
		{"unknown evidence", func(r *Run) { jdg(r).Evidence[0] = "nowhere" }, p + ".evidence[0]", "nowhere is not a file, capture or injection"},
		{"injection evidence", func(r *Run) { jdg(r).Evidence[0] = r.Injections[0].ID }, "", ""},
		{"unknown direction", func(r *Run) { jdg(r).Direction.To = "ua-c" }, p + ".direction", "not in directions"},
		{"run-wide", func(r *Run) { jdg(r).Direction = nil }, "", ""},
		{"fail without reason", func(r *Run) { failing(r, "packets") }, p + ".reasons", "at least one"},
		{"fail", func(r *Run) { failing(r, "packets", "content/foreign-source: 10.0.0.9:4000") }, "", ""},
		{"kind vibes", func(r *Run) { jdg(r).Kind = "vibes" }, p + ".kind", "not one of"},
		{"recording-length fails", func(r *Run) { failing(r, "recording-length", "derivation/short: 9 s") }, p + ".result", "cannot fail"},
		{"timing fails", func(r *Run) { failing(r, "timing", "derivation/late: 300 ms") }, p + ".result", "cannot fail"},
		{"void for content", func(r *Run) {
			jdg(r).Result, jdg(r).Reasons = "void", []Reason{"content/sdp: wrong relay"}
		}, p + ".reasons[0]", "not content"},
		{"void without reason", func(r *Run) { jdg(r).Result = "void" }, p + ".reasons", "at least one"},
		{"pass in an event", func(r *Run) { r.Judgments[0].Kind, r.Judgments[0].InEventUncertainty = "pass", true }, p + ".inEventUncertainty", "only for own-frequency and crosstalk"},
		{"fail without span", func(r *Run) { failing(r, "packets", "content/foreign-source: x"); jdg(r).EvidenceFrom = nil }, p + ".evidenceFrom", "required"},
		{"fail without span end", func(r *Run) { failing(r, "packets", "content/foreign-source: x"); jdg(r).EvidenceTo = nil }, p + ".evidenceTo", "required"},
		{"span backwards", func(r *Run) { jdg(r).EvidenceFrom, jdg(r).EvidenceTo = jdg(r).EvidenceTo, jdg(r).EvidenceFrom }, p + ".evidenceTo", "before evidenceFrom"},
		{"id twice", func(r *Run) { r.Judgments[1].ID = r.Judgments[0].ID }, "judgments[1].id", "twice"},
		{"not started", func(r *Run) { j := r.Judgments; notStartedG0b(r, "precondition/clocksource: tsc"); r.Judgments = j }, "judgments", "did not start"},
	})
}

func TestMaintenanceSensitive(t *testing.T) {
	const p = "judgments[0].maintenanceSensitive"
	freq := func(k JudgmentKind, in bool) func(r *Run) {
		return func(r *Run) {
			failing(r, k, "content/third-tone: 1400 Hz")
			jdg(r).InEventUncertainty = in
		}
	}
	checkChanges(t, "g0b-baseline", []change{
		{"crosstalk outside events, recorded true", func(r *Run) { freq("crosstalk", false)(r); jdg(r).MaintenanceSensitive = true }, p, "recomputed false"},
		{"crosstalk in an event, recorded false", func(r *Run) { freq("crosstalk", true)(r); jdg(r).MaintenanceSensitive = false }, p, "recomputed true"},
		{"own frequency in an event", func(r *Run) { freq("own-frequency", true)(r); jdg(r).MaintenanceSensitive = true }, "", ""},
		{"packets, recorded true", func(r *Run) { failing(r, "packets", "content/foreign-source: x"); jdg(r).MaintenanceSensitive = true }, p, "recomputed false"},
		{"negative-delivery, recorded false", func(r *Run) { jdg(r).Kind, jdg(r).MaintenanceSensitive = "negative-delivery", false }, p, "recomputed true"},
		{"rtcp ssrc, recorded true", func(r *Run) { failing(r, "rtcp", "content/rtcp-ssrc: 0x1234"); jdg(r).MaintenanceSensitive = true }, p, "recomputed false"},
		{"rtcp missing, recorded false", func(r *Run) {
			failing(r, "rtcp", "content/rtcp-missing: ua-b to relay")
			jdg(r).MaintenanceSensitive = false
		}, p, "recomputed true"},
		{"rtcp void", func(r *Run) {
			jdg(r).Kind, jdg(r).Result, jdg(r).Reasons = "rtcp", "void", []Reason{"observation-requirement/rtcp-attr: no a=rtcp"}
			jdg(r).MaintenanceSensitive = true
		}, "", ""},
		{"clock void", func(r *Run) {
			jdg(r).Kind, jdg(r).Result, jdg(r).Reasons = "clock", "void", []Reason{"environment-assumption/clock-step: vm steps 3 to 4"}
			jdg(r).MaintenanceSensitive = false
		}, p, "recomputed true"},
	})
}

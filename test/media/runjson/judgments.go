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

import (
	"slices"
	"strings"
)

// judgmentKinds are the kinds of judgment; rtcp is M02's,
// judged within M01.
var judgmentKinds = []string{
	"pass", "negative-arrival", "negative-delivery", "negative-audio", "injection-preconditions",
	"recording-length", "log-anchor", "wav-anchors", "timing", "sdp", "packets", "no-transcoding",
	"own-frequency", "crosstalk", "sender-evidence", "capture-completeness", "clock", "rtcp",
}

// voidOnly are the kinds that may void or find an injection invalid,
// but not fail. timing notes a late tail in the analysis file instead.
var voidOnly = []JudgmentKind{
	"recording-length", "log-anchor", "wav-anchors", "capture-completeness", "clock",
	"injection-preconditions", "sender-evidence", "timing",
}

// sensitive is whether maintenance could have caused j: a
// shortfall could, a packet or path seen could not. A frequency found is
// content, unless it lies within an event's bounds.
func sensitive(j Judgment) bool {
	switch j.Kind {
	case "sdp", "packets", "no-transcoding":
		return false
	case "own-frequency", "crosstalk":
		return j.InEventUncertainty
	case "rtcp":
		// A missing RTCP stream is a shortfall; a bad packet is content.
		return j.Result != "fail" || slices.ContainsFunc(j.Reasons, func(r Reason) bool {
			return reasonKey(r) == "content/rtcp-missing"
		})
	}
	return true
}

// judgments checks the references, results and reasons of each judgment.
func (c *checker) judgments(r *Run) {
	if len(r.NotStarted) > 0 && len(r.Judgments) > 0 {
		c.add("judgments", "must be empty for a run that did not start (notStarted)")
	}
	evidence := map[ID]bool{}
	for _, f := range r.Files {
		evidence[f.ID] = true
	}
	for _, cp := range r.Captures {
		evidence[cp.ID] = true
	}
	for _, in := range r.Injections {
		evidence[in.ID] = true
	}
	dirs := setOf(r.Directions, func(d Direction) DirectionKey { return DirectionKey{d.CallID, d.From, d.To} })
	ids := map[ID]bool{}
	for i, j := range r.Judgments {
		p := index("judgments", i)
		if dup(ids, j.ID) {
			c.add(join(p, "id"), "%s is listed twice", j.ID)
		}
		if j.Direction != nil && !dirs[*j.Direction] {
			c.add(join(p, "direction"), "%q from %s to %s is not in directions", j.Direction.CallID, j.Direction.From, j.Direction.To)
		}
		for k, id := range j.Evidence {
			if !evidence[id] {
				c.add(index(join(p, "evidence"), k), "%s is not a file, capture or injection", id)
			}
		}
		unique(c, join(p, "evidence"), j.Evidence)
		unique(c, join(p, "reasons"), j.Reasons)
		switch {
		case j.EvidenceFrom == nil && j.Result == "fail":
			c.add(join(p, "evidenceFrom"), "is required for a failure")
		case j.EvidenceTo == nil && j.Result == "fail":
			c.add(join(p, "evidenceTo"), "is required for a failure")
		case j.EvidenceFrom != nil && j.EvidenceTo != nil && j.EvidenceTo.Before(*j.EvidenceFrom):
			c.add(join(p, "evidenceTo"), "is before evidenceFrom")
		}
		switch j.Result {
		case "fail":
			if slices.Contains(voidOnly, j.Kind) {
				c.add(join(p, "result"), "is fail, but %s cannot fail", j.Kind)
			}
			if len(j.Reasons) == 0 {
				c.add(join(p, "reasons"), "a failure needs at least one reason")
			}
		case "void", "injection-invalid":
			if len(j.Reasons) == 0 {
				c.add(join(p, "reasons"), "%s needs at least one reason", j.Result)
			}
			// Content is a reason to fail, not to void.
			for k, n := range j.Reasons {
				if strings.HasPrefix(string(n), "content/") {
					c.add(index(join(p, "reasons"), k), "is %s, and a reason to void is not content", n)
				}
			}
		}
		if j.InEventUncertainty && j.Kind != "own-frequency" && j.Kind != "crosstalk" {
			c.add(join(p, "inEventUncertainty"), "is only for own-frequency and crosstalk")
		}
		if want := sensitive(j); j.MaintenanceSensitive != want {
			c.add(join(p, "maintenanceSensitive"), "is %v, recomputed %v", j.MaintenanceSensitive, want)
		}
	}
}

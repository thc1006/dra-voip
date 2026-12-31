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

// Package g2 is the media runner of G2.
package g2

import (
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// M02 returns M02's run of the call that r, a formal run of a media
// case, made: r with case ID M02, no variant and only its rtcp judgments,
// with what KeepGuards adds and the verdict they give (design decision
// 18). A run that did not start or has no UAs keeps r's verdict.
func M02(r runjson.Run) (runjson.Run, error) {
	if r.Purpose != "formal" || r.Verdict == nil {
		return runjson.Run{}, fmt.Errorf("run %s is not a formal run with a verdict", r.RunID)
	}
	m := r
	m.CaseID, m.Variant, m.Judgments = "M02", "", nil
	if len(r.NotStarted) > 0 || r.Uncalled() {
		return m, nil
	}
	for _, j := range r.Judgments {
		if j.Kind == runjson.JudgmentKind(judge.RTCP) {
			m.Judgments = append(m.Judgments, j)
		}
	}
	KeepGuards(&m, r)
	m.Verdict = Derived(m, r.Verdict, "rtcp judgment")
	return m, nil
}

// KeepGuards adds r's path-kamailio-guards to m, a run made from r, unless
// it holds: what g2.cfg's guards refused fails each run of the call, and a
// G2 record without counts needs the void judgment.
func KeepGuards(m *runjson.Run, r runjson.Run) {
	i := slices.IndexFunc(r.Judgments, func(j runjson.Judgment) bool { return j.ID == "path-kamailio-guards" && j.Result != "holds" })
	if i >= 0 {
		m.Judgments = append(m.Judgments, r.Judgments[i])
	}
}

// Derived judges m, a run made from a judged run whose verdict is from,
// as Verdict does with from's reasons. When from is INVALID for the
// environment, as for a failed premise or netem, so is m unless it is FAIL
// or BLOCKED: its call was made in that environment too. from's reasons come
// before m's own.
func Derived(m runjson.Run, from *runjson.Verdict, none string) *runjson.Verdict {
	v := Verdict(m, from.Reasons, none)
	if (v.Value == "PASS" || v.Value == "INVALID") && from.Value == "INVALID" && from.Cause == "environment" {
		reasons := slices.Clone(from.Reasons)
		for _, n := range v.Reasons {
			if !slices.Contains(reasons, n) {
				reasons = append(reasons, n)
			}
		}
		return &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: reasons}
	}
	return v
}

// Verdict judges r's judgments by the rules runjson's Validate checks: a
// failure outside the maintenance windows fails it; failures all in them
// block it, unless the bridge netfilter changed or a taint was added,
// which makes it INVALID, as it does a run without failures. Else a void
// makes it INVALID, as does having no judgment, which none names. The
// facts of the environment are taken from were, the reasons of the run r
// came from.
func Verdict(r runjson.Run, were []runjson.Reason, none string) *runjson.Verdict {
	changed := r.Lab != nil && r.Lab.BridgeNetfilter.Changed
	var facts []runjson.Reason
	for _, n := range were {
		k := judge.KeyOf(string(n))
		if changed && k == "execution/bridge-netfilter-change" || r.Lab != nil && r.Lab.KernelState.TaintAdded && k == "execution/kernel-taint-added" {
			facts = append(facts, n)
		}
	}
	sources := map[runjson.ID]runjson.MaintenanceSource{}
	if r.Lab != nil {
		for _, w := range r.Lab.Maintenance {
			sources[w.ID] = w.Source
		}
	}
	var kept, windows, voids []runjson.Reason
	failed := false
	add := func(to []runjson.Reason, ns ...runjson.Reason) []runjson.Reason {
		for _, n := range ns {
			if !slices.Contains(to, n) {
				to = append(to, n)
			}
		}
		return to
	}
	for _, j := range r.Judgments {
		in := runjson.Sensitive(j) && len(j.MaintenanceWindows) > 0
		switch {
		case j.Result == "holds":
		case j.Result != "fail":
			voids = add(voids, j.Reasons...)
		case !in && (!runjson.Sensitive(j) || !changed):
			failed, kept = true, add(kept, j.Reasons...)
		default:
			failed = true
			for _, id := range j.MaintenanceWindows {
				windows = add(windows, runjson.Reason(fmt.Sprintf("maintenance/%s: window %s overlaps judgment %s", sources[id], id, j.ID)))
			}
		}
	}
	replaces := slices.ContainsFunc(r.Reruns, func(rr runjson.Rerun) bool { return rr.Category == "maintenance" })
	switch {
	case len(kept) > 0:
		// A window that discounts another failure is named too.
		return &runjson.Verdict{Value: "FAIL", Cause: "unknown", Reasons: add(kept, slices.Concat(windows, facts)...)}
	case len(facts) > 0:
		return &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: facts}
	case failed:
		return &runjson.Verdict{Value: "BLOCKED", Cause: "environment", Reasons: windows, RerunRequired: !replaces}
	case len(r.Judgments) == 0:
		return &runjson.Verdict{Value: "INVALID", Cause: "unknown", Reasons: []runjson.Reason{runjson.Reason(judge.ObservationInput.Reason("the run has no " + none))}}
	case len(voids) > 0:
		return &runjson.Verdict{Value: "INVALID", Cause: "unknown", Reasons: voids}
	}
	return &runjson.Verdict{Value: "PASS"}
}

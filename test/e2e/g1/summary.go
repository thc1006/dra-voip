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

// Package g1 runs and judges the G1 acceptance cases.
package g1

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Attempt is one attempt of a case and the variants its plan runs; a case
// without variants has the one variant "". Each of its runs has its role,
// purpose and environment; Timings are the variants' phases as they ran.
type Attempt struct {
	CaseID      string
	Series      int
	PlanSHA256  runjson.SHA256
	Attempt     int
	Variants    []string
	Role        runjson.Role
	Purpose     runjson.Purpose
	Environment runjson.Environment
	Timings     []Timing
}

// runSchema is the schemaVersion of a G1 run.json that records what the
// run ran on; see VariantRun. Version 0 files, which do not, are read as
// they are.
const runSchema = 1

// Run is what a summary reads from one run.json.
type Run struct {
	SchemaVersion *int                `json:"schemaVersion"`
	CaseID        string              `json:"caseID"`
	Variant       string              `json:"variant"`
	RunID         runjson.RunID       `json:"runID"`
	Attempt       int                 `json:"attempt"`
	Series        int                 `json:"series"`
	PlanSHA256    runjson.SHA256      `json:"planSHA256"`
	Role          runjson.Role        `json:"role"`
	Purpose       runjson.Purpose     `json:"purpose"`
	Environment   runjson.Environment `json:"environment"`
	Verdict       *runjson.Verdict    `json:"verdict"`
	Reruns        []runjson.Rerun     `json:"reruns"`
	Build         struct {
		Images   []runjson.Image   `json:"images"`
		Platform *runjson.Platform `json:"platform"`
	} `json:"build"`
	CPUModel   string               `json:"cpuModel"`
	Injections []runjson.Injection  `json:"injections"`
	BootIDs    map[string][2]string `json:"bootIDs"`
	DRAVoIP    DRAVoIP              `json:"dravoip"`
	Cluster    json.RawMessage      `json:"cluster"`
	CDI        CDI                  `json:"cdi"`
	// File is the run.json's path in the evidence and SHA256 its hash.
	File   string         `json:"-"`
	SHA256 runjson.SHA256 `json:"-"`
}

// summaryFormat is the format of the summaries that Compose makes. With it,
// the audit of a G3 attempt wants the line of end-check.txt in SHA256SUMS.
const summaryFormat = 1

// Summary is the series-<s>-attempt-<n>.json of an attempt. Only a
// formal attempt's verdict counts toward its case.
type Summary struct {
	// Format is 0 in a summary that does not give one.
	Format      int                  `json:"format,omitempty"`
	CaseID      string               `json:"caseID"`
	Series      int                  `json:"series"`
	PlanSHA256  runjson.SHA256       `json:"planSHA256"`
	Attempt     int                  `json:"attempt"`
	Role        runjson.Role         `json:"role,omitempty"`
	Purpose     runjson.Purpose      `json:"purpose"`
	Environment runjson.Environment  `json:"environment"`
	Variants    []VariantRuns        `json:"variants"`
	Verdict     runjson.VerdictValue `json:"verdict"`
	Reasons     []runjson.Reason     `json:"reasons,omitempty"`
	Timings     []Timing             `json:"timings,omitempty"`
	// Missing lists what the runs may omit and did. It does not change the
	// verdict.
	Missing []string `json:"missing,omitempty"`
}

// failure is s's verdict and reasons as an error unless s is PASS.
func (s Summary) failure() error {
	if s.Verdict == "PASS" {
		return nil
	}
	return fmt.Errorf("%s series %d attempt %d is %s: %q", s.CaseID, s.Series, s.Attempt, s.Verdict, s.Reasons)
}

// VariantRuns are a variant's runs, earliest first.
type VariantRuns struct {
	Variant string     `json:"variant"`
	Runs    []RunEntry `json:"runs"`
}

// RunEntry is one run.json of a variant; Reruns are the runs it replaces.
type RunEntry struct {
	RunID   runjson.RunID        `json:"runID"`
	File    string               `json:"file"`
	SHA256  runjson.SHA256       `json:"sha256"`
	Verdict runjson.VerdictValue `json:"verdict"`
	Cause   runjson.Cause        `json:"cause,omitempty"`
	Reruns  []runjson.Rerun      `json:"reruns,omitempty"`
}

// foreign says why r is not a G1 run of a's case, attempt, series and
// plan, with its role, purpose and environment, or "".
func (a Attempt) foreign(r Run) string {
	switch {
	case r.SchemaVersion == nil:
		return "has no schema version"
	case *r.SchemaVersion != 0 && *r.SchemaVersion != runSchema:
		return fmt.Sprintf("has schema version %d", *r.SchemaVersion)
	case r.CaseID != a.CaseID:
		return "is case " + r.CaseID
	case r.Attempt != a.Attempt:
		return fmt.Sprintf("is attempt %d", r.Attempt)
	case r.Series != a.Series:
		return fmt.Sprintf("is series %d", r.Series)
	case r.PlanSHA256 != a.PlanSHA256:
		return fmt.Sprintf("has plan %q", r.PlanSHA256)
	case r.Role != a.Role || r.Purpose != a.Purpose || r.Environment != a.Environment:
		return fmt.Sprintf("has role %q, purpose %q and environment %q", r.Role, r.Purpose, r.Environment)
	}
	return ""
}

// unrecorded lists what a version 1 run lacks of what it ran on: the
// node's and controller's images and witness sources, the cluster with
// its node image, or why it has none, and each worker's containerd CDI
// module and self-check. A control plane is a kind node so named, or one
// the lab's record marks.
func (r Run) unrecorded() []string {
	if r.SchemaVersion == nil || *r.SchemaVersion != runSchema {
		return nil
	}
	var miss []string
	for _, c := range []string{"dra-voip-node", "voip-controller"} {
		if !slices.ContainsFunc(r.Build.Images, func(im runjson.Image) bool { return im.Name == c }) {
			miss = append(miss, c+"'s image")
		}
		if len(r.DRAVoIP.WitnessSource[c]) == 0 {
			miss = append(miss, c+"'s witness source")
		}
	}
	var cluster struct {
		NodeImage struct{ ImageID, NotApplicable string }
		Nodes     []struct {
			Name         string
			ControlPlane bool
		}
	}
	if json.Unmarshal(r.Cluster, &cluster) != nil || len(cluster.Nodes) == 0 {
		return append(miss, "the cluster")
	}
	if cluster.NodeImage.ImageID == "" && cluster.NodeImage.NotApplicable == "" {
		miss = append(miss, "the cluster's node image")
	}
	for _, n := range cluster.Nodes {
		if n.ControlPlane || strings.HasSuffix(n.Name, "-control-plane") {
			continue
		}
		if r.CDI.Containerd[n.Name] == "" {
			miss = append(miss, n.Name+"'s containerd CDI module")
		}
		if !slices.ContainsFunc(r.DRAVoIP.SelfChecks, func(s SelfCheck) bool { return s.Node == n.Name }) {
			miss = append(miss, n.Name+"'s self-check")
		}
	}
	return miss
}

// missing lists what a version 1 run may omit and does: the CPU model of
// its host, and the boot IDs of a VM it reset.
func (r Run) missing() []string {
	if r.SchemaVersion == nil || *r.SchemaVersion != runSchema {
		return nil
	}
	var miss []string
	if r.CPUModel == "" && (r.Build.Platform == nil || r.Build.Platform.CPUModel == "") {
		miss = append(miss, "the host's CPU model")
	}
	for _, in := range r.Injections {
		if b := r.BootIDs[string(in.Host)]; in.Kind == "vm-reset" && (b[0] == "" || b[1] == "") {
			miss = append(miss, string(in.Host)+"'s boot IDs around the reset")
		}
	}
	return miss
}

func reason(item, format string, args ...any) runjson.Reason {
	return runjson.Reason("execution/" + item + ": " + fmt.Sprintf(format, args...))
}

// Compose judges an attempt from its runs. A FAIL fails it, even one a
// rerun replaced; else a variant that is void, missing or rerun as void
// twice makes it INVALID, then a blocked one BLOCKED. Runs that are not
// a's runs make it INVALID over a FAIL, kept as a reason; a run that does
// not record what it ran on is void.
func Compose(a Attempt, runs []Run) Summary {
	s := Summary{Format: summaryFormat, CaseID: a.CaseID, Series: a.Series, PlanSHA256: a.PlanSHA256, Attempt: a.Attempt,
		Role: a.Role, Purpose: a.Purpose, Environment: a.Environment, Timings: a.Timings}
	var splice, fail, void, blocked []runjson.Reason
	groups := map[string][]Run{}
	for _, r := range runs {
		if why := a.foreign(r); why != "" {
			splice = append(splice, reason("spliced-run", "%s %s", r.RunID, why))
		}
		if miss := r.unrecorded(); len(miss) > 0 {
			void = append(void, reason("unrecorded", "%s lacks %s", r.RunID, strings.Join(miss, ", ")))
		}
		if miss := r.missing(); len(miss) > 0 {
			s.Missing = append(s.Missing, fmt.Sprintf("%s lacks %s", r.RunID, strings.Join(miss, ", ")))
		}
		if r.Verdict == nil || !slices.Contains([]runjson.VerdictValue{"PASS", "FAIL", "INVALID", "BLOCKED"}, r.Verdict.Value) {
			splice = append(splice, reason("spliced-run", "%s has no run verdict", r.RunID))
		}
		groups[r.Variant] = append(groups[r.Variant], r)
	}
	names := slices.Clone(a.Variants)
	for _, v := range slices.Sorted(maps.Keys(groups)) {
		if !slices.Contains(a.Variants, v) {
			splice = append(splice, reason("unplanned-variant", "%q is not in the plan", v))
			names = append(names, v)
		}
	}
	for _, v := range names {
		g := groups[v]
		if len(g) == 0 {
			void = append(void, reason("missing-variant", "%q has no run", v))
			continue
		}
		slices.SortFunc(g, func(x, y Run) int { return cmp.Compare(x.RunID, y.RunID) })
		replaced := map[runjson.RunID]bool{}
		voidReruns := 0
		vr := VariantRuns{Variant: v}
		for _, r := range g {
			for _, rr := range r.Reruns {
				replaced[rr.RunID] = true
				if !slices.ContainsFunc(g, func(o Run) bool { return o.RunID == rr.RunID }) {
					void = append(void, reason("missing-rerun", "%q run %s replaces %s, which is not listed", v, r.RunID, rr.RunID))
				}
				if rr.Category == "void-or-invalid" || rr.Category == "environment" {
					voidReruns++
				}
			}
			e := RunEntry{RunID: r.RunID, File: r.File, SHA256: r.SHA256, Reruns: r.Reruns}
			if r.Verdict != nil {
				e.Verdict, e.Cause = r.Verdict.Value, r.Verdict.Cause
			}
			if e.Verdict == "FAIL" {
				fail = append(fail, reason("variant-fail", "%q run %s is FAIL", v, r.RunID))
			}
			vr.Runs = append(vr.Runs, e)
		}
		s.Variants = append(s.Variants, vr)
		if voidReruns > 1 {
			void = append(void, reason("rerun-limit", "%q was rerun as void %d times, at most 1", v, voidReruns))
		}
		switch last := slices.DeleteFunc(slices.Clone(vr.Runs), func(e RunEntry) bool { return replaced[e.RunID] }); {
		case len(last) == 0:
			void = append(void, reason("missing-variant", "%q has only replaced runs", v))
		case len(last) > 1:
			splice = append(splice, reason("duplicate-variant", "%q has %d runs that none replaces", v, len(last)))
		case last[0].Verdict == "INVALID":
			void = append(void, reason("variant-invalid", "%q run %s is INVALID", v, last[0].RunID))
		case last[0].Verdict == "BLOCKED":
			blocked = append(blocked, reason("variant-blocked", "%q run %s is BLOCKED", v, last[0].RunID))
		}
	}
	switch {
	case len(splice) > 0:
		s.Verdict = "INVALID"
	case len(fail) > 0:
		s.Verdict = "FAIL"
	case len(void) > 0:
		s.Verdict = "INVALID"
	case len(blocked) > 0:
		s.Verdict = "BLOCKED"
	default:
		s.Verdict = "PASS"
	}
	s.Reasons = slices.Concat(splice, fail, void, blocked)
	return s
}

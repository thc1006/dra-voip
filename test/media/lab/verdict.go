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

package lab

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

// GatesSchema and VerdictSchema are the schemas of gates.json and
// verdict.json.
const (
	GatesSchema   = 1
	VerdictSchema = 1
)

// ConvergenceGate is the gate whose outcome says chrony converged.
const ConvergenceGate = "chrony-convergence"

// GateNames are the gates of a G0b run, in the order a run takes them.
var GateNames = []string{
	"lab-build", "needs-revert", "lab-snapshot-state", "clean-start", "monitor-ready",
	"bridge-netfilter", "lab-table", "lab-table-counter", "lab-table-clean", "libvirt-tables", "libvirt-rules", "mgmt-route", "media-path",
	"ip-forward", "thp-defrag", "kernel-taint", "kernel-release", "libvirt-version", "host-memory",
	"boot-files", "clocksource", ConvergenceGate, "epsilon-rel", "probe-coverage", "netem", "image-id",
}

// GateOutcome is one gate of a run. Ran is false when the run stopped
// before the gate.
type GateOutcome struct {
	Name   string `json:"name"`
	Ran    bool   `json:"ran"`
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

// GatesRecord is lab/gates.json of a run: every gate of this version by
// name, and the seconds each VM of VMs took to converge, by its own wait
// and, in ConvergenceWallSeconds, from the first wait to the last.
type GatesRecord struct {
	Schema                 int                `json:"schema"`
	BuildID                string             `json:"buildID"`
	RunID                  string             `json:"runID"`
	Names                  []string           `json:"names"`
	VMs                    []string           `json:"vms"`
	Gates                  []GateOutcome      `json:"gates"`
	ConvergenceSeconds     map[string]float64 `json:"convergenceSeconds"`
	ConvergenceWallSeconds float64            `json:"convergenceWallSeconds"`
}

// Validate fails unless g is a whole record of run runID on build buildID:
// gates exactly names, each once and consistent, the VMs vms, and a
// convergence time for each of them when the convergence gate ran. A
// failed run's record passes too; Passed tells them apart.
func (g GatesRecord) Validate(buildID, runID string, names, vms []string) error {
	switch {
	case g.Schema != GatesSchema:
		return fmt.Errorf("gates record schema %d, want %d", g.Schema, GatesSchema)
	case runID == "" || g.RunID != runID || g.BuildID != buildID:
		return fmt.Errorf("gates record of run %q on build %q, want %q on %q", g.RunID, g.BuildID, runID, buildID)
	case !sameSet(g.Names, names):
		return fmt.Errorf("gates record names %q, want %q", g.Names, names)
	case !slices.Equal(g.VMs, vms):
		return fmt.Errorf("gates record VMs %q, want %q", g.VMs, vms)
	}
	var seen []string
	for _, o := range g.Gates {
		switch {
		case !slices.Contains(names, o.Name) || slices.Contains(seen, o.Name):
			return fmt.Errorf("gate %q is unknown or there twice", o.Name)
		case o.OK && (!o.Ran || o.Reason != ""):
			return fmt.Errorf("gate %s is ok but did not run or has a reason", o.Name)
		case o.Ran && !o.OK && o.Reason == "":
			return fmt.Errorf("gate %s failed without a reason", o.Name)
		case !o.Ran && o.Reason != "":
			return fmt.Errorf("gate %s did not run but has a reason", o.Name)
		}
		seen = append(seen, o.Name)
		if o.Name != ConvergenceGate || !o.Ran {
			continue
		}
		for _, vm := range vms {
			if s, ok := g.ConvergenceSeconds[vm]; !ok || s < 0 || math.IsNaN(s) || math.IsInf(s, 0) {
				return fmt.Errorf("convergence ran, but %s has no convergence time", vm)
			}
		}
	}
	if len(seen) != len(names) {
		return fmt.Errorf("gates record has %d of %d gates", len(seen), len(names))
	}
	return nil
}

// Passed reports whether every gate ran and is ok.
func (g GatesRecord) Passed() bool {
	return len(g.Gates) > 0 && !slices.ContainsFunc(g.Gates, func(o GateOutcome) bool { return !o.Ran || !o.OK })
}

// VerdictParts are the parts of a FinalVerdict, in order.
var VerdictParts = []string{"precondition", "smoke", "clock", "monitors", "post-run", "cleanup", "evidence"}

// VerdictPart is one part of a run's verdict with why it does not hold.
type VerdictPart struct {
	Name    string   `json:"name"`
	OK      bool     `json:"ok"`
	Reasons []string `json:"reasons,omitempty"`
	// Notes say what the part rests on; they judge nothing.
	Notes []string `json:"notes,omitempty"`
}

// FinalVerdict is lab/verdict.json, the one verdict of a G0b run: OK only
// when every part holds. It covers the smoke checks and the lab gates of
// one call, not an oracle PASS.
type FinalVerdict struct {
	Schema  int           `json:"schema"`
	BuildID string        `json:"buildID"`
	RunID   string        `json:"runID"`
	OK      bool          `json:"ok"`
	Parts   []VerdictPart `json:"parts"`
}

// Check fails unless v is a whole, consistent verdict of run runID on
// build buildID; a failed run's verdict passes too.
func (v FinalVerdict) Check(buildID, runID string) error {
	switch {
	case v.Schema != VerdictSchema:
		return fmt.Errorf("verdict schema %d, want %d", v.Schema, VerdictSchema)
	case runID == "" || v.RunID != runID || v.BuildID != buildID:
		return fmt.Errorf("verdict of run %q on build %q, want %q on %q", v.RunID, v.BuildID, runID, buildID)
	case len(v.Parts) != len(VerdictParts):
		return fmt.Errorf("verdict has %d parts, want %d", len(v.Parts), len(VerdictParts))
	}
	all := true
	for i, p := range v.Parts {
		switch {
		case p.Name != VerdictParts[i]:
			return fmt.Errorf("verdict part %d is %q, want %q", i, p.Name, VerdictParts[i])
		case p.OK == (len(p.Reasons) > 0):
			return fmt.Errorf("verdict part %s: ok %v with %d reasons", p.Name, p.OK, len(p.Reasons))
		}
		all = all && p.OK
	}
	if v.OK != all {
		return errors.New("verdict ok does not match its parts")
	}
	return nil
}

// sameSet reports whether a and b hold the same strings, none twice.
func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b) && len(slices.Compact(a)) == len(b)
}

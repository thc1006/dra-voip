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

// Package suite runs the items of a G0 baseline or calibration as a
// suite: it plans their runs, records in suite.json what each run came
// to, and appends the hash of every file it keeps to SHA256SUMS.
// Capture and analysis run apart, so that only the capture needs the
// container lock.
package suite

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// File is a suite's record; it changes, so SHA256SUMS does not list it.
const File = "suite.json"

// Suite is the content of suite.json.
type Suite struct {
	ID           string              `json:"suiteID"`
	Environment  runjson.Environment `json:"environment"`
	Purpose      runjson.Purpose     `json:"purpose"`
	Seed         uint64              `json:"seed"`
	OracleSHA256 runjson.SHA256      `json:"oracleSHA256"`
	// Unapproved: the oracle is not approved, so the suite stays in Scratch.
	Unapproved bool `json:"unapproved,omitzero"`
	// LoadGate is a G0a suite's start gate.
	LoadGate *LoadGate `json:"loadGate,omitempty"`
	// Netem is a robustness suite's netem, if not lab.DefaultNetem: such
	// a suite is not of the design's series.
	Netem *lab.Netem `json:"netem,omitempty"`
	// Runs are in capture order; a rerun is added at the end.
	Runs []Run `json:"runs"`
}

// LoadGate is the load1 that the host must be at most before each run's
// capture, waited for up to WaitS seconds.
type LoadGate struct {
	Load1 float64 `json:"load1"`
	WaitS int     `json:"waitS"`
}

// LoadWait is how the wait for the load gate before a run's capture
// ended: the last load1 read, after WaitedS seconds, and Expired if it
// was still over the gate.
type LoadWait struct {
	Load1   float64 `json:"load1"`
	WaitedS int     `json:"waitedS"`
	Expired bool    `json:"expired,omitzero"`
}

// Run is one run of an item. RunID is empty until it is captured, and
// Result is nil until it is analyzed.
type Run struct {
	CaseID  string          `json:"caseID"`
	Variant runjson.Variant `json:"variant,omitempty"`
	Attempt int             `json:"attempt"`
	RunID   runjson.RunID   `json:"runID,omitempty"`
	// LoadWait is set before the capture in a suite with a load gate.
	LoadWait *LoadWait `json:"loadWait,omitempty"`
	// Reruns are the earlier runs of the attempt that this one replaces.
	Reruns []runjson.Rerun `json:"reruns,omitempty"`
	Result *Result         `json:"result,omitempty"`
}

// Plan returns the runs of attempts rounds of items. Each round has
// every item once, in an order shuffled by seed.
func Plan(items []baseline.Item, attempts int, seed uint64) []Run {
	var runs []Run
	for a := 1; a <= attempts; a++ {
		r := rand.New(rand.NewPCG(seed, uint64(a)))
		for _, i := range r.Perm(len(items)) {
			runs = append(runs, Run{CaseID: items[i].CaseID, Variant: runjson.Variant(items[i].Variant), Attempt: a})
		}
	}
	return runs
}

// Groups returns attempts runs of each item, an item's runs back to back,
// the items in the order Plan shuffles by seed. A G0b lab is reverted
// before each item's first run, so grouped runs save reverts.
func Groups(items []baseline.Item, attempts int, seed uint64) []Run {
	var runs []Run
	for _, r := range Plan(items, 1, seed) {
		for a := 1; a <= attempts; a++ {
			r.Attempt = a
			runs = append(runs, r)
		}
	}
	return runs
}

// Only returns, in their order, the items that list names. list is a
// comma-separated list of CASE, for each variant of the case, or
// CASE/VARIANT. Each name must name an item.
func Only(items []baseline.Item, list string) ([]baseline.Item, error) {
	names := strings.Split(list, ",")
	named := func(it baseline.Item, name string) bool {
		caseID, variant, ok := strings.Cut(name, "/")
		return it.CaseID == caseID && (!ok || it.Variant == variant)
	}
	for _, n := range names {
		if !slices.ContainsFunc(items, func(it baseline.Item) bool { return named(it, n) }) {
			return nil, fmt.Errorf("no item %q", n)
		}
	}
	var out []baseline.Item
	for _, it := range items {
		if slices.ContainsFunc(names, func(n string) bool { return named(it, n) }) {
			out = append(out, it)
		}
	}
	return out, nil
}

// Load reads dir's suite.json. A netem that no run can measure under is an
// error.
func Load(dir string) (Suite, error) {
	var s Suite
	b, err := os.ReadFile(filepath.Join(dir, File))
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	if err == nil && s.Netem != nil {
		if err = s.Netem.Check(); err != nil {
			err = fmt.Errorf("%s: %w", File, err)
		}
	}
	return s, err
}

// Save writes s to dir's suite.json, in place of the one there: a suite
// cut short keeps either record whole.
func (s Suite) Save(dir string) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	name := filepath.Join(dir, File)
	if err := os.WriteFile(name+".tmp", append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(name+".tmp", name)
}

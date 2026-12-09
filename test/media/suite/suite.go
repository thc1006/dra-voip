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
	"math/rand/v2"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Suite is the content of suite.json.
type Suite struct {
	ID           string              `json:"suiteID"`
	Environment  runjson.Environment `json:"environment"`
	Purpose      runjson.Purpose     `json:"purpose"`
	Seed         uint64              `json:"seed"`
	OracleSHA256 runjson.SHA256      `json:"oracleSHA256"`
	// Runs are in capture order; a rerun is added at the end.
	Runs []Run `json:"runs"`
}

// Run is one run of an item. RunID is empty until it is captured.
type Run struct {
	CaseID  string          `json:"caseID"`
	Variant runjson.Variant `json:"variant,omitempty"`
	Attempt int             `json:"attempt"`
	RunID   runjson.RunID   `json:"runID,omitempty"`
	// Reruns are the earlier runs of the attempt that this one replaces.
	Reruns []runjson.Rerun `json:"reruns,omitempty"`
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

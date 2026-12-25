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

package g3

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/faults"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Q01 judges a run of Q01, the lab checks of the quiet window, by the
// variant its directory is named for.
func Q01(dir string) ([]g1.Observation, error) {
	if filepath.Base(dir) == "reset" {
		return q01Reset(dir)
	}
	return q01Audit(dir)
}

// q01Audit judges the variant audit: q01-audit holds when the report
// resetprobe printed on each worker names each reset's record as got or
// as missing, not both. Which records came is the check's result, kept
// in the reports, not judged.
func q01Audit(dir string) ([]g1.Observation, error) {
	o := g1.Observation{Kind: "q01-audit", Result: "holds"}
	for _, w := range []string{"worker-a", "worker-b"} {
		var r faults.ResetReport
		if err := readJSON(filepath.Join(dir, "reset-"+w+".json"), &r); err != nil {
			return nil, err
		}
		for _, op := range faults.ResetOps {
			if slices.Contains(r.Ops, op) == slices.Contains(r.Missing, op) {
				o.Result = "void"
				o.Reasons = append(o.Reasons, runjson.Reason(fmt.Sprintf("observation-requirement/q01-audit: %s's report names %s as got and missing, or as neither", w, op)))
			}
		}
	}
	return []g1.Observation{o}, nil
}

// q01Reset judges the variant reset: q01-reset holds when worker-a's
// counters were reset after dra-voip-node logged the quiet window of the
// block and before the block left Cleaning, the window's base was not 0,
// at which a reset changes nothing, and the log shows the block's end,
// Available or Quarantined. Which end it was is the check's result.
func q01Reset(dir string) ([]g1.Observation, error) {
	b, err := os.ReadFile(filepath.Join(dir, "block"))
	if err != nil {
		return nil, err
	}
	block := strings.TrimSpace(string(b))
	log, err := os.ReadFile(filepath.Join(dir, "node-worker-a.log"))
	if err != nil {
		return nil, err
	}
	record, err := g1.ReadEvents(bytes.NewReader(log))
	if err != nil {
		return nil, err
	}
	var from, to int64
	r, err := os.ReadFile(filepath.Join(dir, "reset.txt"))
	if err == nil {
		_, err = fmt.Sscan(string(r), &from, &to)
	}
	// Realtimes of worker-a: the window's start, the block's move out of Cleaning.
	var window, left int64
	var base uint64 // of the last window before the reset
	var end string
	for _, e := range record {
		var d struct {
			Block, From, To string
			Base            uint64
		}
		if json.Unmarshal(e.Data, &d) != nil || d.Block != block {
			continue
		}
		if e.Kind == "quiet-window" && window == 0 {
			window = e.Realtime
		}
		if e.Kind == "quiet-window" && e.Realtime <= from {
			base = d.Base
		}
		if e.Kind == "block-state" && d.From == "Cleaning" && left == 0 {
			left = e.Realtime
		}
		if e.Kind == "block-state" && d.From != "" && (d.To == "Available" || d.To == "Quarantined") {
			end = d.To
		}
	}
	o := g1.Observation{Kind: "q01-reset", Result: "holds"}
	var why string
	switch {
	case window == 0:
		why = "dra-voip-node logged no quiet window of " + block
	case err != nil:
		why = "no reset: " + err.Error()
	case from < window || left != 0 && left < to:
		why = fmt.Sprintf("the reset, %d to %d, was not inside the quiet window, %d to %d", from, to, window, left)
	case base == 0:
		why = "the quiet window's base was 0, which a reset does not change"
	case end == "":
		why = "the log shows no end of " + block
	}
	if why != "" {
		o.Result, o.Reasons = "void", []runjson.Reason{runjson.Reason("observation-requirement/q01-reset: " + why)}
	}
	return []g1.Observation{o}, nil
}

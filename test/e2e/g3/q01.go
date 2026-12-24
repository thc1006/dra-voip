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
	"fmt"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/faults"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Q01 judges the audit variant of Q01, a lab check of the quiet window:
// q01-audit holds when the report resetprobe printed on each worker
// names each reset's record as got or as missing, not both. Which
// records came is the check's result, kept in the reports, not judged.
func Q01(dir string) ([]g1.Observation, error) {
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

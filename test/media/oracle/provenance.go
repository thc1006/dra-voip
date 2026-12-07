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

package oracle

import (
	"fmt"
	"maps"
	"slices"
)

// The class of every key that needs a provenance entry.
var (
	topProvenance = map[string]string{
		"counts.n":                       "observation-requirement",
		"counts.k":                       "observation-requirement",
		"counts.minCells":                "observation-requirement",
		"coverage.cMin":                  "observation-requirement",
		"coverage.gMaxMs":                "declared-limit",
		"coverage.preInjectionSpanCells": "declared-limit",
		"limits.injectionWidthMs":        "declared-limit",
		"limits.anchorPriorMs":           "declared-limit",
		"pjmedia":                        "derivation",
		"assumptions":                    "environment-assumption",
		"method2.correlation":            "sample-tolerance",
		"method2.secondPeakGap":          "sample-tolerance",
		"method2.residualTol":            "sample-tolerance",
	}
	batchProvenance = map[string]string{
		"dDirPriorMs":         "declared-limit",
		"derivation":          "derivation",
		"detection.cell":      "acceptance-limit",
		"detection.subwindow": "acceptance-limit",
		"p":                   "acceptance-limit",
		"q":                   "acceptance-limit",
		"dDirMs":              "acceptance-limit",
		"w0CausalMs":          "sample-tolerance",
		"recordingLengthMs":   "sample-tolerance",
		"bracketWidthTolMs":   "sample-tolerance",
		"anchorGapMs":         "sample-tolerance",
		"preCutTolMs":         "sample-tolerance",
		"sendErrorTolMs":      "sample-tolerance",
	}
	g0bProvenance = with(batchProvenance, map[string]string{
		"epsilonRelMs":     "declared-limit",
		"r":                "environment-assumption",
		"chrony":           "declared-limit",
		"stealThreshold":   "declared-limit",
		"clockAssumptions": "environment-assumption",
		"kernel":           "precondition",
	})
)

func with(a, b map[string]string) map[string]string {
	m := maps.Clone(a)
	maps.Copy(m, b)
	return m
}

// checkProvenance reports keys of want without exactly one entry of their
// class, and entries for other keys.
func checkProvenance(ps []Provenance, want map[string]string) []string {
	var out []string
	seen := map[string]int{}
	for _, p := range ps {
		seen[p.Key]++
		switch class, ok := want[p.Key]; {
		case !ok:
			out = append(out, fmt.Sprintf("provenance: %s needs none", p.Key))
		case p.Class != class:
			out = append(out, fmt.Sprintf("provenance: %s is %s, want %s", p.Key, p.Class, class))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if seen[k] != 1 {
			out = append(out, fmt.Sprintf("provenance: %s has %d entries, want 1", k, seen[k]))
		}
	}
	return out
}

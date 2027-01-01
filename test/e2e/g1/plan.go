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

package g1

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Order returns variants in the order that seed draws.
func Order(variants []string, seed uint64) []string {
	variants = slices.Clone(variants)
	rand.New(rand.NewPCG(seed, 0)).Shuffle(len(variants), func(i, j int) { variants[i], variants[j] = variants[j], variants[i] })
	return variants
}

// WritePlan writes the plan of attempt a to dir/plan.json: a's variants
// in the order that seed draws, or a seed it draws itself when 0. It
// returns a in that order with the plan's hash, and the seed.
func WritePlan(dir string, a Attempt, seed uint64) (Attempt, runjson.Seed, error) {
	s := runjson.Seed{Value: seed, Controls: []runjson.SeedControl{"test-order"}}
	if s.Value == 0 {
		s.Value = rand.Uint64N(1 << 53)
	}
	a.Variants = Order(a.Variants, s.Value)
	b, err := json.MarshalIndent(map[string]any{"caseID": a.CaseID, "series": a.Series, "attempt": a.Attempt, "seed": s, "variants": a.Variants}, "", "  ")
	if err != nil {
		return a, s, err
	}
	b = append(b, '\n')
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return a, s, err
	}
	if err := labctl.CreateFile(filepath.Join(dir, "plan.json"), b); err != nil {
		return a, s, err
	}
	a.PlanSHA256 = runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(b)))
	return a, s, nil
}

// Start is the run.json of variant v of a, under seed s, as it starts at
// commit head.
func (a Attempt) Start(v string, s runjson.Seed, head string) VariantRun {
	r := VariantRun{Run: runjson.Run{SchemaVersion: runSchema, CaseID: a.CaseID, Variant: runjson.Variant(v), Attempt: a.Attempt,
		Series: a.Series, PlanSHA256: a.PlanSHA256, Role: a.Role, Purpose: a.Purpose, Environment: a.Environment, Seed: &s}}
	r.RunID, r.Start = runjson.RunID(lab.NewRunID()), time.Now().UTC()
	r.Commits.Test = runjson.Commit(head)
	r.Commits.Analyzer = r.Commits.Test
	return r
}

//go:build e2e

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
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

var (
	env      = flag.String("env", "kind", "where the cases run; only kind so far")
	series   = flag.Int("series", 1, "the series of three attempts")
	attempt  = flag.Int("attempt", 1, "the attempt of the series, 1 to 3")
	evidence = flag.String("evidence", "", "the evidence directory")
	seed     = flag.Uint64("seed", 0, "the seed of the variants' order; 0 draws one")
)

// k01Variants are K01's variants. The *-add ones and control-reclaim do
// not run yet.
var k01Variants = []string{"fwd-add", "fwd-del", "rev-add", "rev-del", "control-trap", "control-reclaim"}

// TestG1 runs a case's variants in the order the seed draws, each on a
// cluster of its own, and writes the attempt's summary.
//
//	go test ./test/e2e/g1 -tags e2e -count=1 -timeout 60m -run 'TestG1/K01$' -args -evidence=DIR
func TestG1(t *testing.T) {
	if *env != "kind" || *evidence == "" {
		t.Fatalf("needs -env=kind and -evidence, not %q and %q", *env, *evidence)
	}
	root, err := command(".", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}
	t.Run("K01", func(t *testing.T) {
		dir := filepath.Join(*evidence, "K01")
		a, s := plan(t, dir, "K01", k01Variants)
		imgs := images(t, strings.TrimSpace(string(root)))
		var files []string
		for _, v := range a.Variants {
			if !strings.HasSuffix(v, "-del") && v != "control-trap" {
				continue
			}
			t.Run(v, func(t *testing.T) {
				vr := k01(t, strings.TrimSpace(string(root)), filepath.Join(dir, v), v, imgs, runjson.Run{
					CaseID: a.CaseID, Variant: runjson.Variant(v), Attempt: a.Attempt, Series: a.Series, PlanSHA256: a.PlanSHA256,
					Role: "formal", Purpose: "formal", Environment: "kind", Seed: &s})
				t.Logf("%s: %s %q", v, vr.Verdict.Value, vr.Verdict.Reasons)
			})
			// A variant whose setup failed has no run.json; the summary
			// names it as missing.
			if _, err := os.Stat(filepath.Join(dir, v, "run.json")); err == nil {
				files = append(files, filepath.Join(v, "run.json"))
			}
		}
		sum, err := WriteSummary(dir, a, files)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("K01 series %d attempt %d: %s %q", a.Series, a.Attempt, sum.Verdict, sum.Reasons)
	})
	t.Run("D01", func(t *testing.T) {
		dir := filepath.Join(*evidence, "D01")
		a, s := plan(t, dir, "D01", d01Variants)
		imgs := images(t, strings.TrimSpace(string(root)))
		t.Run("grpc-replay", func(t *testing.T) {
			vr := d01(t, strings.TrimSpace(string(root)), filepath.Join(dir, "grpc-replay"), imgs, runjson.Run{
				CaseID: a.CaseID, Variant: "grpc-replay", Attempt: a.Attempt, Series: a.Series, PlanSHA256: a.PlanSHA256,
				Role: "formal", Purpose: "formal", Environment: "kind", Seed: &s})
			t.Logf("grpc-replay: %s %q", vr.Verdict.Value, vr.Verdict.Reasons)
		})
		var files []string
		if _, err := os.Stat(filepath.Join(dir, "grpc-replay", "run.json")); err == nil {
			files = append(files, filepath.Join("grpc-replay", "run.json"))
		}
		sum, err := WriteSummary(dir, a, files)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("D01 series %d attempt %d: %s %q", a.Series, a.Attempt, sum.Verdict, sum.Reasons)
	})
}

// plan writes the plan of an attempt of caseID to dir/plan.json: the
// variants in the order of the seed.
func plan(t *testing.T, dir, caseID string, variants []string) (Attempt, runjson.Seed) {
	s := runjson.Seed{Value: *seed, Controls: []runjson.SeedControl{"test-order"}}
	if s.Value == 0 {
		s.Value = rand.Uint64N(1 << 53)
	}
	order := append([]string(nil), variants...)
	rand.New(rand.NewPCG(s.Value, 0)).Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	a := Attempt{CaseID: caseID, Series: *series, Attempt: *attempt, Variants: order}
	b, err := json.MarshalIndent(map[string]any{"caseID": caseID, "series": a.Series, "attempt": a.Attempt, "seed": s, "variants": order}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := write(filepath.Join(dir, "plan.json"), os.O_CREATE|os.O_EXCL, append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	a.PlanSHA256 = runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(append(b, '\n'))))
	return a, s
}

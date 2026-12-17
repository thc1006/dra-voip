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
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

var (
	env      = flag.String("env", "", "where the cases run: kind or lab")
	series   = flag.Int("series", 1, "the series of three attempts")
	attempt  = flag.Int("attempt", 1, "the attempt of the series, 1 to 3")
	evidence = flag.String("evidence", "", "the evidence directory")
	seed     = flag.Uint64("seed", 0, "the seed of the variants' order; 0 draws one")
	purpose  = flag.String("purpose", "check", "the runs' purpose: formal or check")
)

// inventorySeed is the -seed of hack/demo/manifests, which draws the
// workers' blocks from it.
var inventorySeed = flag.Uint64("inventory-seed", 0, "the seed of the workers' blocks; 0 keeps the fixed ones")

// k01Variants are K01's variants.
var k01Variants = []string{"fwd-add", "fwd-del", "rev-add", "rev-del", "control-trap", "control-reclaim"}

// cases are the cases TestG1 runs: their variants, the variants that do
// not run yet, and what runs a variant on a cluster. COOLING is a check
// for every PR, not an acceptance case.
var cases = []struct {
	id             string
	variants, skip []string
	run            func(k *caseRun, variant string) []Observation
}{
	{"K01", k01Variants, nil, (*caseRun).k01},
	{"K02", []string{""}, nil, (*caseRun).k02},
	{"K03", []string{""}, nil, (*caseRun).k03},
	{"K04", k04Variants, nil, (*caseRun).k04},
	{"D01", d01Variants, nil, (*caseRun).d01},
	{"D02", d02Variants, nil, (*caseRun).d02},
	{"D04", d04Variants, nil, (*caseRun).d04},
	{"D05", d05Variants, nil, (*caseRun).d05},
	{"D06", d06Variants, nil, (*caseRun).d06},
	{"D07", d07Variants, nil, (*caseRun).d07},
	{"D09-MVP", d09Variants, nil, (*caseRun).d09},
	{"D10", d10Variants, nil, (*caseRun).d10},
	{"COOLING", coolingVariants, nil, (*caseRun).cooling},
}

// TestG1 runs a case's variants in the order the seed draws, each on a
// cluster of its own, and writes the attempt's summary. A case whose
// attempt is not PASS fails. Only a formal attempt counts toward its case.
// DRAVOIP_E2E_CLUSTER names the cluster, so that two runs can share a host.
//
//	go test ./test/e2e/g1 -tags e2e -count=1 -timeout 60m -run 'TestG1/K01$' -args -env=kind -evidence=DIR -purpose=formal
func TestG1(t *testing.T) {
	if *env != "kind" || *evidence == "" {
		t.Fatalf("needs -env=kind and -evidence, not %q and %q", *env, *evidence)
	}
	if *purpose != "formal" && *purpose != "check" {
		t.Fatalf("-purpose is %q, want formal or check", *purpose)
	}
	out, err := kind.Command(".", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}
	root := strings.TrimSpace(string(out))
	for _, c := range cases {
		t.Run(c.id, func(t *testing.T) {
			dir := filepath.Join(*evidence, c.id)
			a, s := plan(t, dir, c.id, c.variants)
			a.Purpose, a.Environment = runjson.Purpose(*purpose), "kind"
			if a.Purpose == "formal" {
				a.Role = "formal"
			}
			imgs := images(t, root)
			var files []string
			for _, v := range a.Variants {
				if slices.Contains(c.skip, v) {
					continue
				}
				tm := Timing{Variant: v}
				w := startStopwatch(&tm)
				t.Run(v, func(t *testing.T) {
					defer w.stopRun()
					vr := runVariant(t, root, filepath.Join(dir, v), imgs, c.run, w, runjson.Run{
						CaseID: a.CaseID, Variant: runjson.Variant(v), Attempt: a.Attempt, Series: a.Series, PlanSHA256: a.PlanSHA256,
						Role: a.Role, Purpose: a.Purpose, Environment: a.Environment, Seed: &s})
					t.Logf("%s: %s %q", v, vr.Verdict.Value, vr.Verdict.Reasons)
				})
				w.lap()
				a.Timings = append(a.Timings, tm)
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
			noteTimings(t.Logf, os.Getenv("GITHUB_STEP_SUMMARY"), sum)
			if err := sum.failure(); err != nil {
				t.Error(err)
			}
		})
	}
}

// runVariant runs a variant of a case on a cluster of its own and writes
// its run.json to dir, with a lap of w after each phase. A failure of the
// setup stops it without one.
func runVariant(t *testing.T, root, dir string, imgs []kind.ImageRecord, run func(*caseRun, string) []Observation, w *stopwatch, r0 runjson.Run) VariantRun {
	r := VariantRun{Run: r0}
	r.SchemaVersion = runSchema
	r.RunID, r.Start = runjson.RunID(g0a.NewRunID()), time.Now().UTC()
	head, err := kind.Command(root, "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	r.Commits.Test = runjson.Commit(strings.TrimSpace(string(head)))
	r.Commits.Analyzer = r.Commits.Test
	k := &caseRun{t: t, c: kind.NewCluster(t, root, filepath.Join(dir, "cluster"), imgs, *inventorySeed), r: &r, dir: dir}
	if err := r.ReadCluster(k.c.Dir); err != nil {
		t.Fatal(err)
	}
	for _, w := range k.c.Workers {
		b, err := k.c.Exec(w, "sh", "-c", `for p in /proc/[0-9]*; do [ "$(cat "$p/comm")" = containerd ] && exec cat "$p/exe"; done; exit 1`)
		if err != nil {
			t.Fatal(err)
		}
		info, err := buildinfo.Read(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("%s's containerd: %v", w, err)
		}
		if err := r.NoteContainerd(w, info); err != nil {
			t.Fatal(err)
		}
	}
	w.lap()
	r.Observations = run(k, string(r0.Variant))
	w.lap()
	// Some variants read no logs, and the self-checks come from them.
	k.logs()
	r.End = time.Now().UTC()
	r.Judge()
	if err := r.Write(dir); err != nil {
		t.Fatal(err)
	}
	w.lap()
	return r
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

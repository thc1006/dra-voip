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
	"debug/buildinfo"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/kind"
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

// chartValues are the chart values of a case's clusters. D01 and D04 hold
// a Prepare back on purpose, which voip-controller must not take for
// D12's refusal.
var chartValues = map[string][]string{"D01": {"relay.startDeadlineSeconds=0"}, "D04": {"relay.startDeadlineSeconds=0"}}

// TestG1 runs a case's variants in the order the seed draws, each on a
// cluster of its own, and writes the attempt's summary. A case whose
// attempt is not PASS fails. Only a formal attempt counts toward its case.
// DRAVOIP_E2E_CLUSTER names the cluster, so that two runs can share a host.
// DRAVOIP_E2E_PREBUILD=1 makes the next variant's cluster while a variant
// runs, as DRAVOIP_E2E_CLUSTER plus -p1, -p2 and so on, and deletes clusters
// in the background; a formal run refuses it.
//
//	go test ./test/e2e/g1 -tags e2e -count=1 -timeout 60m -run 'TestG1/K01$' -args -env=kind -evidence=DIR -purpose=formal
func TestG1(t *testing.T) {
	if *env != "kind" || *evidence == "" {
		t.Fatalf("needs -env=kind and -evidence, not %q and %q", *env, *evidence)
	}
	if *purpose != "formal" && *purpose != "check" {
		t.Fatalf("-purpose is %q, want formal or check", *purpose)
	}
	// Until an A/B run shows the same verdicts with and without it.
	if *purpose == "formal" && os.Getenv("DRAVOIP_E2E_PREBUILD") == "1" {
		t.Fatal("-purpose=formal needs DRAVOIP_E2E_PREBUILD unset")
	}
	out, err := kind.Command(".", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}
	root := strings.TrimSpace(string(out))
	pool := kind.NewPool(t, root, filepath.Join(*evidence, "pool"))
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
					vr := runVariant(t, pool, root, filepath.Join(dir, v), imgs, c.run, w, a, v, s)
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

// runVariant runs variant v of attempt a on a cluster of its own from pool
// and writes its run.json to dir, with a lap of w after each phase. A
// failure of the setup stops it without one.
func runVariant(t *testing.T, pool *kind.Pool, root, dir string, imgs []kind.ImageRecord, run func(*caseRun, string) []Observation, w *stopwatch, a Attempt, v string, s runjson.Seed) VariantRun {
	head, err := kind.Command(root, "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	r := a.Start(v, s, strings.TrimSpace(string(head)))
	k := &caseRun{t: t, c: pool.Cluster(t, filepath.Join(dir, "cluster"), imgs, *inventorySeed, chartValues[a.CaseID]...), r: &r, dir: dir}
	if err := r.ReadCluster(k.c.Dir); err != nil {
		t.Fatal(err)
	}
	for _, w := range k.c.Workers {
		b, err := k.c.Exec(w, "sh", "-c", ContainerdExe)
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
		k.nodePods(w)
	}
	w.lap()
	r.Observations = run(k, v)
	w.lap()
	k.metrics()
	// Some variants read no logs, and the self-checks come from them. The
	// logs that a judge read stay as they were.
	k.logsAs("end-")
	r.Observations = append(r.Observations, NewObservation(nodeLogs, nil, k.lostLogs))
	r.End = time.Now().UTC()
	r.Judge()
	// A file that cannot be listed does not cost the run its run.json.
	if err := errors.Join(r.ListRest(dir), r.Write(dir)); err != nil {
		t.Fatal(err)
	}
	w.lap()
	return r
}

// plan writes the plan of an attempt of caseID to dir/plan.json, with
// the flags' series, attempt and seed.
func plan(t *testing.T, dir, caseID string, variants []string) (Attempt, runjson.Seed) {
	a, s, err := WritePlan(dir, Attempt{CaseID: caseID, Series: *series, Attempt: *attempt, Variants: variants}, *seed)
	if err != nil {
		t.Fatal(err)
	}
	return a, s
}

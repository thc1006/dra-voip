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

package cli

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestVariantUsage(t *testing.T) {
	fakePodman(t, "")
	out := filepath.Join(t.TempDir(), "run")
	for _, args := range [][]string{
		{"variant", "-case", "T1", "-variant", "200ms", "-out", out},
		{"variant", "-case", "T1", "-variant", "5ms", "-out", out, "-oracle", "o.json"},
		{"variant", "-case", "M01", "-variant", "x", "-out", out, "-oracle", "o.json"},
	} {
		if code, _, stderr := run2(args...); code != 2 || !strings.Contains(stderr, "g0run variant -case C") {
			t.Errorf("g0run %q: exit %d, stderr %q; want 2 and the usage", args, code, stderr)
		}
	}
}

func TestVariantT1(t *testing.T) {
	fakeRun(t, nil, func() {})
	bin := filepath.Join(t.TempDir(), "nftclock")
	if err := os.WriteFile(bin, []byte("static binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	oracleFile, _ := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	baselineFile, _ := filepath.Abs("../../runjson/testdata/g0a-baseline.json")
	var item string
	runItem = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, _ g0a.Call, _ g0a.Bins, caseID, variant string, _ uint64) (g0a.Session, error) {
		item = caseID + " " + variant
		s := g0a.Session{Call: g0a.CallRecord{Injections: []runjson.Injection{{ID: "unblock", Kind: "unblock", Observer: "nftclock"}}}}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return s, err
		}
		return s, os.WriteFile(filepath.Join(dir, g0a.RunIDFile), []byte(runID+"\n"), 0o644)
	}
	t.Cleanup(func() { runItem = g0a.RunItem })
	var in g0a.EvidenceInput
	evidence = func(i g0a.EvidenceInput) (runjson.Run, error) {
		in = i
		f, err := os.Open(baselineFile)
		if err != nil {
			return runjson.Run{}, err
		}
		defer func() { _ = f.Close() }()
		return runjson.Decode(f)
	}
	out := filepath.Join(t.TempDir(), "run")
	code, stdout, stderr := run2("variant", "-case", "T1", "-variant", "200ms", "-out", out, "-oracle", oracleFile, "-seed", "7", "-nftclock", bin)
	if code != 0 || !strings.Contains(stdout, "ok run") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 0 and the run check", code, stdout, stderr)
	}
	b, _ := os.ReadFile(oracleFile)
	o := in.Outcome
	if in.CaseID != "T1" || in.Variant != "200ms" || in.Purpose != "baseline" || in.Seed.Value != 7 || !slices.Equal(in.Seed.Controls, []runjson.SeedControl{"tone-phase"}) ||
		in.OracleSHA256 != runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(b))) || o == nil || o.Declared != "condition" || o.Holds {
		t.Errorf("evidence input %+v, outcome %+v", in, o)
	}
	if in.Tools["nftclock"] != fmt.Sprintf("%x", sha256.Sum256([]byte("static binary"))) || item != "T1 200ms" {
		t.Errorf("tools %v, item %q", in.Tools, item)
	}
	for _, name := range []string{"run.json", "checks.txt"} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Error(err)
		}
	}
}

func TestVariantSeed(t *testing.T) {
	for range 20 {
		o, err := parse([]string{"variant", "-case", "T1", "-variant", "0ms", "-out", t.TempDir(), "-oracle", "o.json"}, topology.G0a())
		if err != nil || o.seed >= 1<<53 {
			t.Fatalf("seed %d, %v; want one below 2^53", o.seed, err)
		}
	}
}

func TestVariantNotJudged(t *testing.T) {
	fakeRun(t, nil, func() {})
	oracleFile, _ := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	runItem = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, _ g0a.Call, _ g0a.Bins, _, _ string, _ uint64) (g0a.Session, error) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return g0a.Session{}, err
		}
		return g0a.Session{}, os.WriteFile(filepath.Join(dir, g0a.RunIDFile), []byte(runID+"\n"), 0o644)
	}
	t.Cleanup(func() { runItem = g0a.RunItem })
	var in g0a.EvidenceInput
	fixture := evidence
	evidence = func(i g0a.EvidenceInput) (runjson.Run, error) {
		in = i
		return fixture(i)
	}
	run2("variant", "-case", "T6", "-variant", "kill", "-out", filepath.Join(t.TempDir(), "run"), "-oracle", oracleFile)
	o := in.Outcome
	want := []runjson.Reason{"execution/not-judged: g0run does not judge runs"}
	if o == nil || o.Holds || o.NotCounted != nil || !slices.Equal(o.Reasons, want) ||
		!slices.Equal(o.DeclaredReasons, []runjson.Reason{"derivation/wav-structure: declared"}) {
		t.Errorf("outcome %+v; want %q only, counted, with the declared reason", o, want)
	}
}

// TestVariantCalibration records a calibration run: not measured yet, so
// not included, with no outcome and no oracle hash.
func TestVariantCalibration(t *testing.T) {
	fakeRun(t, nil, func() {})
	oracleFile, _ := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	runItem = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, _ g0a.Call, _ g0a.Bins, _, _ string, _ uint64) (g0a.Session, error) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return g0a.Session{}, err
		}
		return g0a.Session{}, os.WriteFile(filepath.Join(dir, g0a.RunIDFile), []byte(runID+"\n"), 0o644)
	}
	t.Cleanup(func() { runItem = g0a.RunItem })
	var in g0a.EvidenceInput
	fixture := evidence
	evidence = func(i g0a.EvidenceInput) (runjson.Run, error) {
		in = i
		return fixture(i)
	}
	run2("variant", "-case", "M01", "-out", filepath.Join(t.TempDir(), "run"), "-oracle", oracleFile, "-purpose", "calibration", "-seed", "5")
	want := runjson.Calibration{ExcludedReason: "execution/not-judged: g0run does not measure runs"}
	if in.Purpose != "calibration" || in.Calibration == nil || *in.Calibration != want || in.Outcome != nil || in.OracleSHA256 != "" || in.Seed.Value != 5 {
		t.Errorf("evidence input %+v; want a calibration run of seed 5, %+v, with no outcome or oracle hash", in, want)
	}
	if code, _, stderr := run2("variant", "-case", "M01", "-out", t.TempDir(), "-oracle", oracleFile, "-purpose", "smoke"); code != 2 || !strings.Contains(stderr, "not baseline or calibration") {
		t.Errorf("-purpose smoke: exit %d, stderr %q; want 2", code, stderr)
	}
}

func TestVariantPidwatch(t *testing.T) {
	fakeRun(t, nil, func() {})
	oracleFile, _ := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	var pidwatch string
	runItem = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, _ g0a.Call, b g0a.Bins, _, _ string, _ uint64) (g0a.Session, error) {
		pidwatch = b.Pidwatch
		s := g0a.Session{Call: g0a.CallRecord{Injections: []runjson.Injection{{ID: "stop", Kind: "stop-relay", Observer: "pidwatch"}}}}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return s, err
		}
		return s, os.WriteFile(filepath.Join(dir, g0a.RunIDFile), []byte(runID+"\n"), 0o644)
	}
	t.Cleanup(func() { runItem = g0a.RunItem })
	var in g0a.EvidenceInput
	fixture := evidence
	evidence = func(i g0a.EvidenceInput) (runjson.Run, error) {
		in = i
		return fixture(i)
	}
	run2("variant", "-case", "M20", "-variant", "stop-relay", "-out", filepath.Join(t.TempDir(), "run"), "-oracle", oracleFile, "-pidwatch", "bin/pw")
	if want, _ := filepath.Abs("bin/pw"); pidwatch != want || in.CaseID != "M20" || in.Tools != nil {
		t.Errorf("pidwatch %q, evidence of %q, tools %v; want %s, M20 and no nftclock, which did not run", pidwatch, in.CaseID, in.Tools, want)
	}
}

func TestVariantT2JBDelay(t *testing.T) {
	fakeRun(t, nil, func() {})
	oracleFile, _ := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	t2File, _ := filepath.Abs("../../runjson/testdata/g0a-t2.json")
	stop := []runjson.Injection{{ID: "stop", Kind: "stop-relay", Observer: "pidwatch"}}
	runItem = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, _ g0a.Call, _ g0a.Bins, _, _ string, _ uint64) (g0a.Session, error) {
		s := g0a.Session{Call: g0a.CallRecord{Injections: stop}}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return s, err
		}
		return s, os.WriteFile(filepath.Join(dir, g0a.RunIDFile), []byte(runID+"\n"), 0o644)
	}
	evidence = func(g0a.EvidenceInput) (runjson.Run, error) {
		f, err := os.Open(t2File)
		if err != nil {
			return runjson.Run{}, err
		}
		defer func() { _ = f.Close() }()
		r, err := runjson.Decode(f)
		r.JBDelay = nil
		return r, err
	}
	var measured []runjson.Injection
	measureJBDelay = func(_ string, _ g0a.Call, in []runjson.Injection, _ uint64) runjson.JBDelay {
		measured = in
		return runjson.JBDelay{Outcome: "undetermined", Reason: "x"}
	}
	t.Cleanup(func() { runItem, measureJBDelay = g0a.RunItem, g0a.MeasureJBDelay })
	out := filepath.Join(t.TempDir(), "run")
	if code, _, stderr := run2("variant", "-case", "T2", "-out", out, "-oracle", oracleFile); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	f, err := os.Open(filepath.Join(out, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r, err := runjson.Decode(f)
	if err != nil || r.JBDelay == nil || r.JBDelay.Outcome != "undetermined" || !slices.Equal(measured, stop) {
		t.Errorf("run.json jbDelay %+v (%v), measured on %+v; want the measured delay of the stop", r.JBDelay, err, measured)
	}
}

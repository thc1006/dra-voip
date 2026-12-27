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
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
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

func TestVariantItem(t *testing.T) {
	if it, err := variantItem("N01", "preserve"); err != nil || it.Declared != "pass" {
		t.Errorf("variantItem(N01, preserve) = %+v, %v; want the pass item", it, err)
	}
	if _, err := variantItem("N01", "rewrite"); err == nil || err.Error() != `no G0a item "N01", variant "rewrite"` {
		t.Errorf("variantItem(N01, rewrite): %v", err)
	}
}

// toneOracle writes oracle-v1.json with half its tone amplitude, so that
// its tone is not DefaultTone, and returns the file and the tone.
func toneOracle(t *testing.T) (string, g0a.Tone) {
	t.Helper()
	b, err := os.ReadFile("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "oracle.json")
	b = bytes.Replace(b, []byte(`"amplitude": 8192`), []byte(`"amplitude": 4096`), 1)
	if err := os.WriteFile(file, b, 0o644); err != nil {
		t.Fatal(err)
	}
	p, _, err := oracle.Load(file)
	tone := g0a.OracleTone(p)
	if err != nil || tone == g0a.DefaultTone {
		t.Fatalf("oracle tone %+v, %v; want one other than DefaultTone", tone, err)
	}
	return file, tone
}

func TestVariantT1(t *testing.T) {
	fakeRun(t, nil, func() {})
	bin := filepath.Join(t.TempDir(), "nftclock")
	if err := os.WriteFile(bin, []byte("static binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	oracleFile, want := toneOracle(t)
	baselineFile, _ := filepath.Abs("../../runjson/testdata/g0a-baseline.json")
	var item string
	var tone g0a.Tone
	runItem = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, _ g0a.Call, _ g0a.Bins, caseID, variant string, _ uint64, p runjson.Purpose, tn g0a.Tone) (g0a.Session, error) {
		item, tone = caseID+" "+variant+" "+string(p), tn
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
	if in.Tools["nftclock"] != fmt.Sprintf("%x", sha256.Sum256([]byte("static binary"))) || item != "T1 200ms baseline" {
		t.Errorf("tools %v, item %q", in.Tools, item)
	}
	if tone != want {
		t.Errorf("tone %+v, want the oracle's %+v", tone, want)
	}
	for _, name := range []string{"run.json", "checks.txt"} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Error(err)
		}
	}
}

// TestVariantNftclockStarted names nftclock in a T1 run that held media
// back with it and failed before the release.
func TestVariantNftclockStarted(t *testing.T) {
	fakeRun(t, nil, func() {})
	bin := filepath.Join(t.TempDir(), "nftclock")
	if err := os.WriteFile(bin, []byte("static binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	oracleFile, _ := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	runItem = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, _ g0a.Call, _ g0a.Bins, _, _ string, _ uint64, _ runjson.Purpose, _ g0a.Tone) (g0a.Session, error) {
		s := g0a.Session{Setup: g0a.Setup{Containers: []g0a.Container{{Name: "dravoip-g0a-nft-helper", Argv: []string{"nftclock", "-a"}}}}}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return s, err
		}
		return s, errors.Join(errors.New("call connect: no ACK"), os.WriteFile(filepath.Join(dir, g0a.RunIDFile), []byte(runID+"\n"), 0o644))
	}
	t.Cleanup(func() { runItem = g0a.RunItem })
	var in g0a.EvidenceInput
	fixture := evidence
	evidence = func(i g0a.EvidenceInput) (runjson.Run, error) {
		in = i
		return fixture(i)
	}
	run2("variant", "-case", "T1", "-variant", "200ms", "-out", filepath.Join(t.TempDir(), "run"), "-oracle", oracleFile, "-nftclock", bin)
	if want := fmt.Sprintf("%x", sha256.Sum256([]byte("static binary"))); in.Tools["nftclock"] != want {
		t.Errorf("tools %v; want nftclock %s", in.Tools, want)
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

// A NAT item's run.json is recorded with the caller behind its NAT.
func TestVariantNAT(t *testing.T) {
	fakeRun(t, nil, func() {})
	oracleFile, _ := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	runItem = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, _ g0a.Call, _ g0a.Bins, _, _ string, _ uint64, _ runjson.Purpose, _ g0a.Tone) (g0a.Session, error) {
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
	run2("variant", "-case", "N02", "-variant", "rewrite", "-out", filepath.Join(t.TempDir(), "run"), "-oracle", oracleFile)
	ua, err := in.Topology.UA("ua-a")
	if in.NAT == nil || in.NAT.Mode != "rewrite" || in.NAT.Outside.String() != "10.77.10.21" || err != nil || ua.IP.String() != "10.77.11.21" {
		t.Errorf("evidence of N02 rewrite: NAT %+v, ua-a %+v (%v); want ua-a at 10.77.11.21 behind a rewriting NAT at 10.77.10.21", in.NAT, ua, err)
	}
}

func TestVariantNotJudged(t *testing.T) {
	fakeRun(t, nil, func() {})
	oracleFile, _ := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	runItem = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, _ g0a.Call, _ g0a.Bins, _, _ string, _ uint64, _ runjson.Purpose, _ g0a.Tone) (g0a.Session, error) {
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
	runItem = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, _ g0a.Call, _ g0a.Bins, _, _ string, _ uint64, _ runjson.Purpose, _ g0a.Tone) (g0a.Session, error) {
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
	runItem = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, _ g0a.Call, b g0a.Bins, _, _ string, _ uint64, _ runjson.Purpose, _ g0a.Tone) (g0a.Session, error) {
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

// TestVariantQuery gives a baseline run ngquery and a calibration run
// none: the approved calibration batch ran without the query.
func TestVariantQuery(t *testing.T) {
	fakeRun(t, nil, func() {})
	oracleFile, _ := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	var ngquery string
	runItem = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, _ g0a.Call, b g0a.Bins, _, _ string, _ uint64, _ runjson.Purpose, _ g0a.Tone) (g0a.Session, error) {
		ngquery = b.Ngquery
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return g0a.Session{}, err
		}
		return g0a.Session{}, os.WriteFile(filepath.Join(dir, g0a.RunIDFile), []byte(runID+"\n"), 0o644)
	}
	t.Cleanup(func() { runItem = g0a.RunItem })
	want, _ := filepath.Abs("bin/nq")
	for _, tc := range []struct {
		purpose, want string
	}{{"baseline", want}, {"calibration", ""}} {
		ngquery = "unset"
		run2("variant", "-case", "M01", "-out", filepath.Join(t.TempDir(), "run"), "-oracle", oracleFile, "-purpose", tc.purpose, "-ngquery", "bin/nq")
		if ngquery != tc.want {
			t.Errorf("%s: ngquery %q, want %q", tc.purpose, ngquery, tc.want)
		}
	}
}

func TestVariantT2JBDelay(t *testing.T) {
	fakeRun(t, nil, func() {})
	oracleFile, want := toneOracle(t)
	t2File, _ := filepath.Abs("../../runjson/testdata/g0a-t2.json")
	stop := []runjson.Injection{{ID: "stop", Kind: "stop-relay", Observer: "pidwatch"}}
	runItem = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, _ g0a.Call, _ g0a.Bins, _, _ string, _ uint64, _ runjson.Purpose, _ g0a.Tone) (g0a.Session, error) {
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
	var tone g0a.Tone
	measureJBDelay = func(_ string, _ g0a.Call, in []runjson.Injection, _ uint64, tn g0a.Tone) runjson.JBDelay {
		measured, tone = in, tn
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
	if tone != want {
		t.Errorf("measured with tone %+v, want the oracle's %+v", tone, want)
	}
}

// TestVariantNoStop writes the run.json of a run whose stop is never
// observed, of T3 no-stop or of a calibration of M20 stop-relay: runjson
// refuses it without a judgment of the stop.
func TestVariantNoStop(t *testing.T) {
	fakeRun(t, nil, func() {})
	oracleFile, _ := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	params, _, err := oracle.Load(oracleFile)
	if err != nil {
		t.Fatal(err)
	}
	noStop, _ := filepath.Abs("../../runjson/testdata/g0a-t3-no-stop.json")
	runItem = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, _ g0a.Call, _ g0a.Bins, _, _ string, _ uint64, _ runjson.Purpose, _ g0a.Tone) (g0a.Session, error) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return g0a.Session{}, err
		}
		return g0a.Session{}, os.WriteFile(filepath.Join(dir, g0a.RunIDFile), []byte(runID+"\n"), 0o644)
	}
	why := "observation-requirement/injection-event: the relay did not exit: it ran and forwarded until the BYE"
	var judged offline.Input
	unobserved = func(in offline.Input, r runjson.Run) ([]judge.Judgment, error) {
		judged = in
		var js []judge.Judgment
		for i, d := range r.Directions {
			js = append(js, judge.Judgment{ID: fmt.Sprintf("injection-preconditions-%d", i+1), Kind: judge.InjectionPreconditions,
				Direction: judge.Direction{CallID: d.CallID, From: string(d.From), To: string(d.To)},
				Result:    judge.InjectionInvalid, Reasons: []string{why}, Evidence: []string{"stop"}})
		}
		return js, nil
	}
	// The record of the fixture, with what Evidence takes from its input.
	evidence = func(in g0a.EvidenceInput) (runjson.Run, error) {
		f, err := os.Open(noStop)
		if err != nil {
			return runjson.Run{}, err
		}
		defer func() { _ = f.Close() }()
		r, err := runjson.Decode(f)
		r.CaseID, r.Variant, r.Purpose, r.OracleSHA256 = in.CaseID, runjson.Variant(in.Variant), in.Purpose, in.OracleSHA256
		r.Outcome, r.Calibration, r.Judgments = in.Outcome, in.Calibration, nil
		for _, j := range in.Judgments {
			r.Judgments = append(r.Judgments, g0a.Judgment(j))
		}
		if in.Judgments == nil {
			r.Files = slices.DeleteFunc(r.Files, func(f runjson.File) bool { return f.Kind == "analysis" })
		}
		return r, err
	}
	t.Cleanup(func() { runItem, unobserved = g0a.RunItem, offline.Unobserved })
	for _, tc := range []struct {
		args []string
		// The outcome's reasons; nil for a calibration run, which has no
		// outcome.
		reasons []runjson.Reason
	}{
		{[]string{"-case", "T3", "-variant", "no-stop"}, []runjson.Reason{"execution/not-judged: g0run does not judge runs", runjson.Reason(why)}},
		{[]string{"-case", "M20", "-variant", "stop-relay", "-purpose", "calibration"}, nil},
	} {
		out := filepath.Join(t.TempDir(), "run")
		if code, _, stderr := run2(append(append([]string{"variant"}, tc.args...), "-out", out, "-oracle", oracleFile)...); code != 0 {
			t.Fatalf("%v: exit %d, stderr %q", tc.args, code, stderr)
		}
		f, err := os.Open(filepath.Join(out, "run.json"))
		if err != nil {
			t.Fatal(err)
		}
		r, err := runjson.Decode(f)
		_ = f.Close()
		if err != nil || len(r.Judgments) != 2 {
			t.Errorf("%v: run.json judgments %+v (%v); want both directions'", tc.args, r.Judgments, err)
		}
		cal := runjson.Calibration{ExcludedReason: "execution/not-judged: g0run does not measure runs"}
		if tc.reasons == nil && (r.Outcome != nil || r.Calibration == nil || *r.Calibration != cal) {
			t.Errorf("%v: run.json outcome %+v, calibration %+v; want no outcome and %+v", tc.args, r.Outcome, r.Calibration, cal)
		}
		if tc.reasons != nil && (r.Outcome == nil || r.Outcome.Holds || !slices.Equal(r.Outcome.Reasons, tc.reasons)) {
			t.Errorf("%v: run.json outcome %+v; want reasons %q, not holding", tc.args, r.Outcome, tc.reasons)
		}
		if _, err := os.Stat(filepath.Join(out, "analysis.json")); err != nil || judged.Dir != out || !slices.Equal(judged.Points, offline.G0aPoints) {
			t.Errorf("%v: analysis.json: %v; judged %s at %v, want %s at the bridge", tc.args, err, judged.Dir, judged.Points, out)
		}
		if !reflect.DeepEqual(judged.Oracle, params) {
			t.Errorf("%v: judged with an oracle of revision %d and %d batches; want -oracle's", tc.args, judged.Oracle.Revision, len(judged.Oracle.Batches))
		}
		if !reflect.DeepEqual(judged.Topology, topology.G0a()) {
			t.Errorf("%v: judged on topology %+v; want G0a's", tc.args, judged.Topology)
		}
	}
}

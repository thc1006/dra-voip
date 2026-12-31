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

package main

import (
	"bytes"
	"context"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// fakeLab replaces the run: it records the run context and writes the
// gates and verdict the way RunM01 does, failing the given part.
func fakeLab(t *testing.T, failPart string) *g0b.RunContext {
	t.Setenv("HOME", t.TempDir())
	var got g0b.RunContext
	old, oldDeps := runLab, labDeps
	t.Cleanup(func() { runLab, labDeps = old, oldDeps })
	labDeps = defaultDeps
	runLab = func(_ context.Context, d g0b.Deps, rc g0b.RunContext, _ g0a.Call) (g0b.Session, error) {
		got = rc
		s := g0b.Session{RunID: rc.RunID, Dir: rc.Dir, Smoke: []g0a.Check{{Name: "call confirmed"}}, Item: rc.Item}
		s.Verdict = lab.FinalVerdict{Schema: lab.VerdictSchema, RunID: rc.RunID, OK: failPart == ""}
		for _, p := range lab.VerdictParts {
			vp := lab.VerdictPart{Name: p, OK: p != failPart}
			if !vp.OK {
				vp.Reasons = []string{"environment-assumption/kernel-taint: taint bits 512 set during the run"}
			}
			s.Verdict.Parts = append(s.Verdict.Parts, vp)
		}
		g := lab.GatesRecord{Schema: lab.GatesSchema, RunID: rc.RunID, Names: lab.GateNames, VMs: rc.Sets.Clock,
			Gates: g0b.Outcomes(lab.GateNames[:4], nil)}
		if err := os.MkdirAll(filepath.Join(rc.Dir, "lab"), 0o700); err != nil {
			t.Fatal(err)
		}
		return s, lab.WriteRecord(filepath.Join(rc.Dir, "lab", "gates.json"), g)
	}
	return &got
}

func TestLabM01Usage(t *testing.T) {
	for _, args := range [][]string{
		{"lab"}, {"lab", "m01", "-out", "x"}, {"lab", "m01", "-state", "s"},
		{"lab", "m01", "-state", "s", "-out", "x", "-run-id", "20261207T120000Z-XYZ1"},
		{"lab", "m01", "-state", "s", "-out", "x", "extra"},
		{"lab", "m01", "-state", "s", "-out", "x", "-worker-c", "f"},
		{"lab", "m01", "-state", "s", "-out", "x", "-g2cfg-to", "f"},
		{"lab", "m01", "-state", "s", "-out", "x", "-g2", "d", "-g2cfg-from", "f", "-g2cfg-to", "f"},
		{"lab", "variant", "-case", "M01", "-purpose", "check", "-oracle", "f", "-state", "s", "-out", "x", "-reverted", "f"},
	} {
		var stderr bytes.Buffer
		if code := run(args, &bytes.Buffer{}, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage: g0run lab m01") {
			t.Errorf("%q: exit %d, %s", args, code, stderr.String())
		}
	}
}

func TestLabReverted(t *testing.T) {
	got := fakeLab(t, "")
	args := []string{"lab", "m01", "-state", t.TempDir(), "-out", filepath.Join(t.TempDir(), "run"), "-reverted", "revert.json"}
	if code := run(args, &bytes.Buffer{}, &bytes.Buffer{}); code != 0 || got.Reverted != "revert.json" {
		t.Errorf("exit %d, Reverted %q, want 0 and revert.json", code, got.Reverted)
	}
}

func TestLabVariant(t *testing.T) {
	got := fakeLab(t, "")
	file := filepath.Join("..", "..", "oracle", "testdata", "oracle-v1.json")
	sum, err := lab.FileSHA256(file)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "run")
	var stdout bytes.Buffer
	args := []string{"lab", "variant", "-case", "selftest", "-variant", "2", "-purpose", "check", "-oracle", file, "-seed", "5", "-state", t.TempDir(), "-out", out}
	if code := run(args, &stdout, &bytes.Buffer{}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if it := got.Item; it == nil || it.CaseID != "selftest" || it.Variant != "2" || it.Declared != "fail" || it.Seed != 5 || it.OracleSHA256 != sum || it.Purpose != "check" {
		t.Errorf("item %+v", got.Item)
	}
	b, err := os.ReadFile(filepath.Join(out, "checks.txt"))
	if err != nil || !bytes.Equal(b, stdout.Bytes()) || !strings.HasPrefix(string(b), "G0b selftest 2 check run ") {
		t.Errorf("checks.txt %q, %v", b, err)
	}
}

// M01 runs as an item for each purpose, which the run records.
func TestLabVariantM01(t *testing.T) {
	got := fakeLab(t, "")
	file := filepath.Join("..", "..", "oracle", "testdata", "oracle-v1.json")
	for _, p := range []string{"baseline", "check", "calibration"} {
		var stdout bytes.Buffer
		args := []string{"lab", "variant", "-case", "M01", "-purpose", p, "-oracle", file, "-seed", "5", "-state", t.TempDir(), "-out", filepath.Join(t.TempDir(), "run")}
		if code := run(args, &stdout, &bytes.Buffer{}); code != 0 {
			t.Fatalf("%s: exit %d", p, code)
		}
		if it := got.Item; it == nil || it.CaseID != "M01" || it.Seed != 5 || it.Purpose != runjson.Purpose(p) {
			t.Errorf("%s: item %+v", p, got.Item)
		}
		if want := "G0b M01  " + p + " run "; !strings.HasPrefix(stdout.String(), want) {
			t.Errorf("%s: checks.txt %q, want prefix %q", p, stdout.String(), want)
		}
	}
}

// The M20 injections run as robustness runs.
func TestLabVariantRobustness(t *testing.T) {
	got := fakeLab(t, "")
	file := filepath.Join("..", "..", "oracle", "testdata", "oracle-v1.json")
	for _, v := range []string{"port-block", "stop-relay"} {
		args := []string{"lab", "variant", "-case", "M20", "-variant", v, "-purpose", "robustness", "-oracle", file,
			"-state", t.TempDir(), "-out", filepath.Join(t.TempDir(), "run")}
		if code := run(args, &bytes.Buffer{}, &bytes.Buffer{}); code != 0 {
			t.Fatalf("%s: exit %d", v, code)
		}
		if it := got.Item; it == nil || it.CaseID != "M20" || it.Variant != v || it.Purpose != "robustness" {
			t.Errorf("%s: item %+v", v, got.Item)
		}
	}
}

// Crosstalk same-relay routes ua-c, like ua-a, through relay-1.
func TestLabVariantSameRelay(t *testing.T) {
	fakeLab(t, "")
	fake := runLab
	sets := map[string]int{}
	runLab = func(ctx context.Context, d g0b.Deps, rc g0b.RunContext, c g0a.Call) (g0b.Session, error) {
		sets[rc.Item.Variant] = d.Topology.Sets["ua-c"]
		return fake(ctx, d, rc, c)
	}
	file := filepath.Join("..", "..", "oracle", "testdata", "oracle-v1.json")
	for _, v := range []string{"different-relay", "same-relay"} {
		args := []string{"lab", "variant", "-case", "crosstalk", "-variant", v, "-purpose", "check", "-oracle", file,
			"-state", t.TempDir(), "-out", filepath.Join(t.TempDir(), "run")}
		if code := run(args, &bytes.Buffer{}, &bytes.Buffer{}); code != 0 {
			t.Fatalf("%s: exit %d", v, code)
		}
	}
	if want := map[string]int{"different-relay": 2, "same-relay": 1}; !maps.Equal(sets, want) {
		t.Errorf("ua-c's relay set by variant %v, want %v", sets, want)
	}
}

func TestLabVariantUsage(t *testing.T) {
	fakeLab(t, "")
	for _, args := range [][]string{
		{"lab", "variant", "-case", "selftest", "-variant", "9", "-purpose", "check", "-oracle", "f", "-state", "s", "-out", "x"},
		{"lab", "variant", "-case", "T2", "-purpose", "check", "-oracle", "f", "-state", "s", "-out", "x"},
		{"lab", "variant", "-case", "selftest", "-variant", "1", "-purpose", "check", "-state", "s", "-out", "x"},
		{"lab", "variant", "-case", "selftest", "-variant", "1", "-oracle", "f", "-state", "s", "-out", "x"},
		{"lab", "variant", "-case", "selftest", "-variant", "1", "-purpose", "formal", "-oracle", "f", "-state", "s", "-out", "x"},
		{"lab", "variant", "-case", "M20", "-variant", "wrong-advertised-ip", "-purpose", "robustness", "-oracle", "f", "-state", "s", "-out", "x"},
		{"lab", "variant", "-case", "X01", "-variant", "first", "-purpose", "check", "-oracle", "f", "-state", "s", "-out", "x"},
	} {
		var stderr bytes.Buffer
		if code := run(args, &bytes.Buffer{}, &stderr); code != 2 || !strings.Contains(stderr.String(), "g0run lab variant -case C") {
			t.Errorf("%q: exit %d, %s", args, code, stderr.String())
		}
	}
}

func TestLabM01RunID(t *testing.T) {
	got := fakeLab(t, "")
	calls := 0
	old := newRunID
	newRunID = func() string { calls++; return "20261207T120000Z-000" + string(rune('0'+calls)) }
	t.Cleanup(func() { newRunID = old })
	out := filepath.Join(t.TempDir(), "run")
	if code := run([]string{"lab", "m01", "-state", t.TempDir(), "-out", out}, &bytes.Buffer{}, &bytes.Buffer{}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if calls != 1 || got.RunID != "20261207T120000Z-0001" || got.Dir != out || len(got.Sets.Clock) != 2 {
		t.Errorf("%d IDs made; run context %+v", calls, got)
	}
	out = filepath.Join(t.TempDir(), "run")
	run([]string{"lab", "m01", "-state", t.TempDir(), "-out", out, "-run-id", "20261207T130000Z-abcd"}, &bytes.Buffer{}, &bytes.Buffer{})
	if calls != 1 || got.RunID != "20261207T130000Z-abcd" {
		t.Errorf("-run-id: %d IDs made, run %s", calls, got.RunID)
	}
}

func TestLabM01ExitCodes(t *testing.T) {
	for _, part := range append([]string{""}, lab.VerdictParts...) {
		fakeLab(t, part)
		var stdout bytes.Buffer
		out := filepath.Join(t.TempDir(), "run")
		code := run([]string{"lab", "m01", "-state", t.TempDir(), "-out", out}, &stdout, &bytes.Buffer{})
		if want := map[bool]int{true: 0, false: 1}[part == ""]; code != want {
			t.Errorf("part %q failed: exit %d, want %d", part, code, want)
		}
		b, err := os.ReadFile(filepath.Join(out, "smoke.txt"))
		if err != nil || !bytes.Equal(b, stdout.Bytes()) || !strings.HasPrefix(string(b), "G0b M01 run ") ||
			!strings.Contains(string(b), "not a design 8.1 verdict") || !strings.Contains(string(b), "ok gate lab-build") ||
			!strings.Contains(string(b), "ok call confirmed") {
			t.Errorf("smoke.txt %q, %v", b, err)
		}
		if part != "" && !strings.Contains(string(b), "failed part "+part+": [environment-assumption/kernel-taint") {
			t.Errorf("smoke.txt lacks the failed part %s: %s", part, b)
		}
	}
}

func TestLabM01Locked(t *testing.T) {
	fakeLab(t, "")
	state := t.TempDir()
	out := filepath.Join(t.TempDir(), "run")
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".dra-voip-lab.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	// fd 2 is not the lab lock.
	if code := run([]string{"lab", "m01", "-state", state, "-out", out, "-lock-fd", "2"}, &bytes.Buffer{}, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "not the lab lock") {
		t.Errorf("exit %d, %s", code, stderr.String())
	}
}

func TestLabM01Signals(t *testing.T) {
	sig := make(chan os.Signal, 2)
	ctx, stop := cancelOnSignals(context.Background(), sig)
	defer stop()
	sig <- syscall.SIGHUP
	<-ctx.Done()
	sig <- syscall.SIGINT
	select {
	case <-g0b.Abort(ctx):
	case <-time.After(5 * time.Second):
		t.Fatal("a second signal did not abort the teardown")
	}
}

func TestLabM01LockHeld(t *testing.T) {
	got := fakeLab(t, "")
	lock, err := labctl.Lock("up", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	var stderr bytes.Buffer
	code := run([]string{"lab", "m01", "-state", t.TempDir(), "-out", filepath.Join(t.TempDir(), "run")}, &bytes.Buffer{}, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "the lab is locked") || got.RunID != "" {
		t.Errorf("exit %d, %s; ran %+v", code, stderr.String(), *got)
	}
}

func TestLabM01RelativeState(t *testing.T) {
	var state string
	fakeLab(t, "")
	fake := runLab
	runLab = func(ctx context.Context, d g0b.Deps, rc g0b.RunContext, c g0a.Call) (g0b.Session, error) {
		state = d.StateDir
		return fake(ctx, d, rc, c)
	}
	t.Chdir(t.TempDir())
	if err := os.Mkdir("state", 0o700); err != nil {
		t.Fatal(err)
	}
	code := run([]string{"lab", "m01", "-state", "state", "-out", "run"}, &bytes.Buffer{}, &bytes.Buffer{})
	if code != 0 || !filepath.IsAbs(state) {
		t.Errorf("exit %d, state directory %q; want an absolute path, as the ssh key's must be", code, state)
	}
}

func TestLabM01Commits(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	for _, tc := range []struct {
		version string
		want    runjson.Commits
	}{
		{"commit " + sum + "\ndirty false\ndescribe v0.1.0\n", runjson.Commits{Test: runjson.Commit(sum), Analyzer: runjson.Commit(sum)}},
		{"commit " + sum + "\ndirty true\ndescribe v0.1.0-dirty\n", runjson.Commits{Test: runjson.Commit(sum), Analyzer: runjson.Commit(sum), TestDirty: true}},
	} {
		if got := commitsOf(tc.version); got != tc.want {
			t.Errorf("%q: got %+v, want %+v", tc.version, got, tc.want)
		}
	}
	// A test binary is not linked with a commit.
	if c := defaultDeps(t.TempDir()).Commits; c.Test != "unknown" || c.Analyzer != "unknown" {
		t.Errorf("commits of a binary without one: %+v", c)
	}
}

// X01 is no baseline item; on the G2 path lab variant runs it as a check
// or a formal run.
func TestLabVariantX01(t *testing.T) {
	a, err := parseLab([]string{"variant", "-case", "X01", "-variant", "second", "-purpose", "check", "-oracle", "f", "-state", "s", "-out", "o", "-g2", "g"})
	if err != nil || a.item == nil || a.item.CaseID != "X01" || a.item.Variant != "second" || a.item.Declared != "pass" {
		t.Errorf("parseLab() = %+v, %v; want X01 second, declared pass", a.item, err)
	}
	a, err = parseLab([]string{"variant", "-case", "X01", "-variant", "first", "-purpose", "formal", "-oracle", "f", "-state", "s", "-out", "o", "-g2", "g",
		"-plan", "p", "-attempt", "2", "-netem-delay-ms", "150", "-netem-jitter-ms", "70"})
	if err != nil || a.item == nil || a.item.Purpose != "formal" || a.item.Attempt != 2 {
		t.Errorf("parseLab(-purpose formal) = %+v, %v; want attempt 2 of X01 first", a.item, err)
	}
	for _, p := range []string{"baseline", "calibration", "robustness"} {
		_, err := parseLab([]string{"variant", "-case", "X01", "-variant", "second", "-purpose", p, "-oracle", "f", "-state", "s", "-out", "o", "-g2", "g"})
		if err == nil || !strings.Contains(err.Error(), "runs only with -purpose check or formal") {
			t.Errorf("parseLab(-purpose %s) error %v, want X01 refused", p, err)
		}
	}
}

// Nor is M15-P2, which runs as X01 does.
func TestLabVariantM15P2(t *testing.T) {
	args := []string{"variant", "-case", "M15-P2", "-variant", "update", "-oracle", "f", "-state", "s", "-out", "o", "-purpose"}
	a, err := parseLab(append(slices.Clone(args), "check", "-g2", "g"))
	if err != nil || a.item == nil || a.item.CaseID != "M15-P2" || a.item.Declared != "pass" {
		t.Errorf("parseLab() = %+v, %v; want M15-P2 update, declared pass", a.item, err)
	}
	formal := "formal -g2 g -plan p -series 2 -attempt 3 -netem-delay-ms 150 -netem-jitter-ms 70"
	a, err = parseLab(append(slices.Clone(args), strings.Fields(formal)...))
	if err != nil || a.item == nil || a.item.Purpose != "formal" || a.item.Series != 2 || a.item.Attempt != 3 || *a.item.Netem != (lab.Netem{DelayMs: 150, JitterMs: 70}) || a.plan != "p" {
		t.Errorf("parseLab(-purpose %s) = %+v, %v; want attempt 3 of series 2 under its netem", formal, a.item, err)
	}
	for _, tc := range []struct{ more, why string }{
		{"check", "M15-P2 needs -g2"},
		{"formal -plan p", "M15-P2 needs -g2"},
		{"formal -g2 g -netem-jitter-ms 70", "-purpose formal needs -g2 and -plan"},
		{"formal -g2 g -plan p", "needs -netem-delay-ms 150 and -netem-jitter-ms 70"},
		{"formal -g2 g -plan p -netem-delay-ms 1 -netem-jitter-ms 0", "needs -netem-delay-ms 150 and -netem-jitter-ms 70"},
		{"formal -g2 g -plan p -netem-delay-ms 100 -netem-jitter-ms 70", "needs -netem-delay-ms 150 and -netem-jitter-ms 70"},
		{"formal -g2 g -plan p -netem-jitter-ms 20", "needs -netem-delay-ms 150 and -netem-jitter-ms 70"},
		{"check -g2 g -plan p", "-plan, -series and -attempt are for -purpose formal"},
		{"baseline -g2 g", "M15-P2 runs only with -purpose check or formal"},
		{"calibration -g2 g", "M15-P2 runs only with -purpose check or formal"},
		{"robustness -g2 g", "M15-P2 runs only with -purpose check or formal"},
	} {
		if _, err := parseLab(append(slices.Clone(args), strings.Fields(tc.more)...)); err == nil || !strings.Contains(err.Error(), tc.why) {
			t.Errorf("parseLab(-purpose %s) error %v, want %q", tc.more, err, tc.why)
		}
	}
}

// These items run in the lab only formally, on the G2 path.
func TestLabVariantFormalOnly(t *testing.T) {
	for id, variant := range map[string]string{"N01": "preserve", "N02": "return-dropped", "M04": "main", "M10": "sigterm", "M11": "", "M16": "", "M17": "replaced", "M19": "dtls", "NG05": "", "NG11": "tombstone", "NG15": "dtls", "F05": "replay", "M01-DTLS": ""} {
		testFormalOnly(t, id, variant)
	}
}

func testFormalOnly(t *testing.T, id, variant string) {
	args := func(purpose string, more ...string) []string {
		if id == "M10" || id == "M11" {
			more = append(more, "-ready", "r")
		}
		return append([]string{"variant", "-case", id, "-variant", variant, "-purpose", purpose, "-oracle", "f", "-state", "s", "-out", "o"}, more...)
	}
	otherNetem := ""
	if id == "M19" || id == "NG15" {
		otherNetem = "-case " + id + " -purpose formal needs -netem-delay-ms 150 and -netem-jitter-ms 70"
	}
	for _, tc := range []struct {
		args []string
		why  string
	}{
		{args("formal", "-g2", "g", "-plan", "p", "-netem-delay-ms", "150", "-netem-jitter-ms", "70"), ""},
		{args("formal", "-g2", "g", "-plan", "p", "-netem-delay-ms", "20", "-netem-jitter-ms", "0"), otherNetem},
		{args("formal", "-plan", "p"), "-purpose formal needs -g2 and -plan"},
		{args("check", "-g2", "g"), "-case " + id + " runs only with -purpose formal"},
		{args("baseline", "-g2", "g"), "-case " + id + " runs only with -purpose formal"},
	} {
		a, err := parseLab(tc.args)
		if tc.why == "" && (err != nil || a.item == nil || a.item.CaseID != id) || tc.why != "" && (err == nil || !strings.Contains(err.Error(), tc.why)) {
			t.Errorf("parseLab(%q) = %+v, %v; want %q", tc.args, a.item, err, tc.why)
		}
	}
}

// Only M10 and M11 wait for their driver, and they always do.
func TestLabVariantReady(t *testing.T) {
	for _, tc := range []struct{ id, variant, ready, why string }{
		{"M10", "planned", "r", ""},
		{"M11", "", "r", ""},
		{"M10", "planned", "", "needs -ready"},
		{"M11", "", "", "needs -ready"},
		{"M16", "", "r", "needs -ready"},
	} {
		a, err := parseLab([]string{"variant", "-case", tc.id, "-variant", tc.variant, "-purpose", "formal", "-g2", "g", "-plan", "p", "-oracle", "f",
			"-netem-delay-ms", "150", "-netem-jitter-ms", "70", "-ready", tc.ready, "-state", "s", "-out", "o"})
		if tc.why == "" && (err != nil || a.item.Ready != tc.ready) || tc.why != "" && (err == nil || !strings.Contains(err.Error(), tc.why)) {
			t.Errorf("%s -ready %q: %+v, %v; want %q", tc.id, tc.ready, a.item, err, tc.why)
		}
	}
}

// labctl rebuild holds the gates of the M01 it starts to the lab's UA
// VMs, in inventory order, as the clock VMs; they must be those of the
// call g0run makes when no flag names one.
func TestLabM01ClockVMsAreUAVMs(t *testing.T) {
	a, err := parseLab([]string{"m01", "-state", "s", "-out", "o"})
	if err != nil {
		t.Fatal(err)
	}
	sets, err := g0b.MachineSets(lab.G0b(), topology.G0b(), a.call, nil)
	if err != nil {
		t.Fatal(err)
	}
	var uaVMs []string
	for _, v := range lab.G0b().VMs {
		if v.Role == lab.RoleUA {
			uaVMs = append(uaVMs, v.Name)
		}
	}
	if !slices.Equal(sets.Clock, uaVMs) {
		t.Errorf("the clock VMs of the default call are %v, the lab's UA VMs %v", sets.Clock, uaVMs)
	}
}

func TestLabM01G2(t *testing.T) {
	rc := fakeLab(t, "")
	var got g0b.Deps
	run0 := runLab
	runLab = func(ctx context.Context, d g0b.Deps, rc g0b.RunContext, c g0a.Call) (g0b.Session, error) {
		got = d
		return run0(ctx, d, rc, c)
	}
	g2dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(g2dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("endpointownerships.json", `{"items": [{"spec": {"blocks": [{"name": "b0", "advertisedIP": "10.77.0.12", "mediaFirst": 1024,
		"mediaLast": 1087, "gateIngress": {"port": 16400}, "kamailioSetID": 1000}, {"name": "b1", "advertisedIP": "10.77.0.11",
		"mediaFirst": 2048, "mediaLast": 2111, "gateIngress": {"port": 16500}, "kamailioSetID": 1001}]}}]}`)
	write("relayepochs.json", `{"items": [{"spec": {"block": "b0"}}, {"spec": {"block": "b1"}}]}`)
	args := []string{"lab", "m01", "-state", t.TempDir(), "-out", filepath.Join(t.TempDir(), "run"), "-g2", g2dir, "-g2-mark", "g2path-7"}
	var stderr bytes.Buffer
	if code := run(args, &bytes.Buffer{}, &stderr); code != 1 || !strings.Contains(stderr.String(), "images-cp.txt") {
		t.Errorf("without the stage's image lists: exit %d, %s", code, stderr.String())
	}
	write("images-cp.txt", "localhost/dra-voip/postgres:17 sha256:1\n")
	write("images-worker-a.txt", "localhost/dra-voip/voip-relay:1 sha256:2\n")
	write("images-worker-b.txt", "localhost/dra-voip/voip-relay:1 sha256:2\n")
	args[5] = filepath.Join(t.TempDir(), "run")
	if code := run(args, &bytes.Buffer{}, &bytes.Buffer{}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	want := []topology.Relay{{Host: topology.Host{Name: "relay-2", IP: netip.MustParseAddr("10.77.0.12")}, SetID: 1000, NGPort: 16400, MediaMin: 1024, MediaMax: 1087},
		{Host: topology.Host{Name: "relay-1", IP: netip.MustParseAddr("10.77.0.11")}, SetID: 1001, NGPort: 16500, MediaMin: 2048, MediaMax: 2111}}
	if !got.G2 || got.G2Mark != "g2path-7" || !slices.Equal(got.Topology.Relays, want) || got.Topology.Sets["ua-a"] != 1001 {
		t.Errorf("deps G2 %v, relays %+v; want true and %+v", got.G2, got.Topology.Relays, want)
	}
	if want := []string{"localhost/dra-voip/postgres@sha256:1", "localhost/dra-voip/voip-relay@sha256:2"}; !slices.Equal(got.G2Images, want) {
		t.Errorf("deps G2Images %q, want %q", got.G2Images, want)
	}
	for flag, cfg := range map[string]*string{"-g2cfg-from": &rc.G2CfgFrom, "-g2cfg-to": &rc.G2CfgTo} {
		args[5] = filepath.Join(t.TempDir(), "run")
		if code := run(append(slices.Clone(args), flag, "old.cfg"), &bytes.Buffer{}, &bytes.Buffer{}); code != 0 || *cfg != "old.cfg" || rc.G2CfgFrom+rc.G2CfgTo != "old.cfg" {
			t.Errorf("%s: exit %d, from %q to %q, want old.cfg", flag, code, rc.G2CfgFrom, rc.G2CfgTo)
		}
	}
	// A retired block's relay is one only while its Pod is listed.
	write("endpointownerships.json", `{"items": [{"spec": {"blocks": [
		{"name": "b0", "advertisedIP": "10.77.0.11", "mediaFirst": 1024, "mediaLast": 1087, "gateIngress": {"port": 16400}, "kamailioSetID": 1000, "retired": true},
		{"name": "b1", "advertisedIP": "10.77.0.11", "mediaFirst": 2048, "mediaLast": 2111, "gateIngress": {"port": 16500}, "kamailioSetID": 1001}]}}]}`)
	write("relayepochs.json", `{"items": [{"spec": {"block": "b0", "podUID": "p0"}}, {"spec": {"block": "b1", "podUID": "p1"}}]}`)
	for _, tc := range []struct {
		pods string
		sets []int
	}{
		{"", []int{1000, 1001}},
		{`{"items": [{"metadata": {"uid": "p0"}}, {"metadata": {"uid": "p1"}}]}`, []int{1000, 1001}},
		{`{"items": [{"metadata": {"uid": "p1"}}]}`, []int{1001}},
	} {
		if tc.pods != "" {
			write("relaypods.json", tc.pods)
		}
		args[5] = filepath.Join(t.TempDir(), "run")
		stderr.Reset()
		code := run(args, &bytes.Buffer{}, &stderr)
		var sets []int
		for _, r := range got.Topology.Relays {
			sets = append(sets, r.SetID)
		}
		if code != 0 || !slices.Equal(sets, tc.sets) {
			t.Errorf("relaypods.json %s: exit %d, %s, relays of sets %v, want %v", tc.pods, code, stderr.String(), sets, tc.sets)
		}
	}
	if err := os.Remove(filepath.Join(g2dir, "relaypods.json")); err != nil {
		t.Fatal(err)
	}
	// After D13's transfer b1 is worker-c's: the epoch of before is no relay.
	write("endpointownerships.json", `{"items": [{"spec": {"owners": [{"incarnation": 1}, {"incarnation": 2}], "blocks": [
		{"name": "b0", "advertisedIP": "10.77.0.11", "mediaFirst": 1024, "mediaLast": 1087, "gateIngress": {"port": 16400}, "kamailioSetID": 1000},
		{"name": "b1", "advertisedIP": "10.77.0.11", "mediaFirst": 2048, "mediaLast": 2111, "gateIngress": {"port": 16500}, "kamailioSetID": 1001}]}}]}`)
	write("relayepochs.json", `{"items": [{"spec": {"block": "b0", "incarnation": 1}}, {"spec": {"block": "b1", "incarnation": 2}}]}`)
	write("worker-c.json", `[{"name": "worker-c", "uuid": "u-c", "boot": {"release": "6.12"}}]`)
	args[5] = filepath.Join(t.TempDir(), "run")
	if code := run(append(slices.Clone(args), "-worker-c", filepath.Join(g2dir, "worker-c.json")), &bytes.Buffer{}, &stderr); code != 0 {
		t.Fatalf("-worker-c: exit %d, %s", code, stderr.String())
	}
	if vm, err := got.Lab.HostOf("relay-1"); !slices.Equal(got.Topology.Relays, want[1:]) || err != nil || vm.Name != "worker-c" ||
		len(got.Build.VMs) != 1 || got.Build.VMs[0].UUID != "u-c" {
		t.Errorf("-worker-c: relays %+v, relay-1 on %s (%v), build VMs %+v; want relay-1 of b1 on worker-c", got.Topology.Relays, vm.Name, err, got.Build.VMs)
	}
	write("worker-c.json", `[]`)
	if code := run(append(slices.Clone(args), "-worker-c", filepath.Join(g2dir, "worker-c.json")), &bytes.Buffer{}, &bytes.Buffer{}); code != 1 {
		t.Errorf("-worker-c with no record: exit %d, want 1", code)
	}
	write("relayepochs.json", `{"items": [{"spec": {"block": "b9"}}]}`)
	stderr.Reset()
	args[5] = filepath.Join(t.TempDir(), "run")
	if code := run(args, &bytes.Buffer{}, &stderr); code != 1 || !strings.Contains(stderr.String(), `block "b9"`) {
		t.Errorf("a RelayEpoch of no block: exit %d, %s", code, stderr.String())
	}
}

// A formal run on the G2 path is an attempt of its plan, under the netem
// of its flags.
func TestLabVariantFormal(t *testing.T) {
	got := fakeLab(t, "")
	dir := t.TempDir()
	for name, body := range map[string]string{
		"endpointownerships.json": `{"items": [{"spec": {"blocks": [{"name": "b0", "advertisedIP": "10.77.0.11", "mediaFirst": 1024,
			"mediaLast": 1087, "gateIngress": {"port": 16400}, "kamailioSetID": 1000}, {"name": "b1", "advertisedIP": "10.77.0.12",
			"mediaFirst": 2048, "mediaLast": 2111, "gateIngress": {"port": 16500}, "kamailioSetID": 1001}]}}]}`,
		"relayepochs.json":    `{"items": [{"spec": {"block": "b0"}}, {"spec": {"block": "b1"}}]}`,
		"images-cp.txt":       "",
		"images-worker-a.txt": "",
		"images-worker-b.txt": "",
		"plan.json":           `{"caseID": "M01"}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	plan := filepath.Join(dir, "plan.json")
	sum, err := lab.FileSHA256(plan)
	if err != nil {
		t.Fatal(err)
	}
	netem := []string{"-netem-delay-ms", "150", "-netem-jitter-ms", "70"}
	for _, tc := range []struct {
		name            string
		flags           []string
		code            int
		series, attempt int
	}{
		{"attempt 3", slices.Concat([]string{"-g2", dir, "-plan", plan, "-series", "2", "-attempt", "3"}, netem), 0, 2, 3},
		{"the first attempt", slices.Concat([]string{"-g2", dir, "-plan", plan}, netem), 0, 1, 1},
		{"no plan file", slices.Concat([]string{"-g2", dir, "-plan", filepath.Join(dir, "none")}, netem), 1, 0, 0},
		{"without -g2", slices.Concat([]string{"-plan", plan}, netem), 2, 0, 0},
		{"without -plan", slices.Concat([]string{"-g2", dir}, netem), 2, 0, 0},
		{"a stress run's netem", []string{"-g2", dir, "-plan", plan}, 2, 0, 0},
		{"attempt 4", slices.Concat([]string{"-g2", dir, "-plan", plan, "-attempt", "4"}, netem), 2, 0, 0},
		{"attempt 0", slices.Concat([]string{"-g2", dir, "-plan", plan, "-attempt", "0"}, netem), 2, 0, 0},
		{"series 0", slices.Concat([]string{"-g2", dir, "-plan", plan, "-series", "0"}, netem), 2, 0, 0},
	} {
		*got = g0b.RunContext{}
		args := slices.Concat([]string{"lab", "variant", "-case", "M01", "-purpose", "formal", "-oracle", filepath.Join("..", "..", "oracle", "testdata", "oracle-v1.json"),
			"-state", t.TempDir(), "-out", filepath.Join(t.TempDir(), "run")}, tc.flags)
		var stderr bytes.Buffer
		if code := run(args, &bytes.Buffer{}, &stderr); code != tc.code {
			t.Errorf("%s: exit %d, stderr %q; want %d", tc.name, code, &stderr, tc.code)
			continue
		}
		it := got.Item
		if tc.code == 0 && (it == nil || it.Purpose != "formal" || *it.Netem != (lab.Netem{DelayMs: 150, JitterMs: 70}) ||
			it.Series != tc.series || it.Attempt != tc.attempt || it.PlanSHA256 != sum) {
			t.Errorf("%s: item %+v, want series %d, attempt %d, plan %s", tc.name, it, tc.series, tc.attempt, sum)
		}
	}
	args := []string{"lab", "variant", "-case", "M01", "-purpose", "check", "-plan", plan, "-oracle", "f", "-state", "s", "-out", "x"}
	if code := run(args, &bytes.Buffer{}, &bytes.Buffer{}); code != 2 {
		t.Errorf("a check run with -plan: exit %d, want 2", code)
	}
}

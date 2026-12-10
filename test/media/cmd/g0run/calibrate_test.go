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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/suite"
)

const testOracle = "../../oracle/testdata/oracle-v1.json"

func calRun(variant string, present, transit, gap float64) calib.Run {
	lv := calib.Levels{PresentMin: present, PresentMax: 1, AbsentMin: 1e-12, AbsentMax: 1e-9}
	return calib.Run{
		Environment: "g0a-podman", Variant: variant, ToneAmplitude: 8192, TonePhases: 32, Included: true,
		Directions: []calib.Direction{{
			Key: "ua-a/relay-1/ua-b", TransitMaxMs: transit, PeerCells: []float64{present, 1, 1, 1},
			Cell: lv, Subwindow: lv, W0MinusBoundMs: new(4.0), LengthMinusDisconnectMs: new(-1.0),
			BracketWidthMaxMs: 10, AnchorGapMaxMs: gap,
		}},
	}
}

// calibrationRuns are two clean runs, a relay stop, a wrong advertised
// IP and blocks port-block runs, each with a negative window of 40
// silent cells.
func calibrationRuns(blocks int) []calib.Run {
	runs := []calib.Run{calRun("clean", 1e-3, 2, 40), calRun("clean", 1e-2, 4, 60)}
	stop := calRun("stop-relay", 1e-3, 1, 50)
	stop.Injection = &calib.Injection{PreCutMs: 10, WidthMs: 2, FinishedAtMinusEMaxMs: new(3.0)}
	wrongIP := calRun("wrong-advertised-ip", 1e-3, 2, 40)
	wrongIP.Directions[0] = calib.Direction{Key: "ua-a/relay-1/ua-b", SendErrorGapMaxMs: calib.Ms(judge.SendErrorPeriod) + 10}
	runs = append(runs, stop, wrongIP)
	for i := range blocks {
		block := calRun("port-block", 1e-3, 3, 90)
		block.Injection = &calib.Injection{PreCutMs: 18, WidthMs: 0.5 + float64(i)/100}
		for j := range 40 {
			block.Directions[0].NegativeCells = append(block.Directions[0].NegativeCells, calib.NegativeCell{FromMs: 1000 + 100*float64(j), Level: 1e-12})
		}
		runs = append(runs, block)
	}
	return runs
}

// calibrationSuite saves a calibration suite of runs in a new directory.
func calibrationSuite(t *testing.T, runs []calib.Run) string {
	t.Helper()
	_, sum, err := oracle.Load(testOracle)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	s := suite.Suite{ID: "s1", Environment: "g0a-podman", Purpose: "calibration", OracleSHA256: runjson.SHA256(sum)}
	for i, r := range runs {
		id := fmt.Sprint("run", i)
		if err := os.Mkdir(filepath.Join(dir, id), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := calib.WriteRun(filepath.Join(dir, id), r); err != nil {
			t.Fatal(err)
		}
		s.Runs = append(s.Runs, suite.Run{CaseID: "calibration", Variant: runjson.Variant(r.Variant), Attempt: 1, RunID: runjson.RunID(id)})
	}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCalibrateWritesTheSameCandidateTwice(t *testing.T) {
	dir := calibrationSuite(t, calibrationRuns(100))
	var files [2][]byte
	for i := range files {
		out := t.TempDir()
		var stderr bytes.Buffer
		if rc := run([]string{"calibrate", "-oracle", testOracle, "-suite", dir, "-out", out}, nil, &stderr); rc != 0 {
			t.Fatalf("calibrate = %d, stderr %s", rc, &stderr)
		}
		for _, name := range []string{calib.CandidateFile, calib.SummaryFile} {
			b, err := os.ReadFile(filepath.Join(out, name))
			if err != nil {
				t.Fatal(err)
			}
			files[i] = append(files[i], b...)
		}
	}
	if !bytes.Equal(files[0], files[1]) {
		t.Errorf("two calibrations of one suite wrote different bytes")
	}
}

func TestCalibrateStops(t *testing.T) {
	out := t.TempDir()
	for name, dir := range map[string]string{
		"port-block runs: none included": calibrationSuite(t, calibrationRuns(0)),
		"no included run":                calibrationSuite(t, nil),
	} {
		var stderr bytes.Buffer
		if rc := run([]string{"calibrate", "-oracle", testOracle, "-suite", dir, "-out", out}, nil, &stderr); rc != 1 || !strings.Contains(stderr.String(), name) {
			t.Errorf("calibrate = %d, stderr %q; want 1 and %q", rc, &stderr, name)
		}
	}
	if entries, _ := os.ReadDir(out); len(entries) > 0 {
		t.Errorf("a calibration that stopped wrote %d files", len(entries))
	}
}

func TestCalibrateRefusesABaselineSuite(t *testing.T) {
	dir := calibrationSuite(t, calibrationRuns(100))
	s, _ := suite.Load(dir)
	s.Purpose = "baseline"
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if rc := run([]string{"calibrate", "-oracle", testOracle, "-suite", dir, "-out", t.TempDir()}, nil, &stderr); rc != 1 || !strings.Contains(stderr.String(), "not calibration") {
		t.Errorf("calibrate of a baseline suite = %d, stderr %q; want 1", rc, &stderr)
	}
}

func TestCalibrateRefusesAnUnfinishedSuite(t *testing.T) {
	dir := calibrationSuite(t, calibrationRuns(100))
	s, _ := suite.Load(dir)
	s.Runs = append(s.Runs, suite.Run{CaseID: "T2", Attempt: 2})
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	var stderr bytes.Buffer
	if rc := run([]string{"calibrate", "-oracle", testOracle, "-suite", dir, "-out", out}, nil, &stderr); rc != 1 || !strings.Contains(stderr.String(), "T2 attempt 2") {
		t.Errorf("calibrate of an unfinished suite = %d, stderr %q; want 1 naming T2 attempt 2", rc, &stderr)
	}
	if entries, _ := os.ReadDir(out); len(entries) > 0 {
		t.Errorf("calibrate of an unfinished suite wrote %d files", len(entries))
	}
}

// TestCalibrateBase revises a base without the g0b batch, also when the
// base cites other source lines, and refuses a base whose tone, marker,
// grid or pjmedia value the runs were not measured with.
func TestCalibrateBase(t *testing.T) {
	dir := calibrationSuite(t, calibrationRuns(100))
	p, _, err := oracle.Load(testOracle)
	if err != nil {
		t.Fatal(err)
	}
	p.Batches, p.Changed = p.Batches[:1], []string{"top-level", "g0a-podman"}
	p.Pjmedia.FrameMs.Source = "another line"
	base := writeOracle(t, p)

	out := t.TempDir()
	var stderr bytes.Buffer
	if rc := run([]string{"calibrate", "-oracle", testOracle, "-base", base, "-suite", dir, "-out", out}, nil, &stderr); rc != 0 {
		t.Fatalf("calibrate = %d, stderr %s", rc, &stderr)
	}
	c, _, err := oracle.Load(filepath.Join(out, calib.CandidateFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Batches) != 1 || c.Batches[0].Name != "g0a-podman" || len(c.Changed) != 2 {
		t.Errorf("candidate has %d batches and changed %q, want the base's g0a-podman alone", len(c.Batches), c.Changed)
	}
	for name, edit := range map[string]func(*oracle.Params){
		"tone":    func(p *oracle.Params) { p.Tone.Amplitude = 4096 },
		"marker":  func(p *oracle.Params) { p.Marker.Offset = 1 },
		"grid":    func(p *oracle.Params) { p.Grid.SpillMs = 80 },
		"pjmedia": func(p *oracle.Params) { p.Pjmedia.JBMaxMs.Value = 400 },
	} {
		q := p
		edit(&q)
		stderr.Reset()
		if rc := run([]string{"calibrate", "-oracle", testOracle, "-base", writeOracle(t, q), "-suite", dir, "-out", t.TempDir()}, nil, &stderr); rc != 1 || !strings.Contains(stderr.String(), "another tone") {
			t.Errorf("calibrate with another %s = %d, stderr %q; want 1", name, rc, &stderr)
		}
	}
}

func writeOracle(t *testing.T, p oracle.Params) string {
	t.Helper()
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "oracle-v1.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestCalibrateSeed calibrates the seed, test/media/oracle-v1.json: every
// value it leaves to calibration is set, and the candidate holds.
func TestCalibrateSeed(t *testing.T) {
	dir := calibrationSuite(t, calibrationRuns(100))
	out := t.TempDir()
	var stderr bytes.Buffer
	if rc := run([]string{"calibrate", "-oracle", testOracle, "-base", "../../oracle-v1.json", "-suite", dir, "-out", out}, nil, &stderr); rc != 0 {
		t.Fatalf("calibrate = %d, stderr %s", rc, &stderr)
	}
	b, err := os.ReadFile(filepath.Join(out, calib.CandidateFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"not calibrated", "set by g0run calibrate", "fixture"} {
		if bytes.Contains(b, []byte(s)) {
			t.Errorf("candidate still says %q", s)
		}
	}
}

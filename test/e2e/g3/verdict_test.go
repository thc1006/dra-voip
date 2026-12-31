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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/e2e/g2/m05"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// The G3 runner judges M05 with m05.Judge and the lab's batch of the oracle.
func TestM05Judge(t *testing.T) {
	if reflect.ValueOf(judgeM05).Pointer() != reflect.ValueOf(m05.Judge).Pointer() {
		t.Error("judgeM05 is not m05.Judge")
	}
	t.Cleanup(func() { judgeM05 = m05.Judge })
	cut := errors.New("cut")
	judgeM05 = func(dir string, b oracle.Batch) ([]g1.Observation, error) {
		return []g1.Observation{{Kind: dir + " " + b.Name}}, cut
	}
	if obs, err := Judges["M05"]("lab/run"); !errors.Is(err, cut) || len(obs) != 1 || obs[0].Kind != "lab/run g0b" {
		t.Errorf("Judges[M05](lab/run) = %+v, %v, want m05.Judge's rows of lab/run with g0b, and its error", obs, err)
	}
}

// M17's replaced and before-child variants are each judged by their gate
// fault judge, whose error names the relay's binary, which its fixture
// lacks; replaced adds gatefault-calls. Any other variant is judged by L5's,
// which gives m17-refused.
func TestM17ByVariant(t *testing.T) {
	for _, tc := range []struct {
		variant, fixture string
		binary           bool
	}{{"replaced", "m17", true}, {"before-child", "m17bc", true}, {"listen", "m17", false}} {
		dir := filepath.Join(t.TempDir(), tc.variant)
		if err := os.CopyFS(dir, os.DirFS(filepath.Join("..", "g2", "gatefault", "testdata", tc.fixture))); err != nil {
			t.Fatal(err)
		}
		// testdata keeps only the journal's start, before its zeros.
		if err := os.Truncate(filepath.Join(dir, "ng.journal"), journal.Size); err != nil {
			t.Fatal(err)
		}
		obs, err := Judges["M17"](dir)
		calls := slices.ContainsFunc(obs, func(o g1.Observation) bool { return o.Kind == "gatefault-calls" })
		first := slices.ContainsFunc(obs, func(o g1.Observation) bool { return o.Kind == "m17-refused" })
		if (err != nil && strings.Contains(err.Error(), "image/voip-relay")) != tc.binary || calls != (tc.variant == "replaced") || first == tc.binary {
			t.Errorf("%s: judged %v, %v, want an error that names image/voip-relay: %v, gatefault-calls: %v and m17-refused: %v", tc.variant, obs, err, tc.binary, tc.variant == "replaced", !tc.binary)
		}
	}
}

// The lab judges of the gate fault cases: NG09, from M10's run, judges as
// M10 does, and NG10, from M16's, as M16 does. All but M10's and M17's
// before-child add gatefault-calls. The fixtures are kind runs, without its
// files.
func TestGateFaultJudges(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, variant, fixture, second string
		calls                        bool
	}{
		{"M10", "sigterm", "m10", "m10-held", false},
		{"NG09", "sigterm", "m10", "m10-held", false},
		{"M11", "", "m11", "m11-held", true},
		{"M16", "", "m16", "m16-gate-ends", true},
		{"NG10", "", "m16", "m16-gate-ends", true},
		{"NG05", "", "ng05", "ng05-held", true},
		{"M17", "replaced", "m17", "m17v2-held", true},
		{"M17", "before-child", "m17bc", "m17bc-squatter", false},
	} {
		dir := filepath.Join(t.TempDir(), tc.variant)
		if err := os.CopyFS(dir, os.DirFS(filepath.Join("..", "g2", "gatefault", "testdata", tc.fixture))); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "image"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(exe, filepath.Join(dir, "image", "voip-relay")); err != nil {
			t.Fatal(err)
		}
		for name, s := range map[string]string{"image/sbom.txt": "", "image/digest": "sha256:4c2c\n", "commit": "c0ffee\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		obs, err := Judges[tc.id](dir)
		if err != nil {
			t.Errorf("%s %s: %v", tc.id, tc.variant, err)
			continue
		}
		last := obs[len(obs)-1]
		if obs[1].Kind != tc.second || (last.Kind == "gatefault-calls") != tc.calls || tc.calls && last.Result != "void" {
			t.Errorf("%s %s: observations %+v, want %s second and gatefault-calls last, void: %v", tc.id, tc.variant, obs, tc.second, tc.calls)
		}
	}
}

// Each variant of NG11 is judged by its own judge: of samples without a
// dialog, each misses another one.
func TestNG11ByVariant(t *testing.T) {
	for variant, want := range map[string]string{
		"delete-delay": "x1 was not established before",
		"early":        "x1 was an early dialog at",
		"tombstone":    "x1 was not established on another relay",
	} {
		dir := filepath.Join(t.TempDir(), variant)
		if err := os.CopyFS(dir, os.DirFS("../g2/gatefault/testdata/m10")); err != nil {
			t.Fatal(err)
		}
		epoch, eerr := gatefault.ReadLine(filepath.Join(dir, "r-epoch"))
		log, lerr := os.ReadFile(filepath.Join(dir, "relay-R.log"))
		closed, cerr := gatefault.ReadClosed(log, epoch)
		if err := errors.Join(eerr, lerr, cerr); err != nil {
			t.Fatal(err)
		}
		var samples bytes.Buffer
		for at := closed.At.Add(-time.Second); at.Before(gatefault.DrainedAt(log, epoch).Add(2 * time.Second)); at = at.Add(time.Second) {
			fmt.Fprintf(&samples, "at %d\nend\n", at.UnixNano())
		}
		err := errors.Join(os.WriteFile(filepath.Join(dir, "dialogs.log"), samples.Bytes(), 0o600),
			os.WriteFile(filepath.Join(dir, "x-call-id"), []byte("x1\n"), 0o600),
			os.WriteFile(filepath.Join(dir, "r-claim.json"), []byte(`{"metadata":{"uid":"u1"}}`), 0o600))
		if err != nil {
			t.Fatal(err)
		}
		obs, err := Judges["NG11"](dir)
		if err != nil || len(obs) < 2 || obs[1].Kind != "ng11-held" || !strings.Contains(fmt.Sprint(obs[1].Reasons), want) {
			t.Errorf("%s: judged %+v, %v; want ng11-held to say %q", variant, obs, err, want)
		}
	}
	if _, err := Judges["NG11"](filepath.Join(t.TempDir(), "run")); err == nil || !strings.Contains(err.Error(), `no variant "run"`) {
		t.Errorf("an unknown variant was judged: %v", err)
	}
}

// A run that passes is INVALID when kubelet did not read the rest, or
// any, of dra-voip-node's log, whatever log follows its error, and when
// the log's last line is cut. A run that the log shows failed stays FAIL,
// with the void beside it.
func TestNodeLogNotRead(t *testing.T) {
	const kubelet = `failed to open log file "/var/log/pods/node/0.log": no such file or directory`
	line := func(e events.Event) string {
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		return events.Prefix + string(b) + "\n"
	}
	grant := line(event(t, 5, 26*time.Minute, "prepare-result", map[string]string{"claim": "ct", "cdiID": "dra.voip/block=b1"}))
	for _, tt := range []struct {
		id, log string
		write   func(t *testing.T) string
		wrong   string // an event that fails the run
	}{
		{"F01", "summary/node-w.log", writeF01, line(state("b2", 23, "Starting", "Cleaning"))},
		{"F02", "node-after.log", func(t *testing.T) string {
			dir := t.TempDir()
			writeCut(t, dir, cut(t))
			return dir
		}, grant},
		{"F03", "node-after.log", func(t *testing.T) string { return writeDeleted(t, deleted(t)) }, grant},
		{"F04", "summary/node-w.log", func(t *testing.T) string { return writeF04(t, "103", moved(131, "Cooling", "Quarantined")) },
			moved(140, "Quarantined", "Available")},
	} {
		const next = "another container's log\n"
		for name, change := range map[string]func(log string) string{
			"whole":        func(log string) string { return log },
			"rest unread":  func(log string) string { return log + kubelet },
			"next one too": func(log string) string { return log + kubelet + next },
			"all unread":   func(string) string { return kubelet },
			"cut":          func(log string) string { return log + `dravoip-event {"seq":` },
			"empty":        func(string) string { return "" },

			"failed":                       func(log string) string { return log + tt.wrong },
			"failed, rest unread":          func(log string) string { return log + tt.wrong + kubelet },
			"failed, next one too":         func(log string) string { return log + tt.wrong + kubelet + next },
			"failed after kubelet's error": func(log string) string { return log + kubelet + next + tt.wrong },
			"failed, cut":                  func(log string) string { return log + tt.wrong + `dravoip-event {"seq":` },
			"failed, last newline missing": func(log string) string { return log + strings.TrimSpace(tt.wrong) },
		} {
			t.Run(tt.id+" "+name, func(t *testing.T) {
				dir := tt.write(t)
				file := filepath.Join(dir, tt.log)
				log, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(change(string(log))), 0o644); err != nil {
					t.Fatal(err)
				}
				want := runjson.VerdictValue("INVALID")
				switch {
				case name == "whole":
					want = "PASS"
				case strings.HasPrefix(name, "failed"):
					want = "FAIL"
				}
				var r g1.VariantRun
				if err := r.JudgeFiles(tt.id, dir, t.TempDir(), Judges[tt.id]); err != nil {
					t.Fatal(err)
				}
				if r.Verdict.Value != want {
					t.Errorf("verdict %+v with %+v, want %s", r.Verdict, r.Observations, want)
				}
				if void := strings.Contains(fmt.Sprint(r.Observations), "observation-requirement/"); want == "FAIL" && void != (name != "failed") {
					t.Errorf("observations %+v have a void reason: %t", r.Observations, void)
				}
			})
		}
	}
}

// X04's judge takes the variant from the directory's name and refuses an
// unknown one. What a run lacks voids its observations.
func TestX04ByVariant(t *testing.T) {
	for variant, known := range map[string]bool{"main": true, "restart-before-drain": true, "refuse": true, "stale-sender": true, "other": false} {
		dir := filepath.Join(t.TempDir(), variant)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		obs, err := Judges["X04"](dir)
		switch {
		case !known && (err == nil || !strings.Contains(err.Error(), "no variant")):
			t.Errorf("X04's judge of a run of no variant: %v, %v; want it refused", obs, err)
		case known && (err != nil || len(obs) == 0):
			t.Errorf("X04's judge of an empty %s run: %d observations, %v; want some, all void", variant, len(obs), err)
		}
		for _, o := range obs {
			if o.Result != "void" {
				t.Errorf("X04's judge of an empty %s run: %+v, want void", variant, o)
			}
		}
	}
}

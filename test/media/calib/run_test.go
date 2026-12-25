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

package calib_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
)

func m20Run() calib.Run {
	finished := 412.5
	return calib.Run{
		Environment: "g0a-podman", Variant: "port-block", ToneAmplitude: 8192, TonePhases: 32,
		HostState: oracle.HostState{CTRules: true},
		Included:  true, Reasons: []string{},
		Directions: []calib.Direction{{
			Key: judge.DirKey("ua-a", "relay-1", "ua-b"), TransitMaxMs: calib.Ms(1500 * time.Microsecond),
			PeerCells: []float64{0.5, 0.79}, Cell: calib.Levels{PresentMin: 0.5, PresentMax: 0.79, AbsentMax: 1e-5},
			Subwindow: calib.Levels{PresentMin: 0.25, PresentMax: 0.63, AbsentMin: 1e-9, AbsentMax: 1e-4}, NegativeCells: []calib.NegativeCell{{FromMs: 900, Level: 1e-8}},
			W0MinusBoundMs: new(4.25), BracketWidthMaxMs: 10, AnchorGapMaxMs: 101, DelayLeastMaxMs: 60, SendErrorGapMaxMs: 1031,
		}},
		Injection: &calib.Injection{PreCutMs: 18, WidthMs: 0.5, FinishedAtMinusEMaxMs: &finished},
		Load:      calib.Load{CPUSomeAvg10: 1.5, LoadAvg1: 3.2, Containers: 7},
	}
}

func TestRunRoundTrip(t *testing.T) {
	dir := t.TempDir()
	want := m20Run()
	if err := calib.WriteRun(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := calib.ReadRun(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read back %+v, want %+v", got, want)
	}
	first, _ := os.ReadFile(filepath.Join(dir, calib.RunFile))
	if err := calib.WriteRun(dir, got); err != nil {
		t.Fatal(err)
	}
	if second, _ := os.ReadFile(filepath.Join(dir, calib.RunFile)); string(second) != string(first) {
		t.Errorf("second write differs:\n%s\nwant\n%s", second, first)
	}
}

func TestReadRunStrict(t *testing.T) {
	excluded := m20Run()
	excluded.Included = false
	excluded.Reasons = calib.Exclusion([]judge.Judgment{{Kind: judge.InjectionPreconditions, Result: judge.InjectionInvalid,
		Reasons: []string{judge.ObservationInjectionEvent.Reason("no event")}}}, nil, calib.HostState{}, calib.HostState{}, calib.HostState{}, true)
	dir := t.TempDir()
	if err := calib.WriteRun(dir, excluded); err != nil {
		t.Fatal(err)
	}
	if got, err := calib.ReadRun(dir); err != nil || got.Included || len(got.Reasons) != 1 {
		t.Errorf("excluded run read back as %+v, %v", got, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, calib.RunFile))
	for _, tc := range []struct{ name, from, to string }{
		{"an unknown key", `"variant"`, `"extra": 1, "variant"`},
		{"a missing key", `"variant": "port-block",`, ``},
		{"included with reasons", `"included": false`, `"included": true`},
		{"data after the object", "}\n", "}\n{}"},
		{"not as written", `"variant": "port-block"`, `"variant":"port-block"`},
	} {
		if !strings.Contains(string(b), tc.from) {
			t.Fatalf("%s: %q not in %s", tc.name, tc.from, b)
		}
		bad := strings.Replace(string(b), tc.from, tc.to, 1)
		if err := os.WriteFile(filepath.Join(dir, calib.RunFile), []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := calib.ReadRun(dir); err == nil {
			t.Errorf("%s: read without error", tc.name)
		}
	}
}

func TestVariantOf(t *testing.T) {
	for _, tc := range []struct{ caseID, variant, want string }{
		{"M01", "", "clean"},
		{"T2", "", "pause"},
		{"M20", "port-block", "port-block"},
	} {
		if got := calib.VariantOf(tc.caseID, tc.variant); got != tc.want {
			t.Errorf("VariantOf(%q, %q) = %q, want %q", tc.caseID, tc.variant, got, tc.want)
		}
	}
}

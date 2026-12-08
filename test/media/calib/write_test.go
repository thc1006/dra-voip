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
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/oracle"
)

// writeRuns are two included runs and one left out, by run ID.
func writeRuns() map[string]calib.Run {
	left := calRun("g0a-podman", "port-block", 1, 3, 90)
	left.Included, left.Reasons = false, []string{"execution/host-state-change: ctRules false before, true after"}
	return map[string]calib.Run{
		"20261209T010000Z-0a1b": calRun("g0a-podman", "clean", 1e-3, 2, 40),
		"20261209T010200Z-2c3d": calRun("g0a-podman", "clean", 1e-2, 4, 60),
		"20261209T010400Z-4e5f": left,
	}
}

func writeCandidate(t *testing.T, dir string) oracle.Params {
	t.Helper()
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := calib.Write(dir, p, "g0a-podman", writeRuns()); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWriteSameBytes(t *testing.T) {
	a, b := t.TempDir(), filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Mkdir(b, 0o755); err != nil {
		t.Fatal(err)
	}
	p := writeCandidate(t, a)
	writeCandidate(t, b)
	for _, f := range []string{calib.CandidateFile, calib.SummaryFile} {
		x, errA := os.ReadFile(filepath.Join(a, f))
		y, errB := os.ReadFile(filepath.Join(b, f))
		if err := errors.Join(errA, errB); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(x, y) {
			t.Errorf("%s differs between two writes of the same input", f)
		}
	}
	got, _, err := oracle.Load(filepath.Join(a, calib.CandidateFile))
	if err != nil || got.Batches[0].Q != p.Batches[0].Q {
		t.Errorf("candidate read back: q %v, %v; want %v", got.Batches[0].Q, err, p.Batches[0].Q)
	}
	s, err := os.ReadFile(filepath.Join(a, calib.SummaryFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Runs: 3, 1 left out.",
		"| g0a-podman: w0CausalMs | sample-tolerance |",
		"| stop-relay | 45 | 40 | 2 |",
		"| 20261209T010400Z-4e5f | port-block | execution/host-state-change: ctRules false before, true after |",
	} {
		if !strings.Contains(string(s), want) {
			t.Errorf("summary lacks %q:\n%s", want, s)
		}
	}
	if err := calib.Write(a, p, "g0b-docker", nil); err == nil {
		t.Error("a batch the candidate lacks: no error")
	}
	bad, dir := p, t.TempDir()
	bad.Batches = slices.Clone(p.Batches)
	bad.Batches[0].Q = 0.5
	if err := calib.Write(dir, bad, "g0a-podman", writeRuns()); err == nil || !strings.Contains(err.Error(), "is over 0.05") {
		t.Errorf("q of 0.5: error %v, want Check's", err)
	}
	if files, _ := os.ReadDir(dir); len(files) > 0 {
		t.Errorf("q of 0.5: wrote %d files, want none", len(files))
	}
}

func TestWriteMasked(t *testing.T) {
	home := os.Getenv("HOME")
	if home == "" || home == "/" {
		t.Skip("no home directory")
	}
	parent, err := os.MkdirTemp(home, "dravoip-calib-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	writeCandidate(t, parent)
	mask := exec.Command("../../../hack/verify-evidence-mask.sh", parent)
	mask.Env = append(os.Environ(), "MASK_PATTERNS="+parent)
	out, err := mask.CombinedOutput()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 2 {
		t.Skipf("verify-evidence-mask.sh: %s", out)
	}
	if err != nil {
		t.Errorf("verify-evidence-mask.sh: %v\n%s", err, out)
	}
}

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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/m05"
	"github.com/thc1006/dra-voip/test/media/oracle"
)

func TestRun(t *testing.T) {
	var out, errOut bytes.Buffer
	const approved = "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae"
	flags := []string{"-oracle", approved, "-env", "g0a-podman"}
	for _, args := range [][]string{nil, {"a"}, append(flags[:4:4], "a", "b"), {"-oracle", "x", "-env", "g0b", "a"}, {"-oracle", approved, "-env", "x", "a"}} {
		if code := run(args, m05.Judge, &out, &errOut); code != 2 {
			t.Errorf("run(%q) = %d, want 2", args, code)
		}
	}
	// A run that left nothing is INVALID.
	dir := t.TempDir()
	out.Reset()
	if code := run(append(flags[:4:4], dir), m05.Judge, &out, &errOut); code != 1 || !strings.HasPrefix(out.String(), "M05: INVALID") {
		t.Errorf("m05 of an empty directory = %d, %q", code, out.String())
	}
	var v struct {
		Case    string
		Verdict struct{ Value string }
	}
	b, err := os.ReadFile(filepath.Join(dir, "verdict.json"))
	if err == nil {
		err = json.Unmarshal(b, &v)
	}
	if err != nil || v.Case != "M05" || v.Verdict.Value != "INVALID" {
		t.Errorf("verdict.json = %+v, %v", v, err)
	}
	// A directory that is not there gets no verdict.
	out.Reset()
	if code := run([]string{filepath.Join(dir, "gone")}, m05.Judge, &out, &errOut); code != 2 || out.Len() > 0 {
		t.Errorf("m05 of a missing directory = %d, %q; want 2 and no verdict", code, out.String())
	}
	// m05.Judge cannot pass a test binary's image, so a judge whose one
	// row holds stands in for it.
	holds := func(string, oracle.Batch) ([]g1.Observation, error) {
		return []g1.Observation{g1.NewObservation("m05-drain", nil, nil)}, nil
	}
	out.Reset()
	if code := run(append(flags[:4:4], t.TempDir()), holds, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "M05: PASS") {
		t.Errorf("m05 of a run that holds = %d, %q", code, out.String())
	}
}

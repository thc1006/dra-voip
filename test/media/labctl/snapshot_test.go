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

package labctl

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

const testGen = testBuild + "/1"

func TestReadSnapshotStatus(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "builds", testBuild), 0o700); err != nil {
		t.Fatal(err)
	}
	read := func() SnapshotStatus {
		s, err := ReadSnapshotStatus(dir, testBuild)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := read(); s != (SnapshotStatus{}) {
		t.Errorf("no files: %+v", s)
	}
	now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	p := &SnapshotProgress{Schema: 1, BuildID: testBuild, Name: lab.SnapshotName, Op: OpCreate, Generation: testGen,
		State: ProgressComplete, VMs: allSteps(VMDone), Started: now, Updated: now}
	if err := writeProgress(dir, p); err != nil {
		t.Fatal(err)
	}
	if s := read(); s != (SnapshotStatus{Baseline: true, Generation: testGen}) {
		t.Errorf("complete: %+v", s)
	}
	r := *p
	r.Op, r.State = OpRevert, ProgressInProgress
	if err := writeProgress(dir, &r); err != nil {
		t.Fatal(err)
	}
	if s := read(); !s.InProgress || !s.Baseline {
		t.Errorf("revert in progress: %+v", s)
	}
	if err := os.WriteFile(filepath.Join(dir, "builds", testBuild, "snapshot.json"), []byte(`{"schema":1,`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSnapshotStatus(dir, testBuild); err == nil {
		t.Error("a broken snapshot.json read")
	}
}

// allSteps is every lab VM in shutdown order at step.
func allSteps(step string) []VMStep {
	var s []VMStep
	for _, vm := range shutdownOrder(lab.G0b()) {
		s = append(s, VMStep{vm, step})
	}
	return s
}

func TestReadProgressRefusesVMs(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "builds", testBuild), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		op  string
		vms []VMStep
	}{
		"one missing":       {OpRevert, allSteps(VMDone)[:4]},
		"none":              {OpRevert, nil},
		"reordered":         {OpRevert, append(allSteps(VMDone)[1:], VMStep{"ua-2", VMDone})},
		"unknown step":      {OpRevert, append(allSteps(VMDone)[:4], VMStep{"cp", "booted"})},
		"started in create": {OpCreate, append(allSteps(VMDone)[:4], VMStep{"cp", VMStarted})},
	} {
		p := &SnapshotProgress{Schema: 1, BuildID: testBuild, Name: lab.SnapshotName, Op: c.op, Generation: testGen, State: ProgressInProgress, VMs: c.vms}
		if err := writeProgress(dir, p); err != nil {
			t.Fatal(err)
		}
		if got, err := readProgress(dir, testBuild, c.op); err == nil {
			t.Errorf("%s: read %+v", name, got)
		}
		if _, err := ReadSnapshotStatus(dir, testBuild); err == nil {
			t.Errorf("%s: status read", name)
		}
		if err := os.Remove(filepath.Join(dir, "builds", testBuild, progressFile(c.op))); err != nil {
			t.Fatal(err)
		}
	}
}

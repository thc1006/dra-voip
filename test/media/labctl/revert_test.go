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
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestNeedsRevertLifecycle(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "builds", testBuild), 0o700); err != nil {
		t.Fatal(err)
	}
	read := func() *NeedsRevert {
		n, err := ReadNeedsRevert(dir, testBuild)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := read(); n != nil {
		t.Errorf("no mark: %+v", n)
	}
	mark := NeedsRevert{Schema: 1, RunID: "run-1", Reason: "run-in-progress", At: time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)}
	if err := MarkNeedsRevert(dir, testBuild, mark); err != nil {
		t.Fatal(err)
	}
	if n := read(); n == nil || *n != mark {
		t.Errorf("mark read back %+v", n)
	}
	if err := ClearNeedsRevert(dir, testBuild, "run-2"); err == nil || read() == nil {
		t.Error("another run cleared the mark")
	}
	if err := ClearNeedsRevert(dir, testBuild, "run-1"); err != nil || read() != nil {
		t.Errorf("own run did not clear the mark: %v", err)
	}
	if err := ClearNeedsRevert(dir, testBuild, "run-1"); err != nil {
		t.Errorf("clearing no mark: %v", err)
	}
	for _, bad := range []NeedsRevert{{Schema: 1, Reason: "x"}, {Schema: 1, RunID: "r"}, {RunID: "r", Reason: "x"}} {
		if err := MarkNeedsRevert(dir, testBuild, bad); err == nil {
			t.Errorf("marked %+v", bad)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "builds", testBuild, "needs-revert"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadNeedsRevert(dir, testBuild); err == nil {
		t.Error("a broken mark read as none; the caller must take it as a revert to do")
	}
}

// baseLab is a running lab of testBuild with its base snapshot complete
// and a needs-revert mark.
func baseLab(t *testing.T) (*snapHost, Env) {
	h, e := runningLab(t)
	h.snap(testGen)
	p := &SnapshotProgress{Schema: 1, BuildID: testBuild, Name: lab.SnapshotName, Op: OpCreate, Generation: testGen, State: ProgressComplete}
	for _, vm := range shutdownOrder(e.Lab) {
		p.VMs = append(p.VMs, VMStep{vm, VMDone})
	}
	if err := writeProgress(e.StateDir, p); err != nil {
		t.Fatal(err)
	}
	if err := MarkNeedsRevert(e.StateDir, testBuild, NeedsRevert{Schema: 1, RunID: "run-1", Reason: "run-in-progress"}); err != nil {
		t.Fatal(err)
	}
	loadTable(t, h, e)
	return h, e
}

// loadTable records the lab table as loaded by the pending build and puts
// it on h.
func loadTable(t *testing.T, h *snapHost, e Env) {
	t.Helper()
	s, err := LoadState(e.StateDir)
	if err == nil {
		r := Resource{Kind: KindTable, Name: tableName, Detail: map[string]string{"sha256": sha256Hex(labListing)}}
		err = errors.Join(s.Pending.Intent(Resource{Kind: KindTable, Name: tableName}), s.Pending.Created(r),
			os.WriteFile(filepath.Join(buildDir(e.StateDir, testBuild), "table.nft"), []byte(lab.LabTable(lab.TableConfig{ProbeTap: lab.MediaTap("ua-1")})), 0o600))
	}
	if err != nil {
		t.Fatal(err)
	}
	h.labTable = labListing
}

func revertKey(d string) string { return virshKey("snapshot-revert", d, lab.SnapshotName) }

func TestRevertOrder(t *testing.T) {
	h, e := baseLab(t)
	h.before[virshKey("destroy", "dravoip-lab-ua-2")] = func() {
		if p, _ := readProgress(e.StateDir, testBuild, OpRevert); p == nil || p.State != ProgressInProgress {
			t.Errorf("progress before the first destroy: %+v", p)
		}
	}
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err != nil {
		t.Fatal(err)
	}
	if got := h.virshCalls("destroy"); !slices.Equal(got, labDownOrder) || len(h.virshCalls("shutdown")) != 0 {
		t.Errorf("destroyed %q, shut down %q; want %q destroyed", got, h.virshCalls("shutdown"), labDownOrder)
	}
	if got := h.virshCalls("snapshot-revert"); !slices.Equal(got, labDownOrder) {
		t.Errorf("reverted %q", got)
	}
	first := progress(t, e, OpRevert)
	if first.State != ProgressComplete || first.Generation != testGen {
		t.Errorf("progress %+v", first)
	}
	for n, d := range h.domains {
		if d.state != "running" {
			t.Errorf("%s is %s", n, d.state)
		}
	}
	if n, err := ReadNeedsRevert(e.StateDir, testBuild); n != nil || err != nil {
		t.Errorf("needs-revert %+v, %v after a clean revert", n, err)
	}
	_ = e.Sleep(t.Context(), time.Minute)
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err != nil {
		t.Fatal(err)
	}
	if second := progress(t, e, OpRevert); !second.Started.After(first.Started) {
		t.Errorf("second revert started %v, first %v", second.Started, first.Started)
	}
}

// TestRevertForcesOff reverts a lab whose cp ignores virsh shutdown.
func TestRevertForcesOff(t *testing.T) {
	h, e := baseLab(t)
	h.stuck["dravoip-lab-cp"] = true
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err != nil {
		t.Fatal(err)
	}
	if p := progress(t, e, OpRevert); p.State != ProgressComplete {
		t.Errorf("progress %+v", p)
	}
}

func TestRevertNeedsBase(t *testing.T) {
	h, e := runningLab(t)
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err == nil || len(h.changing()) != 0 {
		t.Errorf("revert without a base: err %v, changed %q", err, h.changing())
	}
}

func TestRevertFailsAtEachVM(t *testing.T) {
	for i, d := range labDownOrder {
		for _, lost := range []bool{false, true} {
			h, e := baseLab(t)
			if lost {
				h.lost[revertKey(d)] = true
			} else {
				h.fail[revertKey(d)] = errors.New("no")
			}
			if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err == nil {
				t.Fatalf("%s: Revert succeeded", d)
			}
			p := progress(t, e, OpRevert)
			for j, s := range p.VMs {
				if want := map[bool]string{true: VMDone, false: VMShutOff}[j < i]; s.Step != want {
					t.Errorf("%s: %s is %s, want %s", d, s.VM, s.Step, want)
				}
			}
			if s, _ := ReadSnapshotStatus(e.StateDir, testBuild); !s.InProgress || len(h.virshCalls("start")) != 0 {
				t.Errorf("%s: status %+v, started %q", d, s, h.virshCalls("start"))
			}
			if n, _ := ReadNeedsRevert(e.StateDir, testBuild); n == nil {
				t.Errorf("%s: needs-revert gone after a failed revert", d)
			}
			delete(h.fail, revertKey(d))
			delete(h.lost, revertKey(d))
			before := len(h.virshCalls("snapshot-revert"))
			if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err != nil {
				t.Fatalf("%s: rerun: %v", d, err)
			}
			if n := len(h.virshCalls("snapshot-revert")) - before; n != 5-i {
				t.Errorf("%s: rerun reverted %d, want %d", d, n, 5-i)
			}
		}
	}
}

func TestRevertStartsOnlySameGeneration(t *testing.T) {
	h, e := baseLab(t)
	h.before[revertKey("dravoip-lab-worker-b")] = func() { h.snaps["dravoip-lab-worker-b"][lab.SnapshotName].desc = testBuild + "/9" }
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err == nil || !strings.Contains(err.Error(), "dravoip-lab-worker-b") {
		t.Errorf("err = %v", err)
	}
	if p := progress(t, e, OpRevert); p.State != ProgressInProgress || len(h.virshCalls("start")) != 0 {
		t.Errorf("progress %+v, started %q", p, h.virshCalls("start"))
	}
}

func TestRevertResumeAfterPartialStart(t *testing.T) {
	h, e := baseLab(t)
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err != nil {
		t.Fatal(err)
	}
	h.fail[virshKey("start", "dravoip-lab-worker-a")] = errors.New("no")
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err == nil {
		t.Fatal("Revert succeeded with a failed start")
	}
	p := progress(t, e, OpRevert)
	if s, _ := ReadSnapshotStatus(e.StateDir, testBuild); !s.InProgress {
		t.Error("the complete revert before hides this one")
	}
	// worker-a is recorded before its start, which may have taken effect.
	if p.State != ProgressInProgress || p.VMs[4].VM != "cp" || p.VMs[4].Step != VMStarted || p.VMs[3].Step != VMStarted || p.VMs[2].Step != VMDone {
		t.Fatalf("progress %+v", p)
	}
	delete(h.fail, virshKey("start", "dravoip-lab-worker-a"))
	before := len(h.virshCalls("snapshot-revert"))
	_ = e.Sleep(t.Context(), time.Hour)
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err != nil {
		t.Fatal(err)
	}
	if got := h.virshCalls("snapshot-revert")[before:]; !slices.Equal(got, []string{"dravoip-lab-worker-a", "dravoip-lab-cp"}) {
		t.Errorf("rerun reverted %q, want only the started worker-a and cp", got)
	}
	if q := progress(t, e, OpRevert); q.State != ProgressComplete || !q.Started.Equal(p.Started) {
		t.Errorf("rerun progress %+v, started %v want %v", q, q.Started, p.Started)
	}
}

func TestRevertRedoesVMStartedOutside(t *testing.T) {
	h, e := baseLab(t)
	h.fail[revertKey("dravoip-lab-worker-a")] = errors.New("no")
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err == nil {
		t.Fatal("Revert succeeded")
	}
	delete(h.fail, revertKey("dravoip-lab-worker-a"))
	h.domains["dravoip-lab-ua-1"].state = "running" // done, then started by hand
	before := len(h.virshCalls("snapshot-revert"))
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err != nil {
		t.Fatal(err)
	}
	if got := h.virshCalls("snapshot-revert")[before:]; !slices.Equal(got, []string{"dravoip-lab-ua-1", "dravoip-lab-worker-a", "dravoip-lab-cp"}) {
		t.Errorf("rerun reverted %q", got)
	}
}

func TestRevertLeavesGatesToRun(t *testing.T) {
	_, e := baseLab(t)
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(buildDir(e.StateDir, testBuild))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range ents {
		names = append(names, d.Name())
	}
	if want := []string{"host", "resources.json", "revert.json", "snapshot.json", "state.json", "table.nft"}; !slices.Equal(names, want) {
		t.Errorf("build files %q, want %q: a revert marks nothing checked", names, want)
	}
}

func TestRevertRefusesBeforeAnyChange(t *testing.T) {
	for name, mod := range map[string]func(h *snapHost, e Env){
		"base in progress": func(h *snapHost, e Env) {
			p := progress(t, e, OpCreate)
			p.State = ProgressInProgress
			if err := writeProgress(e.StateDir, p); err != nil {
				t.Fatal(err)
			}
		},
		"VM without base": func(h *snapHost, e Env) { delete(h.snaps, "dravoip-lab-cp") },
	} {
		h, e := baseLab(t)
		mod(h, e)
		if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err == nil || len(h.changing()) != 0 {
			t.Errorf("%s: err %v, changed %q", name, err, h.changing())
		}
	}
}

func TestRevertReadsBackCurrent(t *testing.T) {
	h, e := baseLab(t)
	h.before[virshKey("snapshot-current", "dravoip-lab-worker-b", "--name")] = func() { h.current["dravoip-lab-worker-b"] = "other" }
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err == nil || !strings.Contains(err.Error(), "dravoip-lab-worker-b") {
		t.Errorf("err = %v", err)
	}
	if len(h.virshCalls("start")) != 0 {
		t.Errorf("started %q", h.virshCalls("start"))
	}
}

func TestRevertRestoresTable(t *testing.T) {
	h, e := baseLab(t)
	h.labTable = strings.Replace(labListing, "\t}\n", "\t\tip daddr 10.77.0.11 drop comment \"dravoip:block\"\n\t}\n", 1)
	if err := CheckTable(t.Context(), e, testBuild); err == nil {
		t.Fatal("CheckTable takes a table with a rule left in it")
	}
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err != nil {
		t.Fatal(err)
	}
	if h.labTable != labListing || h.indexOf(sudoKey("nft", "-f", "-")) < 0 {
		t.Errorf("lab table after the revert:\n%s\nwant it loaded again", h.labTable)
	}
	if err := CheckTable(t.Context(), e, testBuild); err != nil {
		t.Errorf("CheckTable after the revert: %v", err)
	}
}

// TestRevertWaitsForVxlan reverts a lab whose cp loads flannel's vxlan
// only by the third lsmod: a check right after the revert wants it.
func TestRevertWaitsForVxlan(t *testing.T) {
	h, e := baseLab(t)
	loaded := h.run["cp lsmod"]
	h.run["cp lsmod"] = "Module Size Used by\noverlay 1 0\n"
	reads := 0
	h.hook["cp lsmod"] = func() {
		if reads++; reads == 3 {
			h.run["cp lsmod"] = loaded
		}
	}
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err != nil {
		t.Fatal(err)
	}
	if reads != 3 {
		t.Errorf("read cp's lsmod %d times, want 3", reads)
	}
}

// A revert removes worker-c before it reverts the five, and leaves no
// file of it.
func TestRevertRemovesWorkerC(t *testing.T) {
	h, e := baseLab(t)
	u, _ := lab.VMUUID("worker-c")
	d := lab.DomainName("worker-c")
	h.domains[d] = &fakeDomain{uuid: u, state: "running", persistent: true}
	files := []string{lab.DiskPath("worker-c"), lab.SeedPath("worker-c"), lab.SerialPath("worker-c")}
	a := load(t, e.StateDir).Pending
	err := errors.Join(a.Intent(Resource{Kind: KindDomain, Name: d}), a.Created(Resource{Kind: KindDomain, Name: d, Detail: map[string]string{"uuid": u}}))
	for _, p := range files {
		h.files[p] = fakeFile{mode: 0o600}
		err = errors.Join(err, a.Intent(Resource{Kind: KindFile, Name: p}), a.Created(Resource{Kind: KindFile, Name: p}))
	}
	if err == nil {
		err = a.Publish()
	}
	if err != nil {
		t.Fatal(err)
	}
	h.before[virshKey("destroy", lab.DomainName("ua-2"))] = func() {
		if h.domains[d] != nil {
			t.Error("worker-c is there when the five go down")
		}
	}
	if err := Revert(t.Context(), e, testBuild, lab.SnapshotName); err != nil {
		t.Fatal(err)
	}
	for _, p := range files {
		if _, ok := h.files[p]; ok {
			t.Errorf("%s is still there", p)
		}
	}
	if got := h.virshCalls("snapshot-revert"); !slices.Equal(got, labDownOrder) {
		t.Errorf("reverted %q", got)
	}
}

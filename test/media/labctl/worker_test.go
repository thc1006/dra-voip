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
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestWorkerSnapshotRefuses(t *testing.T) {
	for _, c := range []struct{ vm, name string }{
		{"cp", "d14"}, {"ua-1", "d14"}, {"worker-c", "d14"}, {"worker-a", lab.SnapshotName}, {"worker-a", "D14"}, {"worker-a", "-x"},
	} {
		h, e := runningLab(t)
		for _, memory := range []bool{false, true} {
			if _, err := WorkerSnapshot(t.Context(), e, testBuild, c.vm, c.name, memory); err == nil {
				t.Errorf("snapshot %s of %s, memory %t: no error", c.name, c.vm, memory)
			}
		}
		if _, err := WorkerRevert(t.Context(), e, testBuild, c.vm, c.name); err == nil {
			t.Errorf("revert %s of %s: no error", c.name, c.vm)
		}
		if _, err := DeleteWorkerSnapshot(t.Context(), e, c.vm, c.name); err == nil {
			t.Errorf("delete %s of %s: no error", c.name, c.vm)
		}
		if len(h.calls) > 0 {
			t.Errorf("%s of %s: virsh calls %q", c.name, c.vm, h.calls)
		}
	}
}

// A disk snapshot is taken shut off, after a shutdown that saves the
// serial log, and the worker is started again; one with memory is taken
// while it runs.
func TestWorkerSnapshot(t *testing.T) {
	for _, memory := range []bool{false, true} {
		h, e := runningLab(t)
		d := lab.DomainName("worker-a")
		st, err := WorkerSnapshot(t.Context(), e, testBuild, "worker-a", "d14", memory)
		if err != nil {
			t.Fatalf("memory %t: %v", memory, err)
		}
		want := WorkerStep{VM: "worker-a", Name: "d14", Op: "snapshot", State: "shutoff", Started: e.Now(), Ended: e.Now()}
		var stops []string
		if memory {
			want.State = "running"
		} else {
			stops = []string{d}
		}
		if st != want {
			t.Errorf("memory %t: step %+v, want %+v", memory, st, want)
		}
		if got := h.virshCalls("shutdown"); !slices.Equal(got, stops) || !slices.Equal(h.virshCalls("start"), stops) {
			t.Errorf("memory %t: shutdown %q, start %q, want %q", memory, got, h.virshCalls("start"), stops)
		}
		if h.domains[d].state != "running" || h.snaps[d]["d14"] == nil {
			t.Errorf("memory %t: %s is %s with snapshots %v", memory, d, h.domains[d].state, h.snaps[d])
		}
		if got := h.virshCalls("snapshot-create-as"); !slices.Equal(got, []string{d}) {
			t.Errorf("memory %t: snapshots of %q", memory, got)
		}
	}
}

// A disk snapshot that libvirt took of a running worker is refused.
func TestWorkerSnapshotWantsState(t *testing.T) {
	h, e := runningLab(t)
	d := lab.DomainName("worker-a")
	h.before["env LC_ALL=C virsh -c qemu:///system snapshot-create-as --domain "+d+" --name d14 --description worker snapshot of worker-a --atomic"] = func() {
		h.domains[d].state = "running"
	}
	if _, err := WorkerSnapshot(t.Context(), e, testBuild, "worker-a", "d14", false); err == nil {
		t.Error("no error")
	}
}

// A delete reads back that the snapshot is gone.
func TestDeleteWorkerSnapshot(t *testing.T) {
	h, e := runningLab(t)
	d := lab.DomainName("worker-b")
	for _, back := range []bool{false, true} {
		if _, err := WorkerSnapshot(t.Context(), e, testBuild, "worker-b", "d14", true); err != nil {
			t.Fatal(err)
		}
		if back {
			h.before["env LC_ALL=C virsh -c qemu:///system snapshot-list "+d+" --name"] = func() { h.snaps[d]["d14"] = &fakeSnap{} }
		}
		st, err := DeleteWorkerSnapshot(t.Context(), e, "worker-b", "d14")
		if back != (err != nil) || st.Op != "delete" {
			t.Errorf("snapshot back %t: step %+v, %v", back, st, err)
		}
		if !back && h.snaps[d]["d14"] != nil {
			t.Error("snapshot d14 is still there")
		}
		delete(h.snaps[d], "d14")
	}
}

// A revert to a disk snapshot boots the worker, and one to a memory
// snapshot resumes it; both leave it running on the snapshot, with its
// serial log saved.
func TestWorkerRevert(t *testing.T) {
	for _, memory := range []bool{false, true} {
		h, e := runningLab(t)
		d := lab.DomainName("worker-a")
		if _, err := WorkerSnapshot(t.Context(), e, testBuild, "worker-a", "d14", memory); err != nil {
			t.Fatal(err)
		}
		h.current[d] = lab.SnapshotName
		starts := len(h.virshCalls("start"))
		st, err := WorkerRevert(t.Context(), e, testBuild, "worker-a", "d14")
		if err != nil {
			t.Fatalf("memory %t: %v", memory, err)
		}
		if st.Op != "revert" || st.State != h.snaps[d]["d14"].state || h.current[d] != "d14" || h.domains[d].state != "running" {
			t.Errorf("memory %t: step %+v; %s is %s on %s", memory, st, d, h.domains[d].state, h.current[d])
		}
		boots := 1
		if memory {
			boots = 0
		}
		if n := len(h.virshCalls("start")) - starts; n != boots {
			t.Errorf("memory %t: %d starts after the revert, want %d", memory, n, boots)
		}
		if _, err := os.Stat(filepath.Join(e.EvidenceDir, "lab-build", testBuild, "serial", "worker-revert", "d14", "worker-a.log")); err != nil {
			t.Errorf("memory %t: serial log: %v", memory, err)
		}
	}
}

// A revert to a snapshot the worker lacks changes nothing, and one that
// does not leave the worker running is an error.
func TestWorkerRevertFails(t *testing.T) {
	h, e := runningLab(t)
	if _, err := WorkerRevert(t.Context(), e, testBuild, "worker-a", "d14"); err == nil || len(h.virshCalls("snapshot-revert")) > 0 {
		t.Errorf("revert to a missing snapshot: %v, reverts %q", err, h.virshCalls("snapshot-revert"))
	}
	if _, err := WorkerSnapshot(t.Context(), e, testBuild, "worker-a", "d14", true); err != nil {
		t.Fatal(err)
	}
	d := lab.DomainName("worker-a")
	for what, f := range map[string]func(){
		"a paused worker":     func() { h.domains[d].state = "paused" },
		"another current one": func() { h.current[d] = lab.SnapshotName },
	} {
		h.before["env LC_ALL=C virsh -c qemu:///system domstate "+d] = f
		if _, err := WorkerRevert(t.Context(), e, testBuild, "worker-a", "d14"); err == nil {
			t.Errorf("%s after the revert: no error", what)
		}
	}
}

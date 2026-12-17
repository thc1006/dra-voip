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
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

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
		if _, err := DeleteWorkerSnapshot(t.Context(), e, testBuild, c.vm, c.name); err == nil {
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
		at := tickVirsh(&e)
		d := lab.DomainName("worker-a")
		st, err := WorkerSnapshot(t.Context(), e, testBuild, "worker-a", "d14", memory)
		if err != nil {
			t.Fatalf("memory %t: %v", memory, err)
		}
		want := WorkerStep{VM: "worker-a", Name: "d14", Op: "snapshot", State: "shutoff"}
		var stops []string
		if memory {
			want.State = "running"
		} else {
			stops = []string{d}
		}
		if got := (WorkerStep{VM: st.VM, Name: st.Name, Op: st.Op, State: st.State}); got != want || !around(st, at["snapshot-create-as"]) {
			t.Errorf("memory %t: step %+v, want %+v around the snapshot at %v", memory, st, want, at["snapshot-create-as"])
		}
		if _, err := os.Stat(filepath.Join(e.EvidenceDir, "lab-build", testBuild, "serial", "worker-snapshot", "d14", "worker-a.log")); memory == (err == nil) {
			t.Errorf("memory %t: serial log before the shutdown: %v", memory, err)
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
		// Only the disk snapshot takes the worker off its base state.
		if n, err := ReadNeedsRevert(e.StateDir, testBuild); err != nil || memory != (n == nil) || n != nil && n.Reason != "worker-snapshot" {
			t.Errorf("memory %t: needs-revert %+v, %v", memory, n, err)
		}
	}
}

// A revert marks the build for a base revert before it acts, and keeps
// the mark of a run that is there.
func TestWorkerRevertMarks(t *testing.T) {
	for _, run := range []string{"", "run-1"} {
		_, e := runningLab(t)
		if _, err := WorkerSnapshot(t.Context(), e, testBuild, "worker-a", "d14", true); err != nil {
			t.Fatal(err)
		}
		want := "worker-snapshot worker-a d14"
		if run != "" {
			want = run
			if err := MarkNeedsRevert(e.StateDir, testBuild, NeedsRevert{Schema: 1, RunID: run, Reason: "run-in-progress"}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := WorkerRevert(t.Context(), e, testBuild, "worker-a", "d14"); err != nil {
			t.Fatal(err)
		}
		if n, err := ReadNeedsRevert(e.StateDir, testBuild); err != nil || n == nil || n.RunID != want {
			t.Errorf("run %q: needs-revert %+v, %v; want run %s", run, n, err, want)
		}
	}
}

// A disk snapshot that fails after the shutdown starts the worker again;
// one whose reply was lost is deleted before it is taken again.
func TestWorkerSnapshotFails(t *testing.T) {
	h, e := runningLab(t)
	d := lab.DomainName("worker-a")
	h.lost[virshKey("snapshot-create-as", "--domain", d, "--name", "d14", "--description", "worker snapshot of worker-a", "--atomic")] = true
	if _, err := WorkerSnapshot(t.Context(), e, testBuild, "worker-a", "d14", false); err == nil || h.domains[d].state != "running" {
		t.Errorf("lost reply: %v, %s is %s; want an error and the worker running", err, d, h.domains[d].state)
	}
	h.lost = map[string]bool{}
	if _, err := WorkerSnapshot(t.Context(), e, testBuild, "worker-a", "d14", false); err == nil || h.domains[d].state != "running" {
		t.Errorf("again: %v, %s is %s; want snapshot exists and the worker running", err, d, h.domains[d].state)
	}
	if _, err := DeleteWorkerSnapshot(t.Context(), e, testBuild, "worker-a", "d14"); err != nil {
		t.Fatal(err)
	}
	if _, err := WorkerSnapshot(t.Context(), e, testBuild, "worker-a", "d14", false); err != nil {
		t.Errorf("after the delete: %v", err)
	}
}

// cancelable makes exec fail at once on a canceled context, as
// exec.CommandContext does.
func cancelable(exec lab.Exec) lab.Exec {
	return func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		return exec(ctx, argv, stdin)
	}
}

// A worker whose shutdown ended after labctl gave up, or after a cancel,
// is started again; one still running or shutting down is not. A start
// that fails is in the error.
func TestWorkerSnapshotStopFails(t *testing.T) {
	d := lab.DomainName("worker-a")
	for _, c := range []struct {
		name              string
		late              string
		cancel, failStart bool
		starts            int
		state             string
	}{
		{name: "shutdown ends late", late: "shut off", starts: 1, state: "running"},
		{name: "shutdown never ends", state: "running"},
		{name: "canceled", cancel: true, starts: 1, state: "running"},
		{name: "still shutting down", late: "in shutdown", state: "in shutdown"},
		{name: "start fails", late: "shut off", failStart: true, starts: 1, state: "shut off"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, e := runningLab(t)
			now := fakeClock(&e)
			e.Sleep = func(ctx context.Context, step time.Duration) error { *now = now.Add(step); return ctx.Err() }
			e.Exec = cancelable(e.Exec)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h.stuck[d] = !c.cancel
			if c.cancel {
				h.before[virshKey("shutdown", d)] = cancel
			}
			if c.failStart {
				h.fail[virshKey("start", d)] = &lab.ExitError{Code: 1, Stderr: "error: failed to start domain"}
			}
			if c.late != "" {
				// The second domstate at the limit comes after labctl gave up.
				limit, n := now.Add(shutdownLimit), 0
				h.before[virshKey("domstate", d)] = func() {
					if !now.Before(limit) {
						n++
					}
					if n == 2 {
						h.domains[d].state = c.late
					}
				}
			}
			_, err := WorkerSnapshot(ctx, e, testBuild, "worker-a", "d14", false)
			if err == nil || len(h.virshCalls("snapshot-create-as")) > 0 || c.failStart != strings.Contains(err.Error(), "failed to start domain") {
				t.Errorf("snapshot: %v, taken of %q; want an error and none taken", err, h.virshCalls("snapshot-create-as"))
			}
			if n := len(h.virshCalls("start")); n != c.starts || h.domains[d].state != c.state {
				t.Errorf("%d starts, %s is %s; want %d and %s", n, d, h.domains[d].state, c.starts, c.state)
			}
		})
	}
}

// A cancel while the disk snapshot is taken still starts the worker again.
func TestWorkerSnapshotCanceled(t *testing.T) {
	h, e := runningLab(t)
	e.Exec = cancelable(e.Exec)
	d := lab.DomainName("worker-a")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h.before[virshKey("snapshot-create-as", "--domain", d, "--name", "d14", "--description", "worker snapshot of worker-a", "--atomic")] = cancel
	if _, err := WorkerSnapshot(ctx, e, testBuild, "worker-a", "d14", false); !errors.Is(err, context.Canceled) || h.domains[d].state != "running" {
		t.Errorf("canceled snapshot: %v, %s is %s; want canceled and running", err, d, h.domains[d].state)
	}
}

// The start after a canceled step gives up after restartLimit when virsh
// does not answer.
func TestWorkerSnapshotRestartLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, e := runningLab(t)
		d := lab.DomainName("worker-a")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		h.before[virshKey("shutdown", d)] = cancel
		exec := cancelable(e.Exec)
		e.Exec = func(c context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
			if ctx.Err() != nil && c.Err() == nil {
				<-c.Done()
				return nil, nil, c.Err()
			}
			return exec(c, argv, stdin)
		}
		start := time.Now()
		_, err := WorkerSnapshot(ctx, e, testBuild, "worker-a", "d14", false)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != restartLimit {
			t.Errorf("restart that hangs: %v after %v; want a deadline after %v", err, time.Since(start), restartLimit)
		}
	})
}

// A snapshot taken paused is not reverted: nothing is saved, marked or
// changed.
func TestWorkerRevertPaused(t *testing.T) {
	h, e := runningLab(t)
	d := lab.DomainName("worker-a")
	h.snaps[d] = map[string]*fakeSnap{"d14": {state: "paused"}}
	if _, err := WorkerRevert(t.Context(), e, testBuild, "worker-a", "d14"); err == nil || !strings.Contains(err.Error(), "taken paused") {
		t.Errorf("revert: %v", err)
	}
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changed %q", c)
	}
	if n, _ := ReadNeedsRevert(e.StateDir, testBuild); n != nil {
		t.Errorf("needs-revert %+v", n)
	}
	if _, err := os.Stat(filepath.Join(e.EvidenceDir, "lab-build", testBuild, "serial", "worker-revert")); err == nil {
		t.Error("serial log saved")
	}
}

// A worker domain of another build is left alone.
func TestWorkerOtherBuild(t *testing.T) {
	h, e := runningLab(t)
	d := lab.DomainName("worker-a")
	h.domains[d].xml = domainXML("worker-a", "lab-other", "")
	h.snaps[d] = map[string]*fakeSnap{"d14": {state: "running"}}
	_, serr := WorkerSnapshot(t.Context(), e, testBuild, "worker-a", "d15", false)
	_, rerr := WorkerRevert(t.Context(), e, testBuild, "worker-a", "d14")
	_, derr := DeleteWorkerSnapshot(t.Context(), e, testBuild, "worker-a", "d14")
	for _, err := range []error{serr, rerr, derr} {
		if err == nil || !strings.Contains(err.Error(), `of lab build "lab-other"`) {
			t.Errorf("err %v, want the other build named", err)
		}
	}
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changed %q", c)
	}
	if n, _ := ReadNeedsRevert(e.StateDir, testBuild); n != nil {
		t.Errorf("needs-revert %+v", n)
	}
}

// A disk snapshot that libvirt took of a running worker is refused, and
// a memory one of a worker that was not running.
func TestWorkerSnapshotWantsState(t *testing.T) {
	for _, c := range []struct {
		memory bool
		state  string
	}{{false, "running"}, {true, "shut off"}} {
		h, e := runningLab(t)
		d := lab.DomainName("worker-a")
		h.before[virshKey("snapshot-create-as", "--domain", d, "--name", "d14", "--description", "worker snapshot of worker-a", "--atomic")] = func() {
			h.domains[d].state = c.state
		}
		if _, err := WorkerSnapshot(t.Context(), e, testBuild, "worker-a", "d14", c.memory); err == nil {
			t.Errorf("memory %t, taken %s: no error", c.memory, c.state)
		}
	}
}

// tickVirsh moves e's clock a second before and after each virsh call
// and returns when each verb last ran.
func tickVirsh(e *Env) map[string]time.Time {
	now := fakeClock(e)
	at := map[string]time.Time{}
	exec := e.Exec
	e.Exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if len(argv) > 5 && argv[2] == "virsh" {
			*now = now.Add(time.Second)
			at[argv[5]] = *now
			defer func() { *now = now.Add(time.Second) }()
		}
		return exec(ctx, argv, stdin)
	}
	return at
}

// around reports whether st began on tickVirsh's tick before t and ended
// on the one after it.
func around(st WorkerStep, t time.Time) bool {
	return st.Started.Equal(t.Add(-time.Second)) && st.Ended.Equal(t.Add(time.Second))
}

// A delete reads back that the snapshot is gone.
func TestDeleteWorkerSnapshot(t *testing.T) {
	h, e := runningLab(t)
	h.snap(testGen)
	at := tickVirsh(&e)
	d := lab.DomainName("worker-b")
	for _, back := range []bool{false, true} {
		if _, err := WorkerSnapshot(t.Context(), e, testBuild, "worker-b", "d14", true); err != nil {
			t.Fatal(err)
		}
		if back {
			h.before["env LC_ALL=C virsh -c qemu:///system snapshot-list "+d+" --name"] = func() { h.snaps[d]["d14"] = &fakeSnap{} }
		}
		st, err := DeleteWorkerSnapshot(t.Context(), e, testBuild, "worker-b", "d14")
		if back != (err != nil) || st.Op != "delete" || !around(st, at["snapshot-delete"]) {
			t.Errorf("snapshot back %t: step %+v, %v; want it around the delete at %v", back, st, err, at["snapshot-delete"])
		}
		if !back && (h.snaps[d]["d14"] != nil || h.current[d] != lab.SnapshotName) {
			t.Errorf("snapshot d14 is there, or %q is current", h.current[d])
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
		at := tickVirsh(&e)
		st, err := WorkerRevert(t.Context(), e, testBuild, "worker-a", "d14")
		if err != nil {
			t.Fatalf("memory %t: %v", memory, err)
		}
		if !around(st, at["snapshot-revert"]) {
			t.Errorf("memory %t: step %v to %v, revert at %v", memory, st.Started, st.Ended, at["snapshot-revert"])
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

// The worker commands print each step as JSON, refuse cp, and run under
// the lab lock their parent holds on -lock-fd.
func TestMainWorker(t *testing.T) {
	tempHome(t)
	for _, args := range [][]string{{"worker-snapshot", "-vm", "worker-a"}, {"worker-revert", "-name", "d14"}, {"worker-revert", "-vm", "worker-a", "-name", "d14", "-memory"}} {
		if code, _, stderr := mainRun(args...); code != 2 {
			t.Errorf("%q: exit %d, %s", args, code, stderr)
		}
	}
	h, e := baseLab(t)
	if s, err := LoadState(e.StateDir); err != nil || s.Pending.Publish() != nil {
		t.Fatal(err)
	}
	old := newEnv
	newEnv = func(flags, io.Writer) Env { return e }
	t.Cleanup(func() { newEnv = old })
	if code, stdout, stderr := mainRun("worker-snapshot", "-state", e.StateDir, "-vm", "cp", "-name", "d14"); code != 1 || stdout != "" || len(h.virshCalls("snapshot-create-as")) > 0 {
		t.Errorf("snapshot of cp: exit %d, stdout %q, %s; want 1 and nothing printed", code, stdout, stderr)
	}
	lock, err := Lock("d14", e.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if code, _, stderr := mainRun("worker-snapshot", "-state", e.StateDir, "-vm", "worker-a", "-name", "d14"); code != 1 || !strings.Contains(stderr, "locked") {
		t.Errorf("without -lock-fd while locked: exit %d, %s", code, stderr)
	}
	for _, c := range []struct {
		args      []string
		op, state string
	}{
		{[]string{"worker-snapshot", "-memory"}, "snapshot", "running"},
		{[]string{"worker-revert"}, "revert", "running"},
		{[]string{"worker-snapshot-delete"}, "delete", ""},
	} {
		fd, err := syscall.Dup(int(lock.Fd()))
		if err != nil {
			t.Fatal(err)
		}
		args := append(c.args, "-state", e.StateDir, "-vm", "worker-a", "-name", "d14", "-lock-fd", strconv.Itoa(fd))
		code, stdout, stderr := mainRun(args...)
		var st WorkerStep
		if err := json.Unmarshal([]byte(stdout), &st); code != 0 || err != nil || st.Op != c.op || st.State != c.state || st.VM != "worker-a" || st.Name != "d14" {
			t.Errorf("%q: exit %d, %s, step %+v, %v", args, code, stderr, st, err)
		}
	}
}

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
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// forUp sets the commit and build ID up uses and the phases it runs:
// with none given, those before checks, which only reads and which the
// build host fake does not answer.
func forUp(t *testing.T, phases ...upPhase) {
	t.Helper()
	oldCommit, oldID, oldPhases := commit, newBuildID, upPhases
	commit = testCommit
	newBuildID = func(time.Time) (string, error) { return testBuild, nil }
	if phases == nil {
		phases = upPhases[:len(upPhases)-1]
	}
	upPhases = phases
	t.Cleanup(func() { commit, newBuildID, upPhases = oldCommit, oldID, oldPhases })
}

func TestUpOrder(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	var seen []string
	noBuild := func(step string) func() {
		return func() {
			if _, err := os.Stat(filepath.Join(e.StateDir, "builds")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a build exists at %s: %v", step, err)
			}
			seen = append(seen, step)
		}
	}
	h.before[virshKey("list", "--all", "--name")] = noBuild("discover")
	h.before["chronyc -c tracking"] = noBuild("prereq")
	forUp(t, upPhase{"boot-files", func(_ context.Context, u *upRun) error {
		for _, p := range []string{"pending", "builds/" + testBuild + "/state.json", "builds/" + testBuild + "/resources.json",
			"builds/" + testBuild + "/host/etc-baseline.json", "builds/" + testBuild + "/host/tables-before-prereq.txt",
			"builds/" + testBuild + "/host/tables-before-boot-files.txt"} {
			if _, err := os.Stat(filepath.Join(e.StateDir, p)); err != nil {
				t.Errorf("at the first phase: %v", err)
			}
		}
		if s := load(t, e.StateDir); buildOf(s.Pending) != testBuild+"/pending" || s.Current != nil {
			t.Errorf("at the first phase: pending %s, current %s", buildOf(s.Pending), buildOf(s.Current))
		}
		if c := h.changing(); len(c) != 0 {
			t.Errorf("changed the host before the first phase: %q", c)
		}
		seen = append(seen, "boot-files")
		return nil
	}})
	rec, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(slices.Compact(seen), ",") != "discover,prereq,boot-files" {
		t.Errorf("order %q", seen)
	}
	if s := load(t, e.StateDir); buildOf(s.Current) != testBuild+"/ready" || s.Pending != nil {
		t.Errorf("after up: current %s, pending %s", buildOf(s.Current), buildOf(s.Pending))
	}
	var names []string
	for _, p := range rec.Phases {
		names = append(names, p.Name)
	}
	if rec.BuildID != testBuild || rec.Commit != testCommit || strings.Join(names, ",") != "prereq,boot-files" || !rec.Phases[1].OK ||
		rec.Phases[1].Lows == nil || rec.Phases[1].Lows.MemAvailableKiB != 41943040 || rec.Phases[1].Lows.Samples < 2 {
		t.Errorf("record %+v", rec)
	}
	var states []string
	for _, s := range rec.HostStates {
		states = append(states, s.Phase)
	}
	if strings.Join(states, ",") != "before:prereq,before:boot-files,after:boot-files" {
		t.Errorf("host states %q", states)
	}
}

func TestUpRefusedLeavesEverything(t *testing.T) {
	for name, change := range map[string]func(*fakeHost, fstest.MapFS, Env){
		"current exists": func(_ *fakeHost, _ fstest.MapFS, e Env) {
			a, err := NewAttempt(e.StateDir, otherBuild, prereqRaw())
			if err == nil {
				err = a.Publish()
			}
			if err != nil {
				t.Fatal(err)
			}
		},
		"pending exists": func(_ *fakeHost, _ fstest.MapFS, e Env) {
			if _, err := NewAttempt(e.StateDir, otherBuild, prereqRaw()); err != nil {
				t.Fatal(err)
			}
		},
		"lab resources found": func(h *fakeHost, _ fstest.MapFS, _ Env) { h.labNetworks("") },
		"unknown": func(h *fakeHost, _ fstest.MapFS, _ Env) {
			h.lstatErr["/var/lib/libvirt/images/dravoip-lab"] = syscall.EIO
		},
		"foreign": func(h *fakeHost, _ fstest.MapFS, _ Env) { h.labDomains(otherBuild) },
		"prereq item": func(_ *fakeHost, r fstest.MapFS, _ Env) {
			setFile(r, "proc/sys/net/ipv4/ip_forward", "0\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			root, _ := newHostReads(t, h)
			e := upEnv(h)
			change(h, root, e)
			before := tree(t, e.StateDir)
			ran := false
			forUp(t, upPhase{"boot-files", func(context.Context, *upRun) error { ran = true; return nil }})
			if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err == nil {
				t.Error("up did not refuse")
			}
			if after := tree(t, e.StateDir); !maps.Equal(before, after) || ran {
				t.Errorf("state directory changed: %v to %v, phases ran %t", slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after)), ran)
			}
			if c := h.changing(); len(c) != 0 {
				t.Errorf("changed the host: %q", c)
			}
		})
	}
}

func TestUpFailedPhase(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	forUp(t, upPhase{"boot-files", func(context.Context, *upRun) error { return nil }},
		upPhase{"disks", func(context.Context, *upRun) error { return errors.New("qemu-img failed") }},
		upPhase{"seeds", func(context.Context, *upRun) error { t.Error("ran after a failure"); return nil }})
	rec, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"})
	if err == nil || !strings.Contains(err.Error(), "disks: qemu-img failed") {
		t.Errorf("up: %v", err)
	}
	s := load(t, e.StateDir)
	if s.Current != nil || buildOf(s.Pending) != testBuild+"/failed" || s.Pending.StateFile.Phase != "disks" {
		t.Errorf("current %s, pending %s", buildOf(s.Current), buildOf(s.Pending))
	}
	if last := rec.Phases[len(rec.Phases)-1]; last.Name != "disks" || last.OK || last.Error != "qemu-img failed" || last.Lows == nil {
		t.Errorf("last phase %+v", last)
	}
}

// TestUpAptHolds holds a package during the first phase, and has one whose
// hold outlived its removal.
func TestUpAptHolds(t *testing.T) {
	for _, fails := range []bool{false, true} {
		h := newFakeHost(t)
		newHostReads(t, h)
		h.out["apt-mark showhold"] = "gone\nqemu-utils\n"
		h.out[heldCmd+" gone libvirt-clients qemu-utils"] = "hn \tgone\t\t\nhi \tlibvirt-clients\t11.3.0-3\tamd64\nhi \tqemu-utils\t1:10.0.13+ds-0+deb13u1\tamd64\n"
		e := upEnv(h)
		forUp(t, upPhase{"boot-files", func(context.Context, *upRun) error {
			h.out["apt-mark showhold"] = "gone\nlibvirt-clients\nqemu-utils\n"
			return nil
		}}, upPhase{"disks", func(context.Context, *upRun) error {
			if fails {
				return errors.New("qemu-img failed")
			}
			return nil
		}})
		if _, err := Up(t.Context(), e, UpOptions{VMUser: "dravoip"}); (err != nil) != fails {
			t.Fatalf("up with fails %v: %v", fails, err)
		}
		var rec lab.BuildRecord
		if err := readJSON(filepath.Join(e.StateDir, "builds", testBuild, "build.json"), &rec); err != nil {
			t.Fatal(err)
		}
		set := []lab.Deb{{Name: "libvirt-clients", Version: "11.3.0-3", Arch: "amd64"}, {Name: "qemu-utils", Version: "1:10.0.13+ds-0+deb13u1", Arch: "amd64"}}
		if !slices.Equal(rec.AptHoldsBefore, []string{"gone", "qemu-utils"}) || !slices.Equal(rec.AptHoldsAdded, []string{"libvirt-clients"}) ||
			!slices.Equal(rec.AptHoldSet, set) {
			t.Errorf("fails %v: holds before %q, added %q, set %+v", fails, rec.AptHoldsBefore, rec.AptHoldsAdded, rec.AptHoldSet)
		}
	}
}

func TestUpNeedsCommit(t *testing.T) {
	h := newFakeHost(t)
	forUp(t)
	commit = "798016d"
	if _, err := Up(context.Background(), upEnv(h), UpOptions{}); err == nil || len(h.calls) != 0 {
		t.Errorf("up with a short commit: %v, %d calls", err, len(h.calls))
	}
}

// keyPhase writes a private key into the build, as the seeds phase does.
var keyPhase = upPhase{"seeds", func(_ context.Context, u *upRun) error {
	p := filepath.Join(u.a.dir(), "ssh", "id_ed25519")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte("key of "+u.rec.BuildID), 0o600)
}}

func TestUpPublishesCurrentLast(t *testing.T) {
	ok := func(context.Context, *upRun) error { return nil }
	names := []string{"boot-files", "disks", "seeds", "networks"}
	for i, failing := range names {
		t.Run(failing, func(t *testing.T) {
			h := newFakeHost(t)
			newHostReads(t, h)
			e := upEnv(h)
			var phases []upPhase
			for j, n := range names {
				run := ok
				if j == i {
					run = func(context.Context, *upRun) error { return errors.New("failed at " + n) }
				}
				phases = append(phases, upPhase{n, run})
			}
			forUp(t, phases...)
			if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err == nil {
				t.Fatal("no error")
			}
			s := load(t, e.StateDir)
			if s.Current != nil || buildOf(s.Pending) != testBuild+"/failed" || s.Pending.StateFile.Phase != failing {
				t.Errorf("current %s, pending %s", buildOf(s.Current), buildOf(s.Pending))
			}
			if b, err := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "build.json")); err != nil || !strings.Contains(string(b), "failed at "+failing) {
				t.Errorf("build.json %s %v", b, err)
			}
		})
	}
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	forUp(t, upPhase{"boot-files", ok}, keyPhase)
	if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err != nil {
		t.Fatal(err)
	}
	if s := load(t, e.StateDir); buildOf(s.Current) != testBuild+"/ready" || s.Pending != nil {
		t.Errorf("current %s, pending %s", buildOf(s.Current), buildOf(s.Pending))
	}
	rec, err := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "build.json"))
	if err != nil {
		t.Fatal(err)
	}
	if ev, err := os.ReadFile(filepath.Join(e.EvidenceDir, "lab-build", testBuild, "build.json")); err != nil || string(ev) != string(rec) {
		t.Errorf("evidence copy differs: %v", err)
	}
	if !strings.Contains(string(rec), `"hostRole": "lab-host"`) || strings.Contains(string(rec), e.StateDir) {
		t.Errorf("build.json %s", rec)
	}
}

func TestUpCrashAroundPublish(t *testing.T) {
	for _, stop := range []string{"state", "current", "pending"} {
		t.Run(stop, func(t *testing.T) {
			h := newFakeHost(t)
			newHostReads(t, h)
			e := upEnv(h)
			forUp(t, keyPhase)
			interruptAt(t, stop)
			_, _ = Up(context.Background(), e, UpOptions{VMUser: "dravoip"})
			if s := load(t, e.StateDir); s.Current == nil && s.Pending == nil {
				t.Error("a build with resources and neither current nor pending")
			}
		})
	}
	// Stopped after host/, before pending: a directory without a pointer,
	// which is no build, and up runs again.
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	forUp(t, keyPhase)
	stopped := interruptAt(t, "host")
	if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err == nil || len(*stopped) != 1 {
		t.Fatalf("up stopped at host: %v", err)
	}
	if s := load(t, e.StateDir); s.Current != nil || s.Pending != nil {
		t.Error("a pointer after stopping before pending")
	}
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changed the host: %q", c)
	}
	interruptAt(t, "")
	newBuildID = func(time.Time) (string, error) { return otherBuild, nil }
	if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err != nil {
		t.Errorf("up after a stop before pending: %v", err)
	}
	// Stopped right after pending: down in a new process finds the
	// baseline and cleans up.
	h = newFakeHost(t)
	newHostReads(t, h)
	e = upEnv(h)
	_, raw, err := prereq(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewAttempt(e.StateDir, testBuild, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := Down(context.Background(), e, DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if s := load(t, e.StateDir); s.Pending != nil || s.Current != nil {
		t.Errorf("a pointer after down: %s %s", buildOf(s.Pending), buildOf(s.Current))
	}
}

func TestUpSecondRunRefused(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	forUp(t, keyPhase)
	if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err != nil {
		t.Fatal(err)
	}
	before := tree(t, e.StateDir)
	newBuildID = func(time.Time) (string, error) { return otherBuild, nil }
	if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err == nil || !strings.Contains(err.Error(), "not-clean") {
		t.Errorf("second up: %v", err)
	}
	if after := tree(t, e.StateDir); !maps.Equal(before, after) {
		t.Error("the second up changed the state directory")
	}
	if _, err := Down(context.Background(), e, DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.StateDir, "builds", testBuild, "ssh")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the first build's keys are left: %v", err)
	}
}

func TestUpFailedRecordNamesNoPaths(t *testing.T) {
	check := func(t *testing.T, e Env) {
		t.Helper()
		home, _ := os.UserHomeDir()
		ev, err := os.ReadFile(filepath.Join(e.EvidenceDir, "lab-build", testBuild, "build.json"))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{e.StateDir, e.EvidenceDir, home} {
			if strings.Contains(string(ev), p) {
				t.Errorf("evidence build.json names %s", p)
			}
		}
		if st, err := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "state.json")); err != nil || !strings.Contains(string(st), e.StateDir) {
			t.Errorf("state.json lost the full message: %s %v", st, err)
		}
	}
	for _, name := range []string{"boot-files", "disks", "seeds", "networks", "table", "injector", "domains", "first-boot", "cluster", "images"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			h := newFakeHost(t)
			newHostReads(t, h)
			e := upEnv(h)
			home, _ := os.UserHomeDir()
			forUp(t, upPhase{name, func(context.Context, *upRun) error {
				return fmt.Errorf("failed in %s/builds, %s/lab-build and %s/.cache", e.StateDir, e.EvidenceDir, home)
			}})
			if _, err := Up(context.Background(), e, UpOptions{VMUser: "dravoip"}); err == nil {
				t.Fatal("up did not fail")
			}
			check(t, e)
		})
	}
	// A real failure: debugfs leaves no grub.cfg in the work directory.
	l := newBuildHost(t)
	l.tl.skip = "grub.cfg"
	forUp(t)
	if err := l.up(); err == nil {
		t.Fatal("up did not fail")
	}
	check(t, l.e)
}

func TestUpSnapshotPhase(t *testing.T) {
	h := newSnapHost(t)
	clear(h.domains)
	h.bootable()
	newHostReads(t, h.fakeHost)
	e := h.env()
	fakeClock(&e)
	forUp(t, upPhase{"domains", func(_ context.Context, u *upRun) error {
		h.labDomains(u.rec.BuildID)
		h.labFiles()
		return nil
	}})
	h.before[virshKey("shutdown", "dravoip-lab-ua-2")] = func() {
		if s := load(t, e.StateDir); buildOf(s.Pending) != testBuild+"/pending" || s.Current != nil {
			t.Errorf("at the snapshot: current %s, pending %s", buildOf(s.Current), buildOf(s.Pending))
		}
	}
	rec, err := Up(t.Context(), e, UpOptions{VMUser: "dravoip", Snapshot: true})
	if err != nil {
		t.Fatal(err)
	}
	if last := rec.Phases[len(rec.Phases)-1]; last.Name != "snapshot" || !last.OK {
		t.Errorf("last phase %+v; want snapshot, ok", last)
	}
	if st, err := ReadSnapshotStatus(e.StateDir, testBuild); err != nil || !st.Baseline || st.Generation != testGen {
		t.Errorf("snapshot status %+v, %v; want a base snapshot of generation %s", st, err, testGen)
	}
	if s := load(t, e.StateDir); buildOf(s.Current) != testBuild+"/ready" {
		t.Errorf("after up: current %s; want %s/ready", buildOf(s.Current), testBuild)
	}
	if got := h.virshCalls("snapshot-create-as"); !slices.Equal(got, labDownOrder) {
		t.Errorf("created %q; want %q", got, labDownOrder)
	}
}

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
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func mainRun(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := Main(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestMainUsage(t *testing.T) {
	tempHome(t)
	for _, args := range [][]string{{}, {"nope"}, {"revert", "-x"}, {"revert", "-uri", "qemu+ssh://x/system"}, {"revert", "extra"},
		{"up", "-disk-cache", "none"}, {"revert", "-disk-cache", "unsafe"}} {
		if code, _, stderr := mainRun(args...); code != 2 || !strings.Contains(stderr, "usage: labctl") {
			t.Errorf("%q: exit %d, %s", args, code, stderr)
		}
	}
}

// labctl takes the flags of every script line that quotes its path and names a subcommand.
func TestScriptArgs(t *testing.T) {
	call := regexp.MustCompile(`labctl" ([a-z-]+)([^>|&;\n]*)`)
	n := 0
	for _, dir := range []string{"../../../hack/lab", "../../e2e/*", "../../e2e/*/*"} {
		files, err := filepath.Glob(dir + "/*.sh")
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range call.FindAllStringSubmatch(string(b), -1) {
				n++
				if _, err := parseFlags(m[1], strings.Fields(m[2])); err != nil {
					t.Errorf("%s: labctl %s%s: %v", file, m[1], m[2], err)
				}
			}
		}
	}
	if n == 0 {
		t.Error("no script runs labctl")
	}
}

func TestMainVersion(t *testing.T) {
	code, out, _ := mainRun("version")
	if code != 0 || out != "commit unknown\ndirty unknown\ndescribe unknown\n" {
		t.Errorf("exit %d, %q", code, out)
	}
}

func TestMainStateDir(t *testing.T) {
	home := tempHome(t)
	state := filepath.Join(home, "state")
	if code, _, stderr := mainRun("revert", "-state", state); code != 1 || !strings.Contains(stderr, "no current lab build") {
		t.Errorf("exit %d, %s", code, stderr)
	}
	if fi, err := os.Stat(state); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("state directory %v, %v", fi.Mode(), err)
	}
	if err := os.Chmod(state, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := mainRun("revert", "-state", state); code != 1 || !strings.Contains(stderr, "wider than 0700") {
		t.Errorf("exit %d, %s", code, stderr)
	}
}

func TestMainRevert(t *testing.T) {
	tempHome(t)
	h, e := baseLab(t)
	if s, err := LoadState(e.StateDir); err != nil || s.Pending.Publish() != nil {
		t.Fatal(err)
	}
	old := newEnv
	newEnv = func(flags, io.Writer) Env { return e }
	t.Cleanup(func() { newEnv = old })
	lock, err := Lock("up", e.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := mainRun("revert", "-state", e.StateDir); code != 1 || !strings.Contains(stderr, "locked") {
		t.Errorf("revert while locked: exit %d, %s", code, stderr)
	}
	_ = lock.Close()
	if code, _, stderr := mainRun("revert", "-state", e.StateDir); code != 0 {
		t.Fatalf("exit %d, %s", code, stderr)
	}
	if got := h.virshCalls("snapshot-revert"); len(got) != 5 {
		t.Errorf("reverted %q", got)
	}
	if n, err := ReadNeedsRevert(e.StateDir, testBuild); n != nil || err != nil {
		t.Errorf("needs-revert %+v, %v", n, err)
	}
}

func TestMainRelativeState(t *testing.T) {
	tempHome(t)
	t.Chdir(t.TempDir())
	var state string
	old := newEnv
	newEnv = func(f flags, log io.Writer) Env {
		state = f.state
		return old(f, log)
	}
	t.Cleanup(func() { newEnv = old })
	if code, _, stderr := mainRun("revert", "-state", "state"); code != 1 || !strings.Contains(stderr, "no current lab build") || !filepath.IsAbs(state) {
		t.Errorf("exit %d, %s; state directory %q, want an absolute path", code, stderr, state)
	}
}

func TestMainUp(t *testing.T) {
	// Without -base-image, Up takes the cached one; a relative one is
	// taken from the working directory.
	t.Chdir(t.TempDir())
	cwd, _ := os.Getwd()
	for _, c := range []struct{ arg, want, cache string }{{"", "", ""}, {"base.qcow2", filepath.Join(cwd, "base.qcow2"), "unsafe"}} {
		tempHome(t)
		h := newFakeHost(t)
		newHostReads(t, h)
		e := upEnv(h)
		old := newEnv
		newEnv = func(flags, io.Writer) Env { return e }
		t.Cleanup(func() { newEnv = old })
		var got UpOptions
		forUp(t, upPhase{"boot-files", func(_ context.Context, u *upRun) error { got = u.o; return nil }})
		args := []string{"up", "-state", e.StateDir, "-vm-user", "lab"}
		if c.arg != "" {
			args = append(args, "-base-image", c.arg, "-disk-cache", c.cache)
		}
		if code, _, stderr := mainRun(args...); code != 0 {
			t.Fatalf("%q: exit %d, %s", args, code, stderr)
		}
		if want := (UpOptions{BaseImage: c.want, VMUser: "lab", DiskCache: c.cache}); got != want {
			t.Errorf("%q: up options %+v, want %+v", args, got, want)
		}
		if s := load(t, e.StateDir); buildOf(s.Current) != testBuild+"/ready" {
			t.Errorf("%q: current %s", args, buildOf(s.Current))
		}
	}
}

// useEnv makes Main use e until the test ends.
func useEnv(t *testing.T, e Env) {
	old := newEnv
	newEnv = func(flags, io.Writer) Env { return e }
	t.Cleanup(func() { newEnv = old })
}

func TestMainRebuild(t *testing.T) {
	h, e := rebuildHost(t, "sha256:1111")
	home := os.Getenv("HOME") // rebuildHost's
	useEnv(t, e)
	bin := t.TempDir()
	old := besideLabctl
	besideLabctl = func(name string) (string, error) { return filepath.Join(bin, name), nil }
	t.Cleanup(func() { besideLabctl = old })
	if code, _, stderr := mainRun("rebuild", "-times", "0"); code != 2 {
		t.Errorf("-times 0: exit %d, %s", code, stderr)
	}
	code, _, stderr := mainRun("rebuild", "-state", e.StateDir, "-times", "2", "-m01")
	if code != 1 || !strings.Contains(stderr, "no g0run") || len(h.changing()) != 0 {
		t.Errorf("without g0run: exit %d, %s, changes %q", code, stderr, h.changing())
	}
	// This g0run keeps its arguments and whether fd 3 is the lab lock,
	// held, then fails.
	script := "#!/bin/sh\necho \"$@\" > " + bin + "/argv\n" +
		"[ /proc/self/fd/3 -ef " + home + "/.dra-voip-lab.lock ] && grep -q 'FLOCK.*WRITE' /proc/self/fdinfo/3 && echo held > " + bin + "/lock\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "g0run"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = mainRun("rebuild", "-state", e.StateDir, "-times", "2", "-m01", "-disk-cache", "unsafe")
	if code != 1 || !strings.Contains(stderr, "lab rebuild 1: m01: m01/exit-status: g0run exited 1") {
		t.Errorf("exit %d, %s; want 1, lab rebuild 1: m01: m01/exit-status: g0run exited 1", code, stderr)
	}
	argv, _ := os.ReadFile(filepath.Join(bin, "argv"))
	if want := "lab m01 -state " + e.StateDir + " -out " + filepath.Join(e.EvidenceDir, "G0"); !strings.HasPrefix(string(argv), want) ||
		!strings.HasSuffix(string(argv), " -duration 20s -lock-fd 3\n") {
		t.Errorf("g0run ran with %q; want %q ... -duration 20s -lock-fd 3", argv, want)
	}
	if held, _ := os.ReadFile(filepath.Join(bin, "lock")); string(held) != "held\n" {
		t.Error("fd 3 of g0run is not the held lab lock")
	}
	if got := h.virshCalls("snapshot-create-as"); len(got) != 5 {
		t.Errorf("one cycle took %d base snapshots, want 5", len(got))
	}
	// The new build has the disk cache of this rebuild.
	b, err := os.ReadFile(filepath.Join(load(t, e.StateDir).Current.dir(), "build.json"))
	if err != nil || !strings.Contains(string(b), `"diskCache": "unsafe"`) {
		t.Errorf("new build.json has no diskCache unsafe: %v\n%s", err, b)
	}
}

func TestOneBaselinePerPath(t *testing.T) {
	tempHome(t)
	h := newSnapHost(t)
	clear(h.domains)
	h.bootable()
	newHostReads(t, h.fakeHost)
	e := h.env()
	fakeClock(&e)
	useEnv(t, e)
	forUp(t, upPhase{"domains", func(_ context.Context, u *upRun) error {
		h.labDomains(u.rec.BuildID)
		h.labFiles()
		return nil
	}})
	if code, _, stderr := mainRun("up", "-state", e.StateDir); code != 0 || len(h.virshCalls("snapshot-create-as")) != 0 {
		t.Errorf("up: exit %d, %s; %d base snapshots, want 0", code, stderr, len(h.virshCalls("snapshot-create-as")))
	}
	if code, _, stderr := mainRun("snapshot", "-state", e.StateDir); code != 0 || len(h.virshCalls("snapshot-create-as")) != 5 {
		t.Errorf("snapshot: exit %d, %s; %d base snapshots, want 5", code, stderr, len(h.virshCalls("snapshot-create-as")))
	}

	h, e = rebuildHost(t, "sha256:1111")
	useEnv(t, e)
	if code, _, stderr := mainRun("rebuild", "-state", e.StateDir, "-times", "2"); code != 0 {
		t.Fatalf("rebuild: exit %d, %s", code, stderr)
	}
	if got := h.virshCalls("snapshot-create-as"); len(got) != 10 {
		t.Errorf("two cycles took %d base snapshots, want 10", len(got))
	}
	for d, snaps := range h.snaps {
		if s := snaps[lab.SnapshotName]; s == nil || s.desc != rebuildIDs[1]+"/1" {
			t.Errorf("%s has base snapshot %+v; want one with description %s/1", d, s, rebuildIDs[1])
		}
	}
	// Without -m01 a cycle runs but does not count.
	for _, id := range rebuildIDs {
		var r RebuildRecord
		if err := readJSON(filepath.Join(e.EvidenceDir, "G0", "lab-build", "rebuild-"+id+".json"), &r); err != nil || !r.OK || r.Counted {
			t.Errorf("record of %s: ok %v, counted %v, %v; want ok, not counted", id, r.OK, r.Counted, err)
		}
	}
}

func TestMainCheck(t *testing.T) {
	tempHome(t)
	h := newVMHost(t)
	e := h.checkedLab(h.builtLab())
	useEnv(t, e)
	lock, err := Lock("up", e.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := mainRun("check", "-state", e.StateDir); code != 1 || !strings.Contains(stderr, "locked") {
		t.Errorf("check while locked: exit %d, %s; want 1, locked", code, stderr)
	}
	_ = lock.Close()
	code, stdout, stderr := mainRun("check", "-state", e.StateDir)
	if code != 0 || !strings.Contains(stdout, "ok epsilon/ua-1\n") {
		t.Errorf("exit %d, stdout %q, stderr %s; want 0 and the checks on stdout", code, stdout, stderr)
	}
}

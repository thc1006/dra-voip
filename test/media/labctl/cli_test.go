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
	"strings"
	"testing"
)

func mainRun(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := Main(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestMainUsage(t *testing.T) {
	tempHome(t)
	for _, args := range [][]string{{}, {"nope"}, {"revert", "-x"}, {"revert", "-uri", "qemu+ssh://x/system"}, {"revert", "extra"}} {
		if code, _, stderr := mainRun(args...); code != 2 || !strings.Contains(stderr, "usage: labctl") {
			t.Errorf("%q: exit %d, %s", args, code, stderr)
		}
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
	for _, c := range []struct{ arg, want string }{{"", ""}, {"base.qcow2", filepath.Join(cwd, "base.qcow2")}} {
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
			args = append(args, "-base-image", c.arg)
		}
		if code, _, stderr := mainRun(args...); code != 0 {
			t.Fatalf("%q: exit %d, %s", args, code, stderr)
		}
		if want := (UpOptions{BaseImage: c.want, VMUser: "lab"}); got != want {
			t.Errorf("%q: up options %+v, want %+v", args, got, want)
		}
		if s := load(t, e.StateDir); buildOf(s.Current) != testBuild+"/ready" {
			t.Errorf("%q: current %s", args, buildOf(s.Current))
		}
	}
}

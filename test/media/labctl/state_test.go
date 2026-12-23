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
	"syscall"
	"testing"
)

const (
	testBuild  = "lab-20261207T010203Z-a1b2"
	otherBuild = "lab-20261207T040506Z-c3d4"
)

func prereqRaw() HostRaw {
	return HostRaw{Phase: "before:prereq", Ruleset: []byte("table inet filter {\n}\n"), Tables: []byte("table inet filter\n"),
		IPRule: []byte("0: from all lookup local\n"), Table52: []byte(""), EtcBaseline: []byte(`{"appArmor":{},"qemu":{}}`)}
}

// interruptAt makes the step named stop return an error, as if the process
// ended there, and records the steps run.
func interruptAt(t *testing.T, stop string) *[]string {
	t.Helper()
	var steps []string
	old := interrupt
	interrupt = func(step string) error {
		steps = append(steps, step)
		if step == stop {
			return errors.New("interrupted at " + step)
		}
		return nil
	}
	t.Cleanup(func() { interrupt = old })
	return &steps
}

func load(t *testing.T, dir string) State {
	t.Helper()
	s, err := LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func buildOf(a *Attempt) string {
	if a == nil {
		return ""
	}
	return a.StateFile.BuildID + "/" + string(a.StateFile.State)
}

func TestNewAttemptExclusive(t *testing.T) {
	dir := t.TempDir()
	if _, err := NewAttempt(dir, testBuild, prereqRaw()); err != nil {
		t.Fatal(err)
	}
	if _, err := NewAttempt(dir, testBuild, prereqRaw()); err == nil {
		t.Error("a second attempt with the same build ID was made")
	}
	if _, err := NewAttempt(dir, otherBuild, prereqRaw()); err == nil {
		t.Error("a second attempt was made while one is pending")
	}
	if s := load(t, dir); buildOf(s.Pending) != testBuild+"/pending" || s.Current != nil {
		t.Errorf("state %s %s, want only %s pending", buildOf(s.Current), buildOf(s.Pending), testBuild)
	}
	for _, id := range []string{"", ".", "..", "a/b", "lab x"} {
		if _, err := NewAttempt(t.TempDir(), id, prereqRaw()); err == nil {
			t.Errorf("build ID %q was taken", id)
		}
	}
}

func TestNewAttemptHostBeforePending(t *testing.T) {
	dir := t.TempDir()
	raw := prereqRaw()
	if _, err := NewAttempt(dir, testBuild, raw); err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(dir, "builds", testBuild, "host")
	for name, want := range map[string][]byte{"tables-before-prereq.txt": raw.Tables, "etc-baseline.json": raw.EtcBaseline,
		"ruleset-before-prereq.txt": raw.Ruleset, "ip-rule-before-prereq.txt": raw.IPRule, "table52-before-prereq.txt": raw.Table52} {
		if got, err := os.ReadFile(filepath.Join(host, name)); err != nil || string(got) != string(want) {
			t.Errorf("host/%s: %q %v, want %q", name, got, err, want)
		}
	}

	for name, fail := range map[string]func(t *testing.T){
		"host write fails": func(t *testing.T) { failWrites(t, "tables-before-prereq.txt") },
		"stopped at host":  func(t *testing.T) { interruptAt(t, "host") },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			fail(t)
			if _, err := NewAttempt(dir, testBuild, raw); err == nil {
				t.Fatal("NewAttempt did not fail")
			}
			if _, err := os.Lstat(filepath.Join(dir, "pending")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("pending: %v, want none", err)
			}
			if s := load(t, dir); s.Current != nil || s.Pending != nil {
				t.Errorf("state %s %s, want no build", buildOf(s.Current), buildOf(s.Pending))
			}
		})
	}

	for name, raw := range map[string]HostRaw{
		"after prereq":    {Phase: "after:prereq", EtcBaseline: raw.EtcBaseline},
		"no etc baseline": {Phase: "before:prereq"},
		"etc {}":          {Phase: "before:prereq", EtcBaseline: []byte(`{}`)},
		"etc unknown key": {Phase: "before:prereq", EtcBaseline: []byte(`{"appArmor":{},"qemu":{},"x":1}`)},
	} {
		if _, err := NewAttempt(t.TempDir(), testBuild, raw); err == nil {
			t.Errorf("%s: NewAttempt took it", name)
		}
	}
}

// failWrites makes the write of the file named base stop halfway with
// ENOSPC.
func failWrites(t *testing.T, base string) {
	t.Helper()
	old := writeData
	writeData = func(f *os.File, b []byte) (int, error) {
		if !isTemp(f.Name(), base) {
			return old(f, b)
		}
		n, _ := old(f, b[:len(b)/2])
		return n, syscall.ENOSPC
	}
	t.Cleanup(func() { writeData = old })
}

// isTemp reports whether p is a temporary file for a file named base.
func isTemp(p, base string) bool {
	return strings.HasPrefix(filepath.Base(p), "."+base+".tmp-")
}

func TestStateTransitions(t *testing.T) {
	dir := t.TempDir()
	a, err := NewAttempt(dir, testBuild, prereqRaw())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Publish(); err != nil {
		t.Fatal(err)
	}
	if s := load(t, dir); buildOf(s.Current) != testBuild+"/ready" || s.Pending != nil {
		t.Errorf("after Publish: %s %s", buildOf(s.Current), buildOf(s.Pending))
	}
	if err := a.Fail("checks", errors.New("late")); err == nil {
		t.Error("a ready build failed")
	}
	if err := a.Publish(); err == nil {
		t.Error("a ready build was published again")
	}

	dir = t.TempDir()
	a, err = NewAttempt(dir, testBuild, prereqRaw())
	if err != nil {
		t.Fatal(err)
	}
	// A failure that LoadState could not read back would leave the build
	// unknown for good.
	for phase, err := range map[string]error{"": errors.New("boom"), "Cluster": errors.New("boom"), "cluster": nil} {
		if err := a.Fail(phase, err); err == nil {
			t.Errorf("Fail(%q, %v) passed", phase, err)
		}
	}
	if s := load(t, dir); buildOf(s.Pending) != testBuild+"/pending" {
		t.Fatalf("after refused failures: %s", buildOf(s.Pending))
	}
	if err := a.Fail("cluster", errors.New("kubeadm init timed out")); err != nil {
		t.Fatal(err)
	}
	s := load(t, dir)
	if buildOf(s.Pending) != testBuild+"/failed" || s.Current != nil {
		t.Fatalf("after Fail: %s %s", buildOf(s.Current), buildOf(s.Pending))
	}
	if f := s.Pending.StateFile; f.Phase != "cluster" || f.Error != "kubeadm init timed out" {
		t.Errorf("failed state %+v", f)
	}
	if err := a.Publish(); err == nil {
		t.Error("a failed build was published")
	}
}

func TestPublishOrder(t *testing.T) {
	for _, c := range []struct {
		stop, current, pending string
	}{
		{stop: "state", pending: testBuild + "/ready"},
		{stop: "current", current: testBuild + "/ready", pending: testBuild + "/ready"},
		{stop: "none", current: testBuild + "/ready"},
	} {
		dir := t.TempDir()
		a, err := NewAttempt(dir, testBuild, prereqRaw())
		if err != nil {
			t.Fatal(err)
		}
		steps := interruptAt(t, c.stop)
		err = a.Publish()
		if (err == nil) != (c.stop == "none") {
			t.Errorf("stop at %s: Publish: %v", c.stop, err)
		}
		if want := []string{"state", "current", "pending"}; c.stop == "none" && !slices.Equal(*steps, want) {
			t.Errorf("steps %q, want %q", *steps, want)
		}
		s := load(t, dir)
		if buildOf(s.Current) != c.current || buildOf(s.Pending) != c.pending {
			t.Errorf("stop at %s: current %q pending %q, want %q %q", c.stop, buildOf(s.Current), buildOf(s.Pending), c.current, c.pending)
		}
	}
}

func TestStateWriteFailureKeepsOld(t *testing.T) {
	dir := t.TempDir()
	a, err := NewAttempt(dir, testBuild, prereqRaw())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "builds", testBuild, "state.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	failWrites(t, "state.json")
	if err := a.Fail("disks", errors.New("x")); err == nil {
		t.Fatal("Fail did not fail")
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
		t.Errorf("state.json changed to %q %v", after, err)
	}
	if a.StateFile.State != StatePending {
		t.Errorf("in memory the state is %s after a failed write", a.StateFile.State)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if isTemp(e.Name(), "state.json") {
			t.Errorf("temporary file %s left", e.Name())
		}
	}

	path = filepath.Join(dir, "builds", testBuild, "resources.json")
	if before, err = os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	failWrites(t, "resources.json")
	if err := a.Intent(Resource{Kind: KindTable, Name: "bridge dravoip_lab"}); err == nil {
		t.Fatal("Intent did not fail")
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
		t.Errorf("resources.json changed to %q %v", after, err)
	}
	if len(a.Inventory.Resources) != 0 {
		t.Errorf("in memory %d resources after a failed write", len(a.Inventory.Resources))
	}
}

func TestLoadStateRejectsCorrupt(t *testing.T) {
	for name, corrupt := range map[string]func(dir, build string) error{
		"empty state": func(dir, build string) error { return os.WriteFile(filepath.Join(build, "state.json"), nil, 0o600) },
		"{} state": func(dir, build string) error {
			return os.WriteFile(filepath.Join(build, "state.json"), []byte("{}"), 0o600)
		},
		"unknown key": func(dir, build string) error {
			return rewrite(filepath.Join(build, "state.json"), `"state":`, `"extra":1,"state":`)
		},
		"two objects": func(dir, build string) error {
			b, err := os.ReadFile(filepath.Join(build, "state.json"))
			if err == nil {
				err = os.WriteFile(filepath.Join(build, "state.json"), append(b, b...), 0o600)
			}
			return err
		},
		"other build ID in state": func(dir, build string) error {
			return rewrite(filepath.Join(build, "state.json"), testBuild, otherBuild)
		},
		"other build ID in resources": func(dir, build string) error {
			return rewrite(filepath.Join(build, "resources.json"), testBuild, otherBuild)
		},
		"unknown resource kind": func(dir, build string) error {
			return rewrite(filepath.Join(build, "resources.json"), `"resources": []`, `"resources": [{"kind":"volume","name":"x","step":"intent"}]`)
		},
		"resource twice": func(dir, build string) error {
			r := `{"kind":"dir","name":"/x","step":"intent"}`
			return rewrite(filepath.Join(build, "resources.json"), `"resources": []`, `"resources": [`+r+`,`+r+`]`)
		},
		"unknown step": func(dir, build string) error {
			return rewrite(filepath.Join(build, "resources.json"), `"resources": []`, `"resources": [{"kind":"dir","name":"/x","step":"made"}]`)
		},
		"empty resources": func(dir, build string) error {
			return os.WriteFile(filepath.Join(build, "resources.json"), nil, 0o600)
		},
		"pending to no directory": func(dir, build string) error { return os.RemoveAll(build) },
		"pointer without newline": func(dir, build string) error {
			return os.WriteFile(filepath.Join(dir, "pending"), []byte(testBuild), 0o600)
		},
		"pointer with two IDs": func(dir, build string) error {
			return os.WriteFile(filepath.Join(dir, "pending"), []byte(testBuild+"\n"+otherBuild+"\n"), 0o600)
		},
		"pointer to ..": func(dir, build string) error {
			return os.WriteFile(filepath.Join(dir, "pending"), []byte("..\n"), 0o600)
		},
		"current not ready": func(dir, build string) error {
			return os.Rename(filepath.Join(dir, "pending"), filepath.Join(dir, "current"))
		},
		"unreadable pointer": func(dir, build string) error {
			if err := os.Remove(filepath.Join(dir, "pending")); err != nil {
				return err
			}
			return os.Mkdir(filepath.Join(dir, "pending"), 0o700)
		},
	} {
		dir := t.TempDir()
		if _, err := NewAttempt(dir, testBuild, prereqRaw()); err != nil {
			t.Fatal(err)
		}
		if err := corrupt(dir, filepath.Join(dir, "builds", testBuild)); err != nil {
			t.Fatal(err)
		}
		s, err := LoadState(dir)
		if !errors.Is(err, ErrStateUnknown) {
			t.Errorf("%s: LoadState gave %s %s, %v; want ErrStateUnknown", name, buildOf(s.Current), buildOf(s.Pending), err)
		}
	}
	if s := load(t, filepath.Join(t.TempDir(), "none")); s.Current != nil || s.Pending != nil {
		t.Error("a missing state directory holds a build")
	}
}

func rewrite(path, old, new string) error {
	b, err := os.ReadFile(path)
	if err == nil {
		err = os.WriteFile(path, []byte(strings.Replace(string(b), old, new, 1)), 0o600)
	}
	return err
}

func TestInventoryIntentBeforeEffect(t *testing.T) {
	dir := t.TempDir()
	a, err := NewAttempt(dir, testBuild, prereqRaw())
	if err != nil {
		t.Fatal(err)
	}
	cp := Resource{Kind: KindDomain, Name: "dravoip-lab-cp"}
	serial := Resource{Kind: KindFile, Name: "/var/lib/libvirt/images/dravoip-lab/cp-serial.log", Detail: map[string]string{"class": "serial-log"}}
	steps := func() map[string]Resource {
		m := map[string]Resource{}
		for _, r := range load(t, dir).Pending.Inventory.Resources {
			m[r.Name] = r
		}
		return m
	}
	for _, r := range []Resource{cp, serial} {
		if err := a.Intent(r); err != nil {
			t.Fatal(err)
		}
	}
	if got := steps(); got[cp.Name].Step != StepIntent || got[serial.Name].Step != StepIntent || got[serial.Name].Detail["class"] != "serial-log" {
		t.Errorf("after Intent: %+v", got)
	}
	if err := a.Created(Resource{Kind: KindDomain, Name: cp.Name, Detail: map[string]string{"uuid": "d53e25a8-fc83-5525-bf5a-1a69f1c9fc22"}}); err != nil {
		t.Fatal(err)
	}
	if got := steps()[cp.Name]; got.Step != StepCreated || got.Detail["uuid"] != "d53e25a8-fc83-5525-bf5a-1a69f1c9fc22" {
		t.Errorf("after Created: %+v", got)
	}
	if err := a.Removed(cp); err != nil {
		t.Fatal(err)
	}
	if got := steps()[cp.Name]; got.Step != StepRemoved || got.Detail["uuid"] == "" {
		t.Errorf("after Removed: %+v, want the UUID kept", got)
	}
	for name, err := range map[string]error{
		"Intent twice":       a.Intent(serial),
		"Created unrecorded": a.Created(Resource{Kind: KindDomain, Name: "dravoip-lab-ua-1"}),
		"Created removed":    a.Created(cp),
		"Intent of no kind":  a.Intent(Resource{Kind: "volume", Name: "x"}),
		"Intent of no name":  a.Intent(Resource{Kind: KindDir}),
	} {
		if err == nil {
			t.Errorf("%s was recorded", name)
		}
	}
	if n := len(steps()); n != 2 {
		t.Errorf("%d resources recorded, want 2", n)
	}
	// A removed resource is made again under the same entry.
	if err := a.Intent(Resource{Kind: KindDomain, Name: cp.Name}); err != nil {
		t.Fatal(err)
	}
	if got := steps(); len(got) != 2 || got[cp.Name].Step != StepIntent || got[cp.Name].Detail != nil {
		t.Errorf("after Intent of a removed one: %+v", got)
	}
	if err := a.Intent(cp); err == nil {
		t.Error("Intent of an intent was recorded")
	}
	if err := a.Created(cp); err != nil {
		t.Fatal(err)
	}
	if err := a.Intent(cp); err == nil {
		t.Error("Intent of a created one was recorded")
	}
}

func TestWriteFile(t *testing.T) {
	old, syncs := fsync, 0
	fsync = func(f *os.File) error { syncs++; return f.Sync() }
	t.Cleanup(func() { fsync = old })
	dir := t.TempDir()
	p := filepath.Join(dir, "state.json")
	for _, data := range []string{"one\n", "two\n"} {
		if err := writeFile(p, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if syncs != 4 {
		t.Errorf("two writes made %d syncs, want the file and its directory each", syncs)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "two\n" {
		t.Errorf("state.json holds %q %v, want two", b, err)
	}
	failWrites(t, "state.json")
	if err := writeFile(p, []byte("three\n")); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("a write that stops halfway: %v, want ENOSPC", err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "two\n" {
		t.Errorf("after a failed write state.json holds %q %v, want the old two", b, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("directory holds %v %v, want only state.json", entries, err)
	}
}

func TestCreateFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "pending")
	if err := createFile(p, []byte("a\n")); err != nil {
		t.Fatal(err)
	}
	if err := createFile(p, []byte("b\n")); !errors.Is(err, os.ErrExist) {
		t.Errorf("a second create: %v, want ErrExist", err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "a\n" {
		t.Errorf("pending holds %q %v, want a", b, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("directory holds %v %v, want only pending", entries, err)
	}
}

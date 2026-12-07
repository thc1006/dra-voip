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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

const testGen = testBuild + "/1"

// snapEnv is h's Env with build testBuild pending.
func snapEnv(t *testing.T, h *snapHost) Env {
	e := h.env()
	if _, err := NewAttempt(e.StateDir, testBuild, prereqRaw()); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestSnapshotPreflight(t *testing.T) {
	h := newSnapHost(t)
	e := snapEnv(t, h)
	for _, mode := range []int{baseNone, baseSame} {
		if err := snapshotPreflight(t.Context(), e, testBuild, testGen, mode); err != nil {
			t.Fatalf("clean lab, mode %d: %v", mode, err)
		}
	}
	if err := snapshotPreflight(t.Context(), e, testBuild, testGen, baseAll); err == nil {
		t.Error("a revert passed without any base snapshot")
	}
	h.snap(testGen)
	for _, mode := range []int{baseSame, baseAll} {
		if err := snapshotPreflight(t.Context(), e, testBuild, testGen, mode); err != nil {
			t.Errorf("same generation, mode %d: %v", mode, err)
		}
	}
	for name, c := range map[string]struct {
		build string
		mode  int
		mod   func(h *snapHost)
		want  string
	}{
		"not the build":       {"lab-20261207T000000Z-ffff", baseSame, nil, "neither current nor pending"},
		"foreign domain":      {testBuild, baseSame, func(h *snapHost) { h.domains["dravoip-lab-worker-b"].xml = domainXML("worker-b", "lab-other", "") }, "dravoip-lab-worker-b"},
		"state unknown":       {testBuild, baseSame, func(h *snapHost) { h.fail[virshKey("domstate", "dravoip-lab-ua-1")] = errors.New("x") }, "domstate"},
		"list fails":          {testBuild, baseSame, func(h *snapHost) { h.fail[virshKey("snapshot-list", "dravoip-lab-cp", "--name")] = errors.New("x") }, "snapshot-list"},
		"other generation":    {testBuild, baseSame, func(h *snapHost) { h.snaps["dravoip-lab-ua-2"][lab.SnapshotName].desc = testBuild + "/0" }, "dravoip-lab-ua-2"},
		"base from scratch":   {testBuild, baseNone, func(h *snapHost) { delete(h.snaps, "dravoip-lab-cp") }, "dravoip-lab-ua-1"},
		"revert lacks a base": {testBuild, baseAll, func(h *snapHost) { delete(h.snaps, "dravoip-lab-cp") }, "dravoip-lab-cp has no"},
		"revert base running": {testBuild, baseAll, func(h *snapHost) { h.snaps["dravoip-lab-worker-a"][lab.SnapshotName].state = "running" }, "dravoip-lab-worker-a"},
	} {
		h := newSnapHost(t)
		e := snapEnv(t, h)
		h.snap(testGen)
		if c.mod != nil {
			c.mod(h)
		}
		err := snapshotPreflight(t.Context(), e, c.build, testGen, c.mode)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
		if ch := h.changing(); len(ch) != 0 {
			t.Errorf("%s: changed %q", name, ch)
		}
	}
}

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

const getNodes = "sudo -n kubectl --kubeconfig /etc/kubernetes/admin.conf get nodes -o json"

// nodesJSON is kubectl get nodes -o json of the three lab nodes, Ready as
// status says on a heartbeat at beat.
func nodesJSON(status string, beat time.Time) string {
	var items []string
	for _, n := range []string{"cp", "worker-a", "worker-b"} {
		items = append(items, fmt.Sprintf(`{"metadata":{"name":%q},"status":{"conditions":[{"type":"Ready","status":%q,"lastHeartbeatTime":%q}]}}`, n, status, beat.Format(time.RFC3339)))
	}
	return `{"apiVersion":"v1","kind":"List","items":[` + strings.Join(items, ",") + `]}`
}

// fakeClock makes e's Sleep advance its Now.
func fakeClock(e *Env) *time.Time {
	now := time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC)
	e.Now = func() time.Time { return now }
	e.Sleep = func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }
	return &now
}

// bootable makes every VM answer ssh, kubectl and crictl once started.
func (h *snapHost) bootable() {
	for _, v := range lab.G0b().VMs {
		h.run[v.Name+" true"] = ""
		if v.Role != lab.RoleUA {
			h.run[v.Name+" sudo -n crictl info"] = criInfo
		}
	}
	h.run["cp "+getNodes] = nodesJSON("True", time.Date(2026, 12, 7, 2, 0, 30, 0, time.UTC))
}

func TestStartAll(t *testing.T) {
	h := newSnapHost(t)
	h.bootable()
	for _, d := range h.domains {
		d.state = "shut off"
	}
	h.domains["dravoip-lab-ua-1"].state = "running"
	e := h.env()
	fakeClock(&e)
	var started []string
	starting := func(vm string) error {
		if s := h.domains[lab.DomainName(vm)].state; s != "shut off" {
			t.Errorf("%s recorded as starting when %s: a lost reply to virsh start would hide the boot", vm, s)
		}
		started = append(started, vm)
		return nil
	}
	if err := startAll(t.Context(), e, starting); err != nil {
		t.Fatal(err)
	}
	if want := []string{"cp", "worker-a", "worker-b", "ua-2"}; !slices.Equal(started, want) {
		t.Errorf("started %q, want %q", started, want)
	}
	for n, d := range h.domains {
		if d.state != "running" {
			t.Errorf("%s is %s", n, d.state)
		}
	}
	if slices.Contains(h.changing(), virshKey("start", "dravoip-lab-ua-1")) {
		t.Error("started a running domain")
	}
}

func TestStartAllWaitsForAPIServer(t *testing.T) {
	h := newSnapHost(t)
	h.bootable()
	h.vmFail["cp "+getNodes] = &lab.ExitError{Code: 1, Stderr: "The connection to the server 10.78.0.10:6443 was refused"}
	tries := 0
	h.hook["cp "+getNodes] = func() {
		if tries++; tries == 4 {
			delete(h.vmFail, "cp "+getNodes)
		}
	}
	e := h.env()
	now := fakeClock(&e)
	start := *now
	if err := StartAll(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if tries != 4 || now.Sub(start) != 15*time.Second {
		t.Errorf("%d reads over %v, want 4 over 15s", tries, now.Sub(start))
	}
}

func TestStartAllTimeouts(t *testing.T) {
	for name, c := range map[string]struct {
		mod  func(h *snapHost)
		want string
		wait time.Duration
	}{
		"ssh": {func(h *snapHost) { h.vmFail["worker-b true"] = &lab.ExitError{Code: 255} }, "worker-b", 10 * time.Minute},
		"API server never up": {func(h *snapHost) {
			h.vmFail["cp "+getNodes] = &lab.ExitError{Code: 1, Stderr: "The connection to the server 10.78.0.10:6443 was refused"}
		}, "not Ready within 10m0s", 10 * time.Minute},
		"stale Ready": {func(h *snapHost) {
			h.run["cp "+getNodes] = nodesJSON("True", time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC))
		}, "node cp, worker-a, worker-b not Ready", 10 * time.Minute},
		"one node not Ready": {func(h *snapHost) {
			h.run["cp "+getNodes] = strings.Replace(nodesJSON("True", time.Date(2026, 12, 7, 2, 0, 30, 0, time.UTC)), `"worker-b"},"status":{"conditions":[{"type":"Ready","status":"True"`, `"worker-b"},"status":{"conditions":[{"type":"Ready","status":"False"`, 1)
		}, "node worker-b not Ready", 10 * time.Minute},
		"runtime": {func(h *snapHost) {
			h.run["worker-a sudo -n crictl info"] = strings.Replace(criInfo, "true", "false", 1)
		}, "worker-a", 10 * time.Minute},
	} {
		h := newSnapHost(t)
		h.bootable()
		c.mod(h)
		e := h.env()
		now := fakeClock(&e)
		start := *now
		err := StartAll(t.Context(), e)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
		if waited := now.Sub(start); waited < c.wait || waited > c.wait+5*time.Second {
			t.Errorf("%s: gave up after %v, want %v", name, waited, c.wait)
		}
	}
}

// runningLab is a built lab of testBuild, all VMs running, with build
// testBuild pending.
func runningLab(t *testing.T) (*snapHost, Env) {
	h := newSnapHost(t)
	h.bootable()
	h.labFiles()
	h.files[lab.SerialPath("cp")+".0"] = fakeFile{mode: 0o600}
	e := snapEnv(t, h)
	fakeClock(&e)
	return h, e
}

// virshCalls returns the domain of each virsh verb call of h.
func (h *snapHost) virshCalls(verb string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, c := range h.calls {
		switch {
		case len(c) > 7 && c[5] == verb && c[6] == "--domain":
			out = append(out, c[7])
		case len(c) > 6 && c[5] == verb:
			out = append(out, c[6])
		}
	}
	return out
}

func progress(t *testing.T, e Env, op string) *SnapshotProgress {
	p, err := readProgress(e.StateDir, testBuild, op)
	if err != nil || p == nil {
		t.Fatalf("%s progress %v, %v", op, p, err)
	}
	return p
}

func TestShutdown(t *testing.T) {
	h, e := runningLab(t)
	h.domains["dravoip-lab-worker-b"].state = "shut off"
	p := &SnapshotProgress{Schema: 1, BuildID: testBuild, Name: lab.SnapshotName, Op: OpCreate, Generation: testGen, State: ProgressInProgress}
	for _, vm := range shutdownOrder(e.Lab) {
		p.VMs = append(p.VMs, VMStep{vm, VMPending})
	}
	h.stuck["dravoip-lab-worker-a"] = true
	for i := range 3 {
		if err := shutdown(t.Context(), e, p, i, "before-snapshot"); err != nil {
			t.Fatal(err)
		}
	}
	now := e.Now()
	err := shutdown(t.Context(), e, p, 3, "before-snapshot")
	if err == nil || !strings.Contains(err.Error(), "dravoip-lab-worker-a") || e.Now().Sub(now) < 300*time.Second {
		t.Errorf("stuck VM: err %v after %v", err, e.Now().Sub(now))
	}
	if got, want := h.virshCalls("shutdown"), []string{"dravoip-lab-ua-2", "dravoip-lab-ua-1", "dravoip-lab-worker-a"}; !slices.Equal(got, want) {
		t.Errorf("shut down %q, want %q", got, want)
	}
	if slices.ContainsFunc(h.changing(), func(k string) bool { return strings.Contains(k, " destroy ") }) {
		t.Error("forced a VM off")
	}
	if got := progress(t, e, OpCreate).VMs; got[2].Step != VMShutOff || got[3].Step != VMPending {
		t.Errorf("steps %+v", got)
	}
	for vm, want := range map[string]bool{"ua-2.log": true, "ua-1.log": true, "worker-b.log": false} {
		if _, err := os.Stat(filepath.Join(e.EvidenceDir, "lab-build", testBuild, "serial/before-snapshot", vm)); (err == nil) != want {
			t.Errorf("serial log %s saved: %v", vm, err)
		}
	}
}

func TestSaveSerialKeepsEarlierLogs(t *testing.T) {
	h, e := runningLab(t)
	cat := sudoKey("cat", "--", lab.SerialPath("cp"))
	for _, text := range []string{"first boot\n", "second boot\n"} {
		h.out[cat] = text
		if err := saveSerial(t.Context(), e, testBuild, "cp", "before-revert/x"); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(e.EvidenceDir, "lab-build", testBuild, "serial", "before-revert", "x")
	for name, want := range map[string]string{"cp.log": "first boot\n", "cp.log.again-1": "second boot\n"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want {
			t.Errorf("%s: %q, %v; want %q", name, b, err, want)
		}
	}
}

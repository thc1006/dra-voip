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
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// wholeLab is a host with the whole lab of testBuild running, current and
// with its base snapshot, and the up fakes. build makes the lab of an
// attempt on it, with cp's images of digest and host keys of its own.
func wholeLab(t *testing.T, digest string) (h *snapHost, e Env, build func(*Attempt, *lab.BuildRecord) error) {
	t.Helper()
	h = newSnapHost(t)
	h.bootable()
	newHostReads(t, h.fakeHost)
	e = h.env()
	fakeClock(&e)
	build = func(a *Attempt, rec *lab.BuildRecord) error {
		h.labDomains(a.StateFile.BuildID)
		h.labNetworks(a.StateFile.BuildID)
		h.labTable = labListing
		h.labFiles()
		h.files[lab.DiskPath("cp")] = fakeFile{mode: 0o600, uid: 64055, gid: 992, blocks: 8}
		for _, r := range labResources(h.fakeHost) {
			if err := errors.Join(a.Intent(Resource{Kind: r.Kind, Name: r.Name}), a.Created(r)); err != nil {
				return err
			}
		}
		rec.VMs = []lab.VMRecord{{Name: "cp", Packages: lab.PackageRecord{KubeadmImages: []lab.ImageRef{
			{Ref: "registry.k8s.io/kube-apiserver:v1.37.3", ConfigDigest: digest, Target: lab.RoleControlPlane}}}}}
		p := filepath.Join(a.dir(), "ssh", "known_hosts")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		return os.WriteFile(p, []byte("keys of "+a.StateFile.BuildID), 0o600)
	}
	a, err := NewAttempt(e.StateDir, testBuild, prereqRaw())
	if err != nil {
		t.Fatal(err)
	}
	rec := lab.BuildRecord{Schema: 1, BuildID: testBuild, Commit: testCommit, ObjectFormat: "sha256", HostRole: lab.HostRole}
	err = build(a, &rec)
	if err == nil {
		err = lab.WriteRecord(filepath.Join(a.dir(), "build.json"), rec)
	}
	if err == nil {
		err = a.Publish()
	}
	if err != nil {
		t.Fatal(err)
	}
	h.snap(testGen)
	p := &SnapshotProgress{Schema: 1, BuildID: testBuild, Name: lab.SnapshotName, Op: OpCreate, Generation: testGen,
		State: ProgressComplete, VMs: allSteps(VMDone)}
	if err := writeProgress(e.StateDir, p); err != nil {
		t.Fatal(err)
	}
	return h, e, build
}

func TestStartingLab(t *testing.T) {
	_, e, _ := wholeLab(t, "sha256:1111")
	_, n, err := startingLab(t.Context(), e)
	if want := (InventoryCount{Domains: 5, ActiveDomains: 5, Networks: 2, Snapshots: 5, Table: true, ImageBytes: 8 * 512}); err != nil || n != want {
		t.Errorf("counted %+v, %v; want %+v", n, err, want)
	}
	for name, change := range map[string]func(*snapHost, Env){
		"no current": func(_ *snapHost, e Env) {
			if err := os.Remove(filepath.Join(e.StateDir, "current")); err != nil {
				t.Fatal(err)
			}
		},
		"a domain gone":      func(h *snapHost, _ Env) { delete(h.domains, lab.DomainName("ua-2")) },
		"a domain shut off":  func(h *snapHost, _ Env) { h.domains[lab.DomainName("worker-a")].state = "shut off" },
		"a network inactive": func(h *snapHost, _ Env) { h.networks[lab.MediaNetwork].active = false },
		"no table":           func(h *snapHost, _ Env) { h.labTable = "" },
		"no base snapshot":   func(h *snapHost, _ Env) { delete(h.snaps, lab.DomainName("cp")) },
		"no snapshot record": func(_ *snapHost, e Env) {
			if err := os.Remove(filepath.Join(e.StateDir, "builds", testBuild, "snapshot.json")); err != nil {
				t.Fatal(err)
			}
		},
		"base snapshots without a record": func(h *snapHost, e Env) {
			if err := os.Remove(filepath.Join(e.StateDir, "builds", testBuild, "snapshot.json")); err != nil {
				t.Fatal(err)
			}
			for _, snaps := range h.snaps {
				snaps[lab.SnapshotName].desc = ""
			}
		},
		"a revert in progress": func(_ *snapHost, e Env) {
			p := &SnapshotProgress{Schema: 1, BuildID: testBuild, Name: lab.SnapshotName, Op: OpRevert, Generation: testGen,
				State: ProgressInProgress, VMs: allSteps(VMPending)}
			if err := writeProgress(e.StateDir, p); err != nil {
				t.Fatal(err)
			}
		},
		"a lab domain of another build": func(h *snapHost, _ Env) {
			h.domains[lab.DomainName("cp")].xml = domainXML("cp", otherBuild, "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, e, _ := wholeLab(t, "sha256:1111")
			change(h, e)
			if _, _, err := startingLab(t.Context(), e); err == nil {
				t.Error("no error")
			}
			if c := h.changing(); len(c) != 0 {
				t.Errorf("changed the host: %q; want no change", c)
			}
		})
	}
}

// rebuildIDs are the builds up makes on a rebuildHost, in order.
var rebuildIDs = []string{"lab-20261207T100000Z-0001", "lab-20261207T110000Z-0002"}

// rebuildHost is a wholeLab where up makes the lab of the next of
// rebuildIDs in one fake phase, and undefining a domain drops its
// snapshots, as libvirt does.
func rebuildHost(t *testing.T, digest string) (*snapHost, Env) {
	t.Helper()
	h, e, build := wholeLab(t, digest)
	ids := rebuildIDs
	forUp(t, upPhase{"domains", func(_ context.Context, u *upRun) error { return build(u.a, &u.rec) }})
	newBuildID = func(time.Time) (string, error) {
		id := ids[0]
		ids = ids[1:]
		return id, nil
	}
	for _, vm := range lab.G0b().Names() {
		u, _ := lab.VMUUID(vm)
		h.before[virshKey("undefine", "--snapshots-metadata", u)] = func() { delete(h.snaps, lab.DomainName(vm)) }
	}
	return h, e
}

// phaseNames returns the names of r's phases joined by commas.
func phaseNames(r RebuildRecord) string {
	var names []string
	for _, p := range r.Phases {
		names = append(names, p.Name)
	}
	return strings.Join(names, ",")
}

func TestRebuildTwice(t *testing.T) {
	_, e := rebuildHost(t, "sha256:1111")
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("%d records, want 2", len(recs))
	}
	whole := InventoryCount{Domains: 5, ActiveDomains: 5, Networks: 2, Snapshots: 5, Table: true, ImageBytes: 8 * 512}
	prev := testBuild
	for i, r := range recs {
		if r.Attempt != i+1 || r.PrevBuildID != prev || r.BuildID != rebuildIDs[i] || r.Commit != testCommit || r.HostRole != lab.HostRole {
			t.Errorf("cycle %d: attempt %d, build %s after %s, commit %s, role %s; want %d, %s after %s, %s, %s",
				i+1, r.Attempt, r.BuildID, r.PrevBuildID, r.Commit, r.HostRole, i+1, rebuildIDs[i], prev, testCommit, lab.HostRole)
		}
		if r.StartInventory != whole {
			t.Errorf("cycle %d: started from %+v, want %+v", i+1, r.StartInventory, whole)
		}
		if got := phaseNames(r); got != "down,residue,prereq,domains,snapshot" {
			t.Errorf("cycle %d: phases %s; want down,residue,prereq,domains,snapshot", i+1, got)
		}
		if !r.OK || len(r.Residue.Violations) != 0 || r.Residue.BuildID != prev {
			t.Errorf("cycle %d: ok %v, residue %+v; want ok, no violations, of %s", i+1, r.OK, r.Residue, prev)
		}
		cp := map[string]string{"registry.k8s.io/kube-apiserver:v1.37.3": "sha256:1111"}
		if !r.KeysDiffer || r.PrevKnownHostsSHA256 != hexSHA256([]byte("keys of "+prev)) || r.KnownHostsSHA256 != hexSHA256([]byte("keys of "+r.BuildID)) ||
			!r.ControlPlaneSame || !maps.Equal(r.ControlPlane, cp) || !maps.Equal(r.PrevControlPlane, cp) || r.PrevBuildSHA256 == "" || r.CompareErrors != nil {
			t.Errorf("cycle %d: keys %v %s to %s, control plane %v %v to %v, previous build.json %q, errors %q; want new keys, the same %v",
				i+1, r.KeysDiffer, r.PrevKnownHostsSHA256, r.KnownHostsSHA256, r.ControlPlaneSame, r.PrevControlPlane, r.ControlPlane, r.PrevBuildSHA256, r.CompareErrors, cp)
		}
		if r.Seconds != r.End.Sub(r.Start).Seconds() || r.Start.After(r.Phases[0].Start) {
			t.Errorf("cycle %d: %v s from %v to %v; want the span, starting at the first phase", i+1, r.Seconds, r.Start, r.End)
		}
		var got RebuildRecord
		if err := readJSON(filepath.Join(e.EvidenceDir, "G0", "lab-build", "rebuild-"+r.BuildID+".json"), &got); err != nil || got.BuildID != r.BuildID {
			t.Errorf("cycle %d: record of build %s, %v; want %s", i+1, got.BuildID, err, r.BuildID)
		}
		prev = r.BuildID
	}
	if s := load(t, e.StateDir); buildOf(s.Current) != rebuildIDs[1]+"/ready" {
		t.Errorf("current %s; want %s/ready", buildOf(s.Current), rebuildIDs[1])
	}
}

// notCounted checks that a rebuild of two cycles stopped after the first,
// which passed but kept the keys or changed the control plane, and left
// its lab in place.
func notCounted(t *testing.T, e Env, recs []RebuildRecord, err error) RebuildRecord {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "lab rebuild 1: the cycle does not count") || len(recs) != 1 {
		t.Fatalf("%d records, %v; want 1 and a cycle that does not count", len(recs), err)
	}
	if !recs[0].OK {
		t.Errorf("ok %v; want ok", recs[0].OK)
	}
	if s := load(t, e.StateDir); buildOf(s.Current) != rebuildIDs[0]+"/ready" {
		t.Errorf("current %s; want the cycle's lab %s left in place", buildOf(s.Current), rebuildIDs[0])
	}
	return recs[0]
}

func TestRebuildControlPlaneChanged(t *testing.T) {
	_, e := rebuildHost(t, "sha256:1111")
	rec := lab.BuildRecord{Schema: 1, BuildID: testBuild, Commit: testCommit, ObjectFormat: "sha256", HostRole: lab.HostRole,
		VMs: []lab.VMRecord{{Name: "cp", Packages: lab.PackageRecord{KubeadmImages: []lab.ImageRef{
			{Ref: "registry.k8s.io/kube-apiserver:v1.37.3", ConfigDigest: "sha256:2222", Target: lab.RoleControlPlane}}}}}}
	if err := lab.WriteRecord(filepath.Join(e.StateDir, "builds", testBuild, "build.json"), rec); err != nil {
		t.Fatal(err)
	}
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if r := notCounted(t, e, recs, err); r.ControlPlaneSame || r.PrevControlPlane["registry.k8s.io/kube-apiserver:v1.37.3"] != "sha256:2222" {
		t.Errorf("control plane same %v, previous %v; want false, sha256:2222", r.ControlPlaneSame, r.PrevControlPlane)
	}
}

func TestRebuildPrevBuildUnreadable(t *testing.T) {
	_, e := rebuildHost(t, "sha256:1111")
	if err := os.WriteFile(filepath.Join(e.StateDir, "builds", testBuild, "build.json"), []byte(`{"schema": 1, "extra": 2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	r := notCounted(t, e, recs, err)
	if len(r.CompareErrors) != 1 || !strings.HasPrefix(r.CompareErrors[0], "previous build.json: ") || strings.Contains(r.CompareErrors[0], e.StateDir) || r.PrevBuildSHA256 != "" {
		t.Errorf("compare errors %q, previous build.json %q; want one decode error without the path", r.CompareErrors, r.PrevBuildSHA256)
	}
}

func TestRebuildKeysKept(t *testing.T) {
	_, e := rebuildHost(t, "sha256:1111")
	if err := os.WriteFile(knownHosts(e, testBuild), []byte("keys of "+rebuildIDs[0]), 0o600); err != nil {
		t.Fatal(err)
	}
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if r := notCounted(t, e, recs, err); r.KeysDiffer || r.KnownHostsSHA256 != r.PrevKnownHostsSHA256 {
		t.Errorf("keys differ %v, %s to %s; want false, the same", r.KeysDiffer, r.PrevKnownHostsSHA256, r.KnownHostsSHA256)
	}
}

func TestRebuildRequiresLab(t *testing.T) {
	h, e := rebuildHost(t, "sha256:1111")
	h.networks[lab.MediaNetwork].active = false
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if err == nil || !strings.Contains(err.Error(), "labctl up and labctl snapshot") || len(recs) != 0 {
		t.Errorf("%d records, %v; want none and an error naming labctl up and labctl snapshot", len(recs), err)
	}
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changed the host: %q; want no change", c)
	}
	if _, err := os.Stat(filepath.Join(e.EvidenceDir, "G0")); err == nil {
		t.Error("wrote a record of no cycle")
	}
}

func TestRebuildCanceled(t *testing.T) {
	h, e := rebuildHost(t, "sha256:1111")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	recs, err := Rebuild(ctx, e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "labctl up") || len(recs) != 0 || len(h.changing()) != 0 {
		t.Errorf("%d records, %v, changes %q; want none and only the cancellation", len(recs), err, h.changing())
	}
}

func TestRebuildResidueBlocks(t *testing.T) {
	h, e := rebuildHost(t, "sha256:1111")
	h.iptables = "-A FORWARD -i lab-mgmt -j ACCEPT\n"
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if err == nil || len(recs) != 1 {
		t.Fatalf("%d records, %v; want 1 and an error", len(recs), err)
	}
	r := recs[0]
	if phase, _ := r.Failure(); phase != "residue" || r.OK || phaseNames(r) != "down,residue" || len(r.Residue.Violations) == 0 {
		t.Errorf("failure at %s, ok %v, phases %s, violations %q; want residue, not ok, down,residue, violations", phase, r.OK, phaseNames(r), r.Residue.Violations)
	}
	b, err := os.ReadFile(filepath.Join(e.EvidenceDir, "G0", "lab-build", "rebuild-after-"+testBuild+".json"))
	if err != nil || strings.Contains(string(b), e.EvidenceDir) || !json.Valid(b) {
		t.Errorf("record %s, %v; want JSON without the evidence directory", b, err)
	}
}

func TestRebuildStopsOnFailure(t *testing.T) {
	h, e := rebuildHost(t, "sha256:1111")
	h.fail[virshKey("snapshot-create-as", "--domain", "dravoip-lab-worker-b", "--name", lab.SnapshotName, "--description", rebuildIDs[0]+"/1", "--atomic")] = errExit
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if err == nil || !strings.Contains(err.Error(), "lab rebuild 1: snapshot: ") || len(recs) != 1 {
		t.Fatalf("%d records, %v; want 1 and a failed snapshot", len(recs), err)
	}
	phase, reason := recs[0].Failure()
	if phase != "snapshot" || !strings.Contains(reason, "failed") || recs[0].OK || recs[0].BuildID != rebuildIDs[0] {
		t.Errorf("failure %s: %s, ok %v, build %s; want snapshot, not ok, %s", phase, reason, recs[0].OK, recs[0].BuildID, rebuildIDs[0])
	}
	if s := load(t, e.StateDir); buildOf(s.Pending) != rebuildIDs[0]+"/failed" {
		t.Errorf("pending %s; want %s/failed left in place", buildOf(s.Pending), rebuildIDs[0])
	}
}

func TestRebuildUpFailsBetweenPhases(t *testing.T) {
	_, e := rebuildHost(t, "sha256:1111")
	newBuildID = func(time.Time) (string, error) { return "", errors.New("no random bytes") }
	recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
	if err == nil || len(recs) != 1 {
		t.Fatalf("%d records, %v; want 1 and an error", len(recs), err)
	}
	if phase, reason := recs[0].Failure(); phase != "prereq" || !strings.Contains(reason, "no random bytes") || phaseNames(recs[0]) != "down,residue,prereq" {
		t.Errorf("failure %s: %s, phases %s; want prereq with the error, down,residue,prereq", phase, reason, phaseNames(recs[0]))
	}
}

// fakeG0run writes a script that records its pid in dir/pid when ready
// and runs trap on SIGINT, then waits; it returns the script and a
// function that waits for the pid.
func fakeG0run(t *testing.T, trap string) (string, func() int) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "g0run")
	script := "#!/bin/sh\ntrap '" + trap + "' INT\necho $$ > " + dir + "/pid.tmp && mv " + dir + "/pid.tmp " + dir + "/pid\n" +
		"while :; do sleep 0.05; done\n"
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return p, func() int {
		for range 500 {
			if b, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
				pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
				if err != nil {
					t.Fatal(err)
				}
				return pid
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the fake g0run never started")
		return 0
	}
}

func TestRunG0runInterrupts(t *testing.T) {
	ints := filepath.Join(t.TempDir(), "ints")
	p, pid := fakeG0run(t, "echo int >> "+ints+"; sleep 1; exit 7")
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		child := pid()
		if g, err := syscall.Getpgid(child); err != nil || g != child {
			t.Errorf("process group %d of pid %d, %v: not its own", g, child, err)
		}
		cancel()
	}()
	start := time.Now()
	code, err := runG0run(ctx, []string{p}, nil)
	if err != nil || code != 7 || time.Since(start) < time.Second {
		t.Errorf("exit %d after %v, %v; want 7 after its teardown", code, time.Since(start), err)
	}
	if b, _ := os.ReadFile(ints); string(b) != "int\n" {
		t.Errorf("SIGINTs %q, want one", b)
	}
}

func TestRunG0runLeavesOrphan(t *testing.T) {
	old := g0runGrace
	g0runGrace = 200 * time.Millisecond
	t.Cleanup(func() { g0runGrace = old })
	p, pid := fakeG0run(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	var child int
	go func() {
		child = pid()
		cancel()
	}()
	code, err := runG0run(ctx, []string{p}, nil)
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	if err == nil || code != -1 || !strings.Contains(err.Error(), "pid "+strconv.Itoa(child)) {
		t.Errorf("exit %d, %v; want -1 and an error naming pid %d", code, err, child)
	}
	if err := syscall.Kill(child, 0); err != nil {
		t.Errorf("the child was killed: %v; want it left running", err)
	}
}

func TestRebuildRecordPublic(t *testing.T) {
	for _, c := range []string{"passing", "residue", "prereq"} {
		h, e := rebuildHost(t, "sha256:1111")
		h.tables = append(h.tables, "table inet private_firewall")
		h.qemu["private-vm.xml"] = "f <domain/>"
		switch c {
		case "residue":
			h.iptables = "-A FORWARD -i lab-mgmt -j ACCEPT\n"
		case "prereq":
			// Another domain whose dumpxml fails once down has checked it.
			h.domains["private-vm"] = &fakeDomain{uuid: "11111111-2222-3333-4444-555555555555", state: "running", persistent: true,
				xml: "<domain type='kvm'>\n  <name>private-vm</name>\n</domain>\n"}
			h.before[sudoKey("iptables-save")] = func() {
				h.fail[virshKey("dumpxml", "private-vm")] = &lab.ExitError{Code: 1, Stderr: "error: private-detail"}
			}
		}
		recs, err := Rebuild(t.Context(), e, RebuildOptions{Up: UpOptions{VMUser: "dravoip", Snapshot: true}, Times: 2})
		if (err != nil) != (c != "passing") || len(recs) == 0 {
			t.Fatalf("%s: %d records, %v; want records, an error only for a failing cycle", c, len(recs), err)
		}
		// The full residue and record, which stay in the state directory,
		// name them.
		if full, _ := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "residue-full.json")); !strings.Contains(string(full), "private-vm") {
			t.Errorf("%s: the residue does not name the test's files: %s", c, full)
		}
		if c == "prereq" {
			full, _ := os.ReadFile(filepath.Join(e.StateDir, "rebuilds", "rebuild-after-"+testBuild+".json"))
			if !strings.Contains(string(full), "private-detail") {
				t.Errorf("prereq: the state directory's record lost the error: %s", full)
			}
			if phase, reason := recs[0].Failure(); phase != "prereq" {
				t.Errorf("prereq: failure at %s: %s; want prereq", phase, reason)
			}
		}
		files, _ := filepath.Glob(filepath.Join(e.EvidenceDir, "G0", "lab-build", "rebuild-*.json"))
		if len(files) != len(recs) {
			t.Errorf("%s: records %q; want %d", c, files, len(recs))
		}
		for _, p := range files {
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"private_firewall", "private-vm", "private-detail", e.StateDir, e.EvidenceDir} {
				if strings.Contains(string(b), name) {
					t.Errorf("%s: %s names %s", c, filepath.Base(p), name)
				}
			}
			if c == "prereq" && !strings.Contains(string(b), `"error": "precondition/not-clean"`) {
				t.Errorf("prereq: %s has no reason code: %s", filepath.Base(p), b)
			}
		}
	}
}

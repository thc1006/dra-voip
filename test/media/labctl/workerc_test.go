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
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// workerCLab is a current build made through the domains phase.
func workerCLab(t *testing.T) (*fakeHost, Env, UpOptions) {
	t.Helper()
	return workerCLabCache(t, "")
}

// workerCLabCache is workerCLab with the build's disk cache.
func workerCLabCache(t *testing.T, cache string) (*fakeHost, Env, UpOptions) {
	t.Helper()
	needKeygen(t)
	resp(t)
	h := newFakeHost(t)
	o := UpOptions{BaseImage: baseImage(t), VMUser: "dravoip", DiskCache: cache}
	e, _, err := upWith(t, h, o, throughDomains...)
	if err != nil {
		t.Fatal(err)
	}
	// As newEnv gives labctl's commands.
	ssh := filepath.Join(e.StateDir, "builds", testBuild, "ssh")
	e.SSH = lab.SSH{User: "dravoip", Key: filepath.Join(ssh, "id_ed25519"), KnownHosts: filepath.Join(ssh, "known_hosts")}
	return h, e, o
}

// worker-c is made as up makes a VM, recorded in the current build, with
// one known_hosts line, and refused while it is there. Once removed it is
// made again under the same records.
func TestCreateWorkerC(t *testing.T) {
	h, e, o := workerCLab(t)
	d := lab.DomainName("worker-c")
	files := []string{lab.DiskPath("worker-c"), lab.SeedPath("worker-c"), lab.SerialPath("worker-c")}
	for round := range 2 {
		if err := CreateWorkerC(t.Context(), e, o); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		u, _ := lab.VMUUID("worker-c")
		if dom := h.domains[d]; dom == nil || dom.state != "running" || dom.uuid != u {
			t.Errorf("round %d: domain %+v, want running with UUID %s", round, dom, u)
		}
		a := load(t, e.StateDir).Current
		if r, ok := recordOf(a, KindDomain, d); !ok || r.Step != StepCreated || r.Detail["uuid"] != u {
			t.Errorf("round %d: domain record %+v", round, r)
		}
		for _, p := range files {
			if r, ok := recordOf(a, KindFile, p); !ok || r.Step != StepCreated {
				t.Errorf("round %d: %s recorded %+v", round, p, r)
			}
		}
		known, err := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "ssh", "known_hosts"))
		if n := strings.Count(string(known), "\n10.78.0.13 "); err != nil || n != 1 {
			t.Errorf("round %d: %d known_hosts lines of worker-c, %v", round, n, err)
		}
		ev := filepath.Join(e.EvidenceDir, "lab-build", testBuild, "worker-c.json")
		if round == 1 {
			ev += ".again-1"
		}
		var recs []lab.VMRecord
		b, err := os.ReadFile(ev)
		if err == nil {
			err = json.Unmarshal(b, &recs)
		}
		if err != nil || len(recs) != 1 || recs[0].Domain != d || recs[0].MgmtMAC != "52:54:00:4e:00:0d" || recs[0].MediaTap != "lm-worker-c" {
			t.Fatalf("round %d: evidence %+v, %v", round, recs, err)
		}
		// g0run compares a run's facts with the record's, as with build.json's.
		got := recs[0]
		got.Secrets = nil
		if now, err := VMFacts(t.Context(), e, lab.WorkerC()); err != nil || !reflect.DeepEqual(got, now) ||
			got.Boot.Boot != testBoot || got.Boot.KernelSHA256 == "" || got.Boot.Release != bootVersion || len(recs[0].Secrets) != 2 {
			t.Errorf("round %d: evidence %+v, the facts now %+v, %v", round, recs[0], now, err)
		}
		booted := slices.ContainsFunc(h.calls, func(c []string) bool {
			return c[0] == "ssh" && slices.Contains(c, "dravoip@10.78.0.13") && strings.Contains(c[len(c)-1], "cloud-init")
		})
		if !slices.ContainsFunc(h.calls, func(c []string) bool {
			return c[0] == "ssh" && slices.Contains(c, "dravoip@10.78.0.13") && strings.Contains(c[len(c)-1], "dravoip-resp.service") && strings.Contains(c[len(c)-1], "enable")
		}) {
			t.Errorf("round %d: no probe responder on worker-c", round)
		}
		if _, err := os.Stat(filepath.Join(e.EvidenceDir, "lab-build", testBuild, "serial", "first-boot", "worker-c.log")); !booted || err != nil {
			t.Errorf("round %d: first boot waited for %t, its serial log %v", round, booted, err)
		}
		defines := len(h.calls)
		if err := CreateWorkerC(t.Context(), e, o); err == nil || len(h.calls) > defines+1 {
			t.Errorf("round %d: a second create: %v, calls %q", round, err, h.calls[defines:])
		}
		// As labctl worker-c remove will.
		delete(h.domains, d)
		for _, p := range files {
			delete(h.files, p)
		}
		for _, r := range []Resource{{Kind: KindDomain, Name: d}, {Kind: KindFile, Name: files[0]}, {Kind: KindFile, Name: files[1]}, {Kind: KindFile, Name: files[2]}} {
			if err := a.Removed(r); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Without a fact of worker-c, create-worker-c fails and writes no record.
func TestCreateWorkerCFactsFail(t *testing.T) {
	_, e, o := workerCLab(t)
	exec := e.Exec
	e.Exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if argv[0] == "ssh" && strings.Contains(argv[len(argv)-1], "/proc/cmdline") {
			return nil, nil, &lab.ExitError{Code: 255}
		}
		return exec(ctx, argv, stdin)
	}
	err := CreateWorkerC(t.Context(), e, o)
	_, serr := os.Stat(filepath.Join(e.EvidenceDir, "lab-build", testBuild, "worker-c.json"))
	if err == nil || !strings.Contains(err.Error(), "/proc/cmdline") || !errors.Is(serr, fs.ErrNotExist) {
		t.Errorf("create: %v; worker-c.json: %v", err, serr)
	}
}

// worker-c takes the disk cache from the build record: create-worker-c
// has no -disk-cache.
func TestCreateWorkerCDiskCache(t *testing.T) {
	h, e, o := workerCLabCache(t, lab.DiskCacheUnsafe)
	o.DiskCache = ""
	if err := CreateWorkerC(t.Context(), e, o); err != nil {
		t.Fatal(err)
	}
	if x := h.domains[lab.DomainName("worker-c")].xml; strings.Count(x, `cache="unsafe"`) != 1 {
		t.Errorf("worker-c domain XML:\n%s", x)
	}
}

// worker-c installs the versions its build was made with, which
// DefaultVersions may have moved past since.
func TestCreateWorkerCBuildVersions(t *testing.T) {
	_, e, o := workerCLab(t)
	p := filepath.Join(e.StateDir, "builds", testBuild, "build.json")
	var rec lab.BuildRecord
	if err := readJSON(p, &rec); err != nil {
		t.Fatal(err)
	}
	rec.Versions.KubeDeb = "1.37.4-1.1"
	b, err := json.Marshal(rec)
	if err == nil {
		err = os.WriteFile(p, b, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := CreateWorkerC(t.Context(), e, o); err != nil {
		t.Fatal(err)
	}
	ud, err := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "seed", "worker-c", "user-data"))
	if want := "DRAVOIP_KUBE_DEB=1.37.4-1.1"; err != nil || !strings.Contains(string(ud), want) {
		t.Errorf("worker-c's user-data lacks %q: %v", want, err)
	}
}

// Removing worker-c saves its serial log, undefines its domain, removes
// its files, rotated logs too, and records each removed; again it is a
// no-op.
func TestRemoveWorkerC(t *testing.T) {
	h, e, o := workerCLab(t)
	if err := CreateWorkerC(t.Context(), e, o); err != nil {
		t.Fatal(err)
	}
	d := lab.DomainName("worker-c")
	h.files[lab.SerialPath("worker-c")+".1"] = fakeFile{mode: 0o600}
	for range 2 {
		if err := RemoveWorkerC(t.Context(), e, testBuild); err != nil {
			t.Fatal(err)
		}
	}
	u, _ := lab.VMUUID("worker-c")
	undefines := 0
	for _, c := range h.calls {
		if strings.Join(c, " ") == virshKey("undefine", "--snapshots-metadata", u) {
			undefines++
		}
	}
	if h.domains[d] != nil || undefines != 1 {
		t.Errorf("domain %+v, %d undefines", h.domains[d], undefines)
	}
	for p := range h.files {
		if strings.Contains(p, "/worker-c") {
			t.Errorf("%s is still there", p)
		}
	}
	a := load(t, e.StateDir).Current
	for _, r := range a.Inventory.Resources {
		if strings.Contains(r.Name, "worker-c") && r.Step != StepRemoved {
			t.Errorf("%s %s is %s", r.Kind, r.Name, r.Step)
		}
	}
	if _, err := os.Stat(filepath.Join(e.EvidenceDir, "lab-build", testBuild, "serial", "worker-c-remove", "worker-c.log.1")); err != nil {
		t.Errorf("rotated serial log: %v", err)
	}
}

// A file of worker-c still there after its rm, or a domain after its
// undefine, is an error.
func TestRemoveWorkerCReadsBack(t *testing.T) {
	u, _ := lab.VMUUID("worker-c")
	d := lab.DomainName("worker-c")
	for name, stay := range map[string]func(h *fakeHost){
		"file": func(h *fakeHost) { h.noop[sudoKey("rm", "-f", "--", lab.SeedPath("worker-c"))] = true },
		"domain": func(h *fakeHost) {
			h.before[virshKey("undefine", "--snapshots-metadata", u)] = func() {
				h.before[virshKey("list", "--all", "--name")] = func() { h.domains[d] = &fakeDomain{uuid: u, state: "shut off"} }
			}
		},
	} {
		h, e, o := workerCLab(t)
		if err := CreateWorkerC(t.Context(), e, o); err != nil {
			t.Fatal(err)
		}
		stay(h)
		if err := RemoveWorkerC(t.Context(), e, testBuild); err == nil {
			t.Errorf("%s still there: no error", name)
		}
	}
}

// A failed read back of worker-c's files is an error, and their records
// stay as they were.
func TestRemoveWorkerCListFails(t *testing.T) {
	h, e, o := workerCLab(t)
	if err := CreateWorkerC(t.Context(), e, o); err != nil {
		t.Fatal(err)
	}
	disk, ls := lab.DiskPath("worker-c"), sudoKey("ls", "-1A", "--", lab.ImageDir)
	h.before[sudoKey("rm", "-f", "--", disk)] = func() { h.fail[ls] = &lab.ExitError{Code: 2, Stderr: "ls: cannot open directory"} }
	err := RemoveWorkerC(t.Context(), e, testBuild)
	// recordOf finds no record that is Removed.
	if _, ok := recordOf(load(t, e.StateDir).Current, KindFile, disk); err == nil || !strings.Contains(err.Error(), "cannot open directory") || !ok {
		t.Errorf("remove with a failed read back: %v, disk still recorded %t; want an error and the disk recorded", err, ok)
	}
}

// A worker-c domain the build does not record is left alone.
func TestRemoveWorkerCUnrecorded(t *testing.T) {
	h, e, _ := workerCLab(t)
	u, _ := lab.VMUUID("worker-c")
	h.domains[lab.DomainName("worker-c")] = &fakeDomain{uuid: u, state: "running", persistent: true}
	if err := RemoveWorkerC(t.Context(), e, testBuild); err == nil || h.domains[lab.DomainName("worker-c")].state != "running" {
		t.Errorf("remove: %v", err)
	}
}

// A worker-c whose start failed after its define, its record left at
// intent with no UUID, is removed by the UUID libvirt reads back, and
// made again.
func TestRemoveWorkerCStartFailed(t *testing.T) {
	h, e, o := workerCLab(t)
	d := lab.DomainName("worker-c")
	h.fail[virshKey("start", d)] = &lab.ExitError{Code: 1, Stderr: "error: failed to start domain"}
	if err := CreateWorkerC(t.Context(), e, o); err == nil {
		t.Fatal("create with a failed start: no error")
	}
	if r, ok := recordOf(load(t, e.StateDir).Current, KindDomain, d); !ok || r.Step != StepIntent || r.Detail["uuid"] != "" {
		t.Fatalf("domain record %+v, want intent without a UUID", r)
	}
	// A running domain of that name with another UUID is not worker-c's.
	u := h.domains[d].uuid
	h.domains[d].uuid, h.domains[d].state = "11111111-2222-3333-4444-555555555555", "running"
	calls := len(h.calls)
	err := RemoveWorkerC(t.Context(), e, testBuild)
	if err == nil || !strings.Contains(err.Error(), "not worker-c's") || h.domains[d] == nil {
		t.Errorf("remove of a domain with another UUID: %v", err)
	}
	for _, c := range h.calls[calls:] {
		if slices.Contains(c, "undefine") || slices.Contains(c, "destroy") {
			t.Errorf("ran %q on a domain with another UUID", c)
		}
	}
	h.domains[d].uuid, h.domains[d].state = u, "shut off"
	if err := RemoveWorkerC(t.Context(), e, testBuild); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if h.domains[d] != nil {
		t.Errorf("%s is still there", d)
	}
	delete(h.fail, virshKey("start", d))
	if err := CreateWorkerC(t.Context(), e, o); err != nil {
		t.Errorf("create again: %v", err)
	}
}

// A worker-c whose disk failed to install, its files left at intent, is
// removed and made again.
func TestRemoveWorkerCInstallFailed(t *testing.T) {
	h, e, o := workerCLab(t)
	disk := lab.DiskPath("worker-c")
	key := stableKey(sudoKey("install", "-m", "0600", "-o", "root", "-g", "root", filepath.Join(e.StateDir, "builds", testBuild, "work", "worker-c.qcow2"), disk))
	h.fail[key] = &lab.ExitError{Code: 1, Stderr: "install: cannot create regular file"}
	if err := CreateWorkerC(t.Context(), e, o); err == nil {
		t.Fatal("create with a failed install: no error")
	}
	if r, ok := recordOf(load(t, e.StateDir).Current, KindFile, disk); !ok || r.Step != StepIntent {
		t.Fatalf("disk record %+v, want intent", r)
	}
	if err := RemoveWorkerC(t.Context(), e, testBuild); err != nil {
		t.Fatalf("remove: %v", err)
	}
	delete(h.fail, key)
	if err := CreateWorkerC(t.Context(), e, o); err != nil {
		t.Errorf("create again: %v", err)
	}
}

// worker-c joins under the node name it is given, with a token cp makes
// and deletes after, which no argv and no error holds, and no join
// config is left. It waits for the Node to exist before it waits for it
// to be Ready.
func TestJoinWorkerC(t *testing.T) {
	const token = "abcdef.0123456789abcdef"
	for _, fail := range []bool{false, true} {
		h, e, o := workerCLab(t)
		if err := CreateWorkerC(t.Context(), e, o); err != nil {
			t.Fatal(err)
		}
		tl := newTools(h)
		e.Exec = tl.exec
		var join string
		created := false
		tl.vm = func(vm, cmd string) ([]byte, error) {
			switch {
			case vm == "cp" && cmd == "sudo kubeadm token create --ttl 1h":
				return []byte(token + "\n"), nil
			// Node worker-a is not there before kubelet registers it.
			case vm == "cp" && strings.Contains(cmd, "wait --for=create node/worker-a"):
				created = true
			case vm == "cp" && strings.Contains(cmd, "wait --for=condition=Ready node/worker-a") && !created:
				return nil, &lab.ExitError{Code: 1, Stderr: `Error from server (NotFound): nodes "worker-a" not found`}
			case vm == "worker-c" && strings.Contains(cmd, "kubeadm join"):
				join = tl.vmFS[vm][kubeadmDir+"/join.json"]
				if fail {
					return nil, &lab.ExitError{Code: 1, Stderr: "join with " + token + " failed"}
				}
			}
			return nil, nil
		}
		err := JoinWorkerC(t.Context(), e, "worker-a")
		if fail != (err != nil) || err != nil && strings.Contains(err.Error(), token) {
			t.Errorf("join failing %t: %v", fail, err)
		}
		var cfg struct {
			Discovery        struct{ BootstrapToken struct{ Token string } }
			NodeRegistration struct {
				Name             string
				KubeletExtraArgs []struct{ Name, Value string }
			}
		}
		if err := json.Unmarshal([]byte(join), &cfg); err != nil || cfg.Discovery.BootstrapToken.Token != token || cfg.NodeRegistration.Name != "worker-a" ||
			len(cfg.NodeRegistration.KubeletExtraArgs) != 1 || cfg.NodeRegistration.KubeletExtraArgs[0].Value != "10.78.0.13" {
			t.Errorf("join failing %t: config %+v, %v", fail, cfg, err)
		}
		var cmds []string
		for _, c := range h.calls {
			if strings.Contains(strings.Join(c, " "), "0123456789abcdef") {
				t.Errorf("join failing %t: an argv holds the token secret: %q", fail, c)
			}
			if c[0] == "ssh" {
				cmds = append(cmds, vmOf(c[len(c)-3])+" "+strings.Join(unquote(t, c[len(c)-1]), " "))
			}
		}
		for _, want := range []string{"cp sudo kubeadm token delete abcdef", "worker-c rm -r -- " + kubeadmDir} {
			if !slices.Contains(cmds, want) {
				t.Errorf("join failing %t: no %q in %q", fail, want, cmds)
			}
		}
		if waited := slices.Contains(cmds, "cp "+kubectl+"wait --for=condition=Ready node/worker-a --timeout=600s"); waited == fail {
			t.Errorf("join failing %t: waited for the Node %t", fail, waited)
		}
		if _, err := os.Stat(filepath.Join(e.StateDir, "builds", testBuild, "kubeadm")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("join failing %t: local join config: %v", fail, err)
		}
	}
}

// labctl makes worker-c and removes it again; join wants -node.
func TestMainWorkerC(t *testing.T) {
	tempHome(t)
	if code, _, stderr := mainRun("join-worker-c"); code != 2 || !strings.Contains(stderr, "-node") {
		t.Errorf("join without -node: exit %d, %s", code, stderr)
	}
	h, e, o := workerCLab(t)
	old := newEnv
	newEnv = func(flags, io.Writer) Env { return e }
	t.Cleanup(func() { newEnv = old })
	d := lab.DomainName("worker-c")
	if code, _, stderr := mainRun("create-worker-c", "-state", e.StateDir, "-base-image", o.BaseImage); code != 0 || h.domains[d] == nil {
		t.Fatalf("create: exit %d, %s", code, stderr)
	}
	// A runner that holds the lab lock passes it with -lock-fd.
	lock, err := Lock("d13", e.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if code, _, stderr := mainRun("remove-worker-c", "-state", e.StateDir); code != 1 || !strings.Contains(stderr, "locked") || h.domains[d] == nil {
		t.Errorf("remove without -lock-fd while locked: exit %d, %s", code, stderr)
	}
	fd, err := syscall.Dup(int(lock.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := mainRun("remove-worker-c", "-state", e.StateDir, "-lock-fd", strconv.Itoa(fd)); code != 0 || h.domains[d] != nil {
		t.Errorf("remove with -lock-fd: exit %d, %s", code, stderr)
	}
}

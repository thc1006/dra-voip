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
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestDownZeroWritesBeforeOwnership(t *testing.T) {
	for name, spoil := range map[string]func(h *fakeHost, e Env){
		"domain of another build":  func(h *fakeHost, e Env) { h.domains["dravoip-lab-ua-2"].xml = domainXML("ua-2", otherBuild, "") },
		"network of another build": func(h *fakeHost, e Env) { h.networks[lab.MgmtNetwork].build = otherBuild },
		"unknown query":            func(h *fakeHost, e Env) { h.fail[virshKey("domstate", "dravoip-lab-cp")] = &lab.ExitError{Code: 1} },
		"another domain uses lab-media": func(h *fakeHost, e Env) {
			h.domains["other-vm"] = &fakeDomain{uuid: "11111111-2222-3333-4444-555555555555", state: "running", persistent: true,
				xml: "<domain><name>other-vm</name><devices><interface type='network'><source network='dravoip-lab-media'/></interface></devices></domain>"}
		},
		"stray file in the image directory": func(h *fakeHost, e Env) { h.files[lab.ImageDir+"/notes.txt"] = fakeFile{mode: 0o644} },
		"table listed other than loaded": func(h *fakeHost, e Env) {
			recordAgain(t, e, Resource{Kind: KindTable, Name: tableName, Step: StepCreated, Detail: map[string]string{"sha256": sha256Hex("x")}})
		},
		"table in no inventory": func(h *fakeHost, e Env) { unrecord(t, e, KindTable, tableName) },
		"domain recorded removed": func(h *fakeHost, e Env) {
			recordAgain(t, e, Resource{Kind: KindDomain, Name: "dravoip-lab-ua-2", Step: StepRemoved})
		},
		"pointers to two builds": func(h *fakeHost, e Env) {
			from, to := filepath.Join(e.StateDir, "builds", testBuild), filepath.Join(e.StateDir, "builds", otherBuild)
			if err := os.Mkdir(to, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"state.json", "resources.json"} {
				b, err := os.ReadFile(filepath.Join(from, name))
				if err == nil {
					err = os.WriteFile(filepath.Join(to, name), []byte(strings.ReplaceAll(string(b), testBuild, otherBuild)), 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(e.StateDir, "pending"), []byte(otherBuild+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"broken state file": func(h *fakeHost, e Env) {
			if err := os.WriteFile(filepath.Join(e.StateDir, "builds", testBuild, "state.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, e := labHost(t, true, nil)
			spoil(h, e)
			before, evBefore := tree(t, e.StateDir), tree(t, e.EvidenceDir)
			if _, err := Down(t.Context(), e, DownOptions{}); err == nil {
				t.Fatal("Down did not refuse")
			}
			if c := h.changing(); len(c) != 0 {
				t.Errorf("changing calls %q", c)
			}
			if after := tree(t, e.StateDir); !maps.Equal(before, after) {
				t.Error("the state directory changed")
			}
			if after := tree(t, e.EvidenceDir); !maps.Equal(evBefore, after) {
				t.Error("the evidence directory changed")
			}
		})
	}
}

// unrecord drops the record of kind and name from e's current build.
func unrecord(t *testing.T, e Env, kind, name string) {
	t.Helper()
	a := load(t, e.StateDir).Current
	a.Inventory.Resources = slices.DeleteFunc(a.Inventory.Resources, func(r Resource) bool { return r.Kind == kind && r.Name == name })
	if err := a.writeJSON(resourceName, a.Inventory); err != nil {
		t.Fatal(err)
	}
}

// prepared is prepareDown on h's lab, which must pass.
func prepared(t *testing.T, e Env) *teardown {
	t.Helper()
	td, err := prepareDown(t.Context(), e, DownOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return td
}

// indexOf returns the index of the first call that starts with prefix, or
// -1.
func (h *fakeHost) indexOf(prefix string) int {
	return slices.IndexFunc(h.calls, func(c []string) bool { return strings.HasPrefix(strings.Join(c, " "), prefix) })
}

func TestDownStopsEveryActiveState(t *testing.T) {
	for _, c := range []struct {
		state      string
		persistent bool
	}{{"paused", true}, {"pmsuspended", true}, {"in shutdown", true}, {"crashed", true}, {"running", false}} {
		h, e := labHost(t, true, nil)
		cp := h.domains["dravoip-lab-cp"]
		cp.state, cp.persistent = c.state, c.persistent
		td := prepared(t, e)
		if err := td.stopDomains(t.Context()); err != nil {
			t.Fatalf("%s: %v", c.state, err)
		}
		destroy, undefine := h.indexOf(virshKey("destroy", uuidOf("cp"))), h.indexOf(virshKey("undefine"))
		undefinedCP := h.indexOf(virshKey("undefine", "--snapshots-metadata", uuidOf("cp"))) >= 0
		if destroy < 0 || (undefine >= 0 && undefine < destroy) || undefinedCP != c.persistent {
			t.Errorf("%s persistent %v: calls %q", c.state, c.persistent, h.changing())
		}
		if len(h.domains) != 0 {
			t.Errorf("%s: domains left %v", c.state, slices.Collect(maps.Keys(h.domains)))
		}
	}
}

func TestDownStopFails(t *testing.T) {
	for name, fail := range map[string]string{
		"destroy fails":     virshKey("destroy", uuidOf("cp")),
		"active list fails": virshKey("list", "--name"),
	} {
		h, e := labHost(t, true, nil)
		td := prepared(t, e)
		h.fail[fail] = &lab.ExitError{Code: 1}
		if err := td.stopDomains(t.Context()); err == nil {
			t.Errorf("%s: no error", name)
		}
		if i := h.indexOf(virshKey("undefine")); i >= 0 {
			t.Errorf("%s: undefined while a domain may run", name)
		}
	}
}

func TestDownDomainExitsDuringStop(t *testing.T) {
	h, e := labHost(t, true, nil)
	h.domains["dravoip-lab-ua-1"].persistent = false
	td := prepared(t, e)
	// cp stops by itself just before destroy, which then fails.
	h.before[virshKey("destroy", uuidOf("cp"))] = func() { h.domains["dravoip-lab-cp"].state = "shut off" }
	h.fail[virshKey("destroy", uuidOf("cp"))] = &lab.ExitError{Code: 1, Stderr: "error: Requested operation is not valid: domain is not running"}
	if err := td.stopDomains(t.Context()); err != nil {
		t.Fatal(err)
	}
	if h.indexOf(virshKey("undefine", "--snapshots-metadata", uuidOf("ua-1"))) >= 0 {
		t.Error("transient ua-1 was undefined")
	}
	if len(h.domains) != 0 {
		t.Errorf("domains left %v", slices.Collect(maps.Keys(h.domains)))
	}
}

// A domain defined anew under a lab name after the proof has another UUID
// and is neither stopped nor undefined.
func TestDownDomainReplaced(t *testing.T) {
	h, e := labHost(t, true, nil)
	td := prepared(t, e)
	h.domains["dravoip-lab-cp"] = &fakeDomain{uuid: "11111111-2222-3333-4444-555555555555", state: "running", persistent: true}
	if err := td.stopDomains(t.Context()); err == nil {
		t.Error("stopping passed with cp replaced")
	}
	if d := h.domains["dravoip-lab-cp"]; d == nil || d.state != "running" || !d.persistent {
		t.Errorf("the replacement of cp was stopped or undefined: %+v", d)
	}
}

func TestDownUndefineFails(t *testing.T) {
	h, e := labHost(t, true, nil)
	td := prepared(t, e)
	h.fail[virshKey("undefine", "--snapshots-metadata", uuidOf("worker-b"))] = &lab.ExitError{Code: 1}
	if err := td.stopDomains(t.Context()); err == nil {
		t.Fatal("no error")
	}
	if _, ok := h.domains["dravoip-lab-worker-b"]; !ok {
		t.Error("worker-b is gone")
	}
	s := load(t, e.StateDir)
	for _, r := range s.Current.Inventory.Resources {
		if r.Kind == KindDomain && r.Step == StepRemoved {
			t.Errorf("%s recorded removed before every domain was gone", r.Name)
		}
	}

	// An undefine that answers 0 and leaves the domain is caught by the
	// list after it.
	h, e = labHost(t, true, nil)
	td = prepared(t, e)
	h.noop[virshKey("undefine", "--snapshots-metadata", uuidOf("worker-b"))] = true
	if err := td.stopDomains(t.Context()); err == nil || !strings.Contains(err.Error(), "dravoip-lab-worker-b") {
		t.Errorf("worker-b still defined: %v", err)
	}
	for _, r := range load(t, e.StateDir).Current.Inventory.Resources {
		if r.Kind == KindDomain && r.Step == StepRemoved {
			t.Errorf("%s recorded removed while worker-b is still defined", r.Name)
		}
	}
}

func TestDownNetworks(t *testing.T) {
	h, e := labHost(t, true, nil)
	h.networks[lab.MediaNetwork].active = false
	td := prepared(t, e)
	if err := td.stopDomains(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := td.removeNetworks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if h.indexOf(virshKey("net-destroy", mediaUUID)) >= 0 || h.indexOf(virshKey("net-destroy", mgmtUUID)) < 0 {
		t.Errorf("calls %q", h.changing())
	}
	if len(h.networks) != 0 {
		t.Errorf("networks left %v", slices.Collect(maps.Keys(h.networks)))
	}
	for _, r := range load(t, e.StateDir).Current.Inventory.Resources {
		if (r.Kind == KindDomain || r.Kind == KindNetwork) != (r.Step == StepRemoved) {
			t.Errorf("%s %s is %s", r.Kind, r.Name, r.Step)
		}
	}

	h, e = labHost(t, true, nil)
	td = prepared(t, e)
	h.fail[virshKey("net-undefine", mgmtUUID)] = &lab.ExitError{Code: 1}
	if err := td.removeNetworks(t.Context()); err == nil {
		t.Error("a failed net-undefine passed")
	}

	// A net-destroy that answers 0 and leaves the network active stops
	// removal before any net-undefine.
	h, e = labHost(t, true, nil)
	td = prepared(t, e)
	h.noop[virshKey("net-destroy", mgmtUUID)] = true
	if err := td.removeNetworks(t.Context()); err == nil {
		t.Error("lab-mgmt still active, and removal passed")
	}
	if i := h.indexOf(virshKey("net-undefine")); i >= 0 {
		t.Errorf("net-undefine while lab-mgmt is active: %q", h.calls[i])
	}

	// A net-undefine that answers 0 and leaves the network is caught by
	// the list after it.
	h, e = labHost(t, true, nil)
	td = prepared(t, e)
	h.noop[virshKey("net-undefine", mgmtUUID)] = true
	if err := td.removeNetworks(t.Context()); err == nil {
		t.Error("lab-mgmt still defined, and removal passed")
	}
	for _, r := range load(t, e.StateDir).Current.Inventory.Resources {
		if r.Kind == KindNetwork && r.Step == StepRemoved {
			t.Errorf("%s recorded removed while lab-mgmt is still defined", r.Name)
		}
	}

	// So is an inactive network defined anew after the proof.
	h, e = labHost(t, true, nil)
	h.networks[lab.MediaNetwork].active = false
	td = prepared(t, e)
	h.networks[lab.MediaNetwork] = &fakeNetwork{uuid: "9d4f3a85-6041-4c9e-8f4d-3e5f60718293", bridge: lab.MediaBridge}
	if err := td.removeNetworks(t.Context()); err == nil {
		t.Error("an inactive network defined anew was removed")
	}
	if h.networks[lab.MediaNetwork] == nil {
		t.Error("the inactive network defined anew is gone")
	}

	// A network defined anew under the lab name after the proof has
	// another UUID and stays.
	h, e = labHost(t, true, nil)
	td = prepared(t, e)
	h.networks[lab.MgmtNetwork].uuid = "9d4f3a85-6041-4c9e-8f4d-3e5f60718293"
	if err := td.removeNetworks(t.Context()); err == nil {
		t.Error("a network defined anew was removed")
	}
	if n := h.networks[lab.MgmtNetwork]; n == nil || !n.active {
		t.Error("the network defined anew was stopped or undefined")
	}
}

// secrets adds the local files of a build that down must remove.
func secrets(t *testing.T, e Env, build string) {
	t.Helper()
	dir := filepath.Join(e.StateDir, "builds", build)
	for _, p := range []string{"ssh/id_ed25519", "seed/cp/user-data", "kubeadm/init.json", "work/cp.qcow2", "kubeconfig", "build.json"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// downClean runs Down and checks that nothing of the lab is left.
func downClean(t *testing.T, h *fakeHost, e Env) lab.ResidueSummary {
	t.Helper()
	sum, err := Down(t.Context(), e, DownOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f, err := Discover(t.Context(), e)
	if err != nil || len(f.Domains)+len(f.Networks)+len(f.Files)+len(f.Unknown) != 0 || f.Table.Present {
		t.Errorf("after Down: %+v %v", f, err)
	}
	if s := load(t, e.StateDir); s.Current != nil || s.Pending != nil {
		t.Error("a pointer is left")
	}
	return sum
}

func TestDownOrder(t *testing.T) {
	h, e := labHost(t, true, nil)
	sum := downClean(t, h, e)
	if len(sum.Violations) != 0 || sum.BuildID != testBuild {
		t.Errorf("summary %+v", sum)
	}
	var steps []string
	for _, c := range h.changing() {
		f := strings.Fields(strings.TrimPrefix(strings.TrimPrefix(c, "env LC_ALL=C virsh -c qemu:///system "), "sudo -n -- "))
		steps = append(steps, f[0])
	}
	want := []string{"destroy", "destroy", "destroy", "destroy", "destroy",
		"undefine", "undefine", "undefine", "undefine", "undefine", "net-destroy", "net-destroy", "net-undefine", "net-undefine", "nft"}
	for range 18 {
		want = append(want, "rm")
	}
	want = append(want, "rmdir", "rmdir")
	if !slices.Equal(steps, want) {
		t.Errorf("steps %q, want %q", steps, want)
	}
	// Serial logs are saved before anything stops.
	if cat := h.indexOf(sudoKey("cat", "--", lab.SerialPath("cp"))); cat < 0 || cat > h.indexOf(virshKey("destroy")) {
		t.Errorf("cp's serial log read at %d", cat)
	}
	serial := filepath.Join(e.EvidenceDir, "lab-build", testBuild, "serial")
	for _, name := range []string{"cp.log", "cp.log.0", "ua-2.log"} {
		if _, err := os.Stat(filepath.Join(serial, name)); err != nil {
			t.Error(err)
		}
	}
}

func TestDownRemovesSecrets(t *testing.T) {
	h, e := labHost(t, true, nil)
	secrets(t, e, testBuild)
	downClean(t, h, e)
	dir := filepath.Join(e.StateDir, "builds", testBuild)
	for _, p := range []string{"ssh", "seed", "kubeadm", "kubeconfig", "work"} {
		if _, err := os.Lstat(filepath.Join(dir, p)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: %v", p, err)
		}
	}
	for _, p := range []string{"state.json", "resources.json", "build.json", "host/tables-before-prereq.txt", "residue-full.json"} {
		if _, err := os.Lstat(filepath.Join(dir, p)); err != nil {
			t.Error(err)
		}
	}
	var inv Inventory
	if err := readJSON(filepath.Join(dir, "resources.json"), &inv); err != nil {
		t.Fatal(err)
	}
	for _, r := range inv.Resources {
		if r.Step != StepRemoved {
			t.Errorf("%s %s is %s", r.Kind, r.Name, r.Step)
		}
	}
}

// A pointer that names another build by the end of teardown stays.
func TestDownKeepsOtherPointer(t *testing.T) {
	h, e := labHost(t, false, nil)
	h.before[sudoKey("rmdir", "--", lab.ImageDir)] = func() {
		if err := os.WriteFile(filepath.Join(e.StateDir, "current"), []byte(otherBuild+"\n"), 0o600); err != nil {
			t.Error(err)
		}
	}
	if _, err := Down(t.Context(), e, DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(e.StateDir, "current")); err != nil || string(b) != otherBuild+"\n" {
		t.Errorf("current holds %q %v, want %s", b, err, otherBuild)
	}
	if _, err := os.Lstat(filepath.Join(e.StateDir, "pending")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("pending: %v, want none", err)
	}
}

// A lab domain back on the host by the end keeps the keys and the pointer:
// without them no later down could claim it.
func TestDownChecksAllGoneAtEnd(t *testing.T) {
	h, e := labHost(t, true, nil)
	secrets(t, e, testBuild)
	h.before[sudoKey("rmdir", "--", lab.ImageDir)] = func() {
		h.domains["dravoip-lab-cp"] = &fakeDomain{uuid: uuidOf("cp"), state: "running", persistent: true, xml: domainXML("cp", testBuild, "")}
	}
	if _, err := Down(t.Context(), e, DownOptions{}); err == nil || !strings.Contains(err.Error(), "dravoip-lab-cp") {
		t.Fatalf("Down with cp back: %v", err)
	}
	for _, p := range []string{filepath.Join(e.StateDir, "builds", testBuild, "ssh"), filepath.Join(e.StateDir, "current")} {
		if _, err := os.Lstat(p); err != nil {
			t.Error(err)
		}
	}
}

// A lab table changed after the proof stays.
func TestDownTableChangedAfterProof(t *testing.T) {
	h, e := labHost(t, true, nil)
	td := prepared(t, e)
	h.labTable = strings.Replace(labListing, "\tchain post {", "\tchain someone {\n\t\ttype filter hook prerouting priority 0; policy accept;\n\t}\n\tchain post {", 1)
	if err := td.removeTable(t.Context()); err == nil {
		t.Error("a changed table was deleted")
	}
	if h.labTable == "" || h.indexOf(sudoKey("nft", "delete")) >= 0 {
		t.Error("the changed table is gone")
	}

	// A table that cannot be listed again is not known to be the lab's.
	h, e = labHost(t, true, nil)
	td = prepared(t, e)
	h.fail[sudoKey("nft", "-s", "list", "table", "bridge", "dravoip_lab")] = &lab.ExitError{Code: 1}
	if err := td.removeTable(t.Context()); err == nil {
		t.Error("a table that cannot be listed was deleted")
	}
	if h.labTable == "" || h.indexOf(sudoKey("nft", "delete")) >= 0 {
		t.Error("the table that cannot be listed is gone")
	}
}

// A domain that comes to use a lab file during teardown stops it before
// any file goes, whatever its name or state.
func TestDownConsumerAppearsMidway(t *testing.T) {
	disk := "<disk type='file'><source file='" + lab.DiskPath("cp") + "'/></disk>"
	seed := "<disk type='file'><source file='" + lab.SeedPath("ua-1") + "'/></disk>"
	for name, add := range map[string]func(h *fakeHost) *fakeDomain{
		"other-vm": func(h *fakeHost) *fakeDomain { return otherVM(disk, "") },
		"dravoip-lab-cp": func(h *fakeHost) *fakeDomain {
			return &fakeDomain{uuid: uuidOf("cp"), state: "running", persistent: true, xml: domainXML("cp", "", disk)}
		},
		"dravoip-lab-x": func(h *fakeHost) *fakeDomain {
			return &fakeDomain{uuid: "11111111-2222-3333-4444-555555555555", state: "running", persistent: true, xml: domainXML("x", "", disk)}
		},
		"unreadable other-vm": func(h *fakeHost) *fakeDomain {
			h.fail[virshKey("dumpxml", "other-vm")] = &lab.ExitError{Code: 1}
			return otherVM("", "")
		},
		"shut off other-vm": func(h *fakeHost) *fakeDomain {
			d := otherVM("", seed)
			d.state = "shut off"
			return d
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, e := labHost(t, true, nil)
			secrets(t, e, testBuild)
			h.appArmor["libvirt-"+uuidOf("cp")+".files"] = "files\n"
			dom := strings.TrimPrefix(name, "unreadable ")
			dom = strings.TrimPrefix(dom, "shut off ")
			h.before[sudoKey("nft", "delete", "table", "bridge", "dravoip_lab")] = func() { h.domains[dom] = add(h) }
			if _, err := Down(t.Context(), e, DownOptions{}); err == nil || !strings.Contains(err.Error(), dom) {
				t.Fatalf("Down: %v", err)
			}
			if i := h.indexOf(sudoKey("rm")); i >= 0 {
				t.Errorf("removed a file: %q", h.calls[i])
			}
			for _, p := range []string{filepath.Join(e.StateDir, "builds", testBuild, "ssh"), filepath.Join(e.StateDir, "current")} {
				if _, err := os.Lstat(p); err != nil {
					t.Error(err)
				}
			}
			if _, ok := h.files[lab.DiskPath("cp")]; !ok {
				t.Error("cp's disk is gone")
			}
		})
	}
}

func TestDownPendingLocalOnly(t *testing.T) {
	h := cleanHost(t)
	e := h.env()
	a, err := NewAttempt(e.StateDir, testBuild, prereqRaw())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Intent(Resource{Kind: KindDir, Name: lab.ImageDir}); err != nil {
		t.Fatal(err)
	}
	secrets(t, e, testBuild)
	for range 2 {
		if _, err := Down(t.Context(), e, DownOptions{}); err != nil {
			t.Fatal(err)
		}
		if c := h.changing(); len(c) != 0 {
			t.Errorf("changing calls %q", c)
		}
	}
	dir := filepath.Join(e.StateDir, "builds", testBuild)
	for p, gone := range map[string]bool{"ssh": true, "seed": true, "work": true, "state.json": false, "build.json": false, "host": false} {
		if _, err := os.Lstat(filepath.Join(dir, p)); errors.Is(err, fs.ErrNotExist) != gone {
			t.Errorf("%s: %v", p, err)
		}
	}
	if s := load(t, e.StateDir); s.Pending != nil {
		t.Error("pending is left")
	}
}

func TestDownIdempotent(t *testing.T) {
	h := cleanHost(t)
	e := h.env()
	before, evBefore := tree(t, e.StateDir), tree(t, e.EvidenceDir)
	sum, err := Down(t.Context(), e, DownOptions{})
	if err != nil || len(sum.Violations) != 0 {
		t.Fatalf("%+v %v", sum, err)
	}
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changing calls %q", c)
	}
	if !maps.Equal(before, tree(t, e.StateDir)) || !maps.Equal(evBefore, tree(t, e.EvidenceDir)) {
		t.Error("a file was written without a build")
	}
}

func TestDownInterruptedTwice(t *testing.T) {
	h, e := labHost(t, true, nil)
	secrets(t, e, testBuild)
	h.fail[virshKey("net-destroy", mgmtUUID)] = &lab.ExitError{Code: 1}
	if _, err := Down(t.Context(), e, DownOptions{}); err == nil {
		t.Fatal("first Down passed")
	}
	delete(h.fail, virshKey("net-destroy", mgmtUUID))
	h.fail[sudoKey("rm", "-f", "--", lab.SeedPath("ua-1"))] = &lab.ExitError{Code: 1}
	if _, err := Down(t.Context(), e, DownOptions{}); err == nil {
		t.Fatal("second Down passed")
	}
	delete(h.fail, sudoKey("rm", "-f", "--", lab.SeedPath("ua-1")))
	downClean(t, h, e)
}

func TestDownHostObjectsGoneRecordRemains(t *testing.T) {
	h, e := labHost(t, true, nil)
	secrets(t, e, testBuild)
	clear(h.domains)
	clear(h.networks)
	clear(h.files)
	h.labTable = ""
	downClean(t, h, e)
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changing calls %q", c)
	}
	var inv Inventory
	if err := readJSON(filepath.Join(e.StateDir, "builds", testBuild, "resources.json"), &inv); err != nil {
		t.Fatal(err)
	}
	for _, r := range inv.Resources {
		if r.Step != StepRemoved {
			t.Errorf("%s %s is %s, though it is gone", r.Kind, r.Name, r.Step)
		}
	}
}

func TestDownRetry(t *testing.T) {
	failing := func(h *fakeHost, k string) { h.fail[k] = &lab.ExitError{Code: 1} }
	for name, setup := range map[string]func(h *fakeHost){
		"destroy":  func(h *fakeHost) { failing(h, virshKey("destroy", uuidOf("cp"))) },
		"undefine": func(h *fakeHost) { failing(h, virshKey("undefine", "--snapshots-metadata", uuidOf("ua-2"))) },
		// The active list fails only once the domains are being stopped.
		"active list": func(h *fakeHost) {
			h.before[virshKey("destroy", uuidOf("ua-2"))] = func() { failing(h, virshKey("list", "--name")) }
		},
		"net-undefine": func(h *fakeHost) { failing(h, virshKey("net-undefine", mediaUUID)) },
		"nft delete":   func(h *fakeHost) { failing(h, sudoKey("nft", "delete", "table", "bridge", "dravoip_lab")) },
		"rm":           func(h *fakeHost) { failing(h, sudoKey("rm", "-f", "--", lab.DiskPath("worker-a"))) },
		"rmdir":        func(h *fakeHost) { failing(h, sudoKey("rmdir", "--", lab.ImageDir)) },
		"residue":      func(h *fakeHost) { failing(h, sudoKey("iptables-save")) },
		// Steps that answer 0 and change nothing.
		"net-undefine does nothing": func(h *fakeHost) { h.noop[virshKey("net-undefine", mediaUUID)] = true },
		"nft delete does nothing":   func(h *fakeHost) { h.noop[sudoKey("nft", "delete", "table", "bridge", "dravoip_lab")] = true },
		"rm does nothing":           func(h *fakeHost) { h.noop[sudoKey("rm", "-f", "--", lab.DiskPath("cp"))] = true },
	} {
		t.Run(name, func(t *testing.T) {
			h, e := labHost(t, true, nil)
			secrets(t, e, testBuild)
			setup(h)
			if _, err := Down(t.Context(), e, DownOptions{}); err == nil {
				t.Fatal("Down passed")
			}
			if _, err := os.Stat(filepath.Join(e.StateDir, "builds", testBuild, "ssh")); err != nil {
				t.Errorf("keys removed after a failed Down: %v", err)
			}
			clear(h.fail)
			clear(h.before)
			clear(h.noop)
			downClean(t, h, e)
		})
	}
}

func TestDownReportsResidue(t *testing.T) {
	h, e := labHost(t, true, nil)
	h.iptables = "-A FORWARD -i lab-mgmt -j ACCEPT\n"
	_, err := Down(t.Context(), e, DownOptions{})
	if err == nil || !strings.Contains(err.Error(), filepath.Join(e.EvidenceDir, "lab-build", testBuild, "residue.json")) {
		t.Fatalf("error %v does not point at the evidence", err)
	}
	if s := load(t, e.StateDir); s.Current == nil {
		t.Error("current was removed")
	}
}

// The errors of the down and residue phases, as rebuild runs them,
// start with a reason code.
func TestDownReasonCodes(t *testing.T) {
	for _, c := range []struct {
		name, want string
		spoil      func(h *fakeHost, e Env)
	}{
		{"domain of another build", "down/not-proven", func(h *fakeHost, _ Env) {
			h.domains["dravoip-lab-ua-2"].xml = domainXML("ua-2", otherBuild, "")
		}},
		{"undefine fails", "down/remove", func(h *fakeHost, _ Env) { h.fail[virshKey("undefine", "--snapshots-metadata", uuidOf("cp"))] = errExit }},
		{"residue", "residue/violations", func(h *fakeHost, _ Env) { h.iptables = "-A FORWARD -i lab-mgmt -j ACCEPT\n" }},
		{"cp back", "residue/still-present", func(h *fakeHost, _ Env) {
			h.before[sudoKey("rmdir", "--", lab.ImageDir)] = func() {
				h.domains["dravoip-lab-cp"] = &fakeDomain{uuid: uuidOf("cp"), state: "running", persistent: true, xml: domainXML("cp", testBuild, "")}
			}
		}},
		{"keys not removable", "residue/state", func(_ *fakeHost, e Env) {
			secrets(t, e, testBuild)
			ssh := filepath.Join(e.StateDir, "builds", testBuild, "ssh")
			if err := os.Chmod(ssh, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(ssh, 0o700) })
		}},
	} {
		if c.want == "residue/state" && os.Geteuid() == 0 {
			continue // root removes files from a directory of mode 0500
		}
		h, e := labHost(t, true, nil)
		c.spoil(h, e)
		td, err := prepareDown(t.Context(), e, DownOptions{})
		if err == nil {
			err = td.remove(t.Context())
		}
		if err == nil {
			_, err = td.finish(t.Context())
		}
		if err == nil || reasonCodes(err.Error()) != c.want {
			t.Errorf("%s: %v; want reason code %s", c.name, err, c.want)
		}
	}
}

func TestDownNeverTouches(t *testing.T) {
	h, e := labHost(t, true, nil)
	h.networks["default"] = &fakeNetwork{uuid: "22222222-3333-4444-5555-666666666666", bridge: "virbr0"}
	downClean(t, h, e)
	for _, c := range h.changing() {
		for _, bad := range []string{"nftables", "libvirtd", "net-undefine default", "libvirt_network", "/etc/", "ip_forward", "sysctl"} {
			if strings.Contains(c, bad) {
				t.Errorf("call %q", c)
			}
		}
	}
}

func TestDownSavesSerialLogs(t *testing.T) {
	h, e := labHost(t, true, nil)
	delete(h.files, lab.SerialPath("ua-1")) // ua-1 never started
	td := prepared(t, e)
	if err := td.saveSerialLogs(t.Context()); err != nil {
		t.Fatal(err)
	}
	serial := filepath.Join(e.EvidenceDir, "lab-build", testBuild, "serial")
	var names []string
	entries, err := os.ReadDir(serial)
	for _, d := range entries {
		names = append(names, d.Name())
	}
	if want := []string{"cp.log", "cp.log.0", "ua-2.log", "worker-a.log", "worker-b.log"}; err != nil || !slices.Equal(names, want) {
		t.Errorf("saved %q %v, want %q", names, err, want)
	}
	if b, err := os.ReadFile(filepath.Join(serial, "cp.log.0")); err != nil || string(b) != "serial of cp-serial.log.0\n" {
		t.Errorf("cp.log.0 holds %q %v", b, err)
	}
	h.fail[sudoKey("cat", "--", lab.SerialPath("worker-a"))] = &lab.ExitError{Code: 1}
	if err := td.saveSerialLogs(t.Context()); err == nil {
		t.Error("a serial log that cannot be read was skipped")
	}
}

// A lab host that crashed under running VMs keeps their .files.
func TestDownRemovesAppArmorFiles(t *testing.T) {
	h, e := labHost(t, true, nil)
	for _, vm := range []string{"cp", "worker-c"} {
		h.appArmor["libvirt-"+uuidOf(vm)+".files"] = "files\n"
	}
	h.appArmor["libvirt-"+uuidOf("cp")] = profile("cp")
	downClean(t, h, e)
	if left := slices.Sorted(maps.Keys(h.appArmor)); !slices.Equal(left, []string{"libvirt-" + uuidOf("cp")}) {
		t.Errorf("left %q, want cp's profile alone", left)
	}

	// A loaded profile may still use its .files, and without the list of
	// loaded profiles none goes. A failed ls or rm is an error.
	f := "libvirt-" + uuidOf("ua-1") + ".files"
	for _, c := range []struct {
		name    string
		setup   func(h *fakeHost)
		wantErr bool
	}{
		{"loaded", func(h *fakeHost) { h.profiles = "libvirt-" + strings.ToUpper(uuidOf("ua-1")) + " (enforce)\n" }, false},
		{"unreadable", func(h *fakeHost) { h.fail[sudoKey("cat", "--", "/sys/kernel/security/apparmor/profiles")] = errExit }, true},
		{"unlisted", func(h *fakeHost) { h.fail["ls -1A -- "+appArmorDir] = errExit }, true},
		{"not removed", func(h *fakeHost) { h.fail[sudoKey("rm", "-f", "--", appArmorDir+"/"+f)] = errExit }, true},
	} {
		h, e := labHost(t, true, nil)
		h.appArmor[f] = "files\n"
		c.setup(h)
		err := prepared(t, e).removeAppArmorFiles(t.Context())
		if _, kept := h.appArmor[f]; !kept || (err != nil) != c.wantErr {
			t.Errorf("%s: %s kept %v, error %v; want it kept, an error %v", c.name, f, kept, err, c.wantErr)
		}
	}
}

// A loaded profile keeps only its own .files, and Down fails its residue
// check.
func TestDownLoadedAppArmorProfile(t *testing.T) {
	h, e := labHost(t, true, nil)
	kept := "libvirt-" + uuidOf("ua-1") + ".files"
	h.appArmor[kept] = "files\n"
	// Down looks at cp before ua-1 and at worker-c after it.
	h.appArmor["libvirt-"+uuidOf("cp")+".files"] = "files\n"
	h.appArmor["libvirt-"+uuidOf("worker-c")+".files"] = "files\n"
	h.profiles = "libvirt-" + uuidOf("ua-1") + " (enforce)\n"
	if _, err := Down(t.Context(), e, DownOptions{}); err == nil || !strings.Contains(err.Error(), "residue/violations") {
		t.Errorf("Down with a loaded lab profile: %v", err)
	}
	if left := slices.Sorted(maps.Keys(h.appArmor)); !slices.Equal(left, []string{kept}) {
		t.Errorf("left %q, want %q", left, kept)
	}
}

// removedSteps returns the inventory step of each resource of kind.
func removedSteps(t *testing.T, e Env, kind string) map[string]string {
	t.Helper()
	steps := map[string]string{}
	for _, r := range load(t, e.StateDir).Current.Inventory.Resources {
		if r.Kind == kind {
			steps[r.Name] = r.Step
		}
	}
	return steps
}

func TestDownRemoveTable(t *testing.T) {
	h, e := labHost(t, true, nil)
	if err := prepared(t, e).removeTable(t.Context()); err != nil || h.labTable != "" {
		t.Fatalf("table %q left: %v", h.labTable, err)
	}
	if s := removedSteps(t, e, KindTable); s[tableName] != StepRemoved {
		t.Errorf("table steps %v", s)
	}

	// A delete that answers 0 and leaves the table is caught by the list
	// after it, and the table is not recorded removed.
	h, e = labHost(t, true, nil)
	h.noop[sudoKey("nft", "delete", "table", "bridge", "dravoip_lab")] = true
	if err := prepared(t, e).removeTable(t.Context()); err == nil || !strings.Contains(err.Error(), "still loaded") {
		t.Errorf("table still loaded: %v", err)
	}
	if s := removedSteps(t, e, KindTable); s[tableName] == StepRemoved {
		t.Errorf("table steps %v", s)
	}
}

func TestDownRemoveFiles(t *testing.T) {
	h, e := labHost(t, true, nil)
	if err := prepared(t, e).removeFiles(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(h.files) != 0 {
		t.Errorf("left %v", slices.Collect(maps.Keys(h.files)))
	}
	// Every rm comes before the rmdir of the boot directory, and that
	// before the rmdir of the image directory.
	var rmdirs []string
	for i, c := range h.changing() {
		if p, ok := strings.CutPrefix(c, sudoKey("rmdir", "--")+" "); ok {
			rmdirs = append(rmdirs, p)
		} else if len(rmdirs) > 0 {
			t.Errorf("call %d %q after an rmdir", i, c)
		}
	}
	if len(rmdirs) != 2 || rmdirs[1] != lab.ImageDir {
		t.Errorf("rmdir of %q, want the boot directory, then %s", rmdirs, lab.ImageDir)
	}
	for _, kind := range []string{KindFile, KindDir} {
		for name, step := range removedSteps(t, e, kind) {
			if step != StepRemoved {
				t.Errorf("%s %s is %s", kind, name, step)
			}
		}
	}

	// An rm that answers 0 and leaves the file stops before any rmdir,
	// and the file is not recorded removed.
	h, e = labHost(t, true, nil)
	h.noop[sudoKey("rm", "-f", "--", lab.DiskPath("cp"))] = true
	if err := prepared(t, e).removeFiles(t.Context()); err == nil || !strings.Contains(err.Error(), lab.DiskPath("cp")) {
		t.Errorf("cp's disk still there: %v", err)
	}
	if h.indexOf(sudoKey("rmdir")) >= 0 {
		t.Errorf("rmdir with cp's disk still there: %q", h.changing())
	}
	if s := removedSteps(t, e, KindFile); s[lab.DiskPath("cp")] == StepRemoved {
		t.Errorf("cp's disk is %s", s[lab.DiskPath("cp")])
	}
}

// injectorHost is labHost with an injection point, recorded as created.
func injectorHost(t *testing.T) (*fakeHost, Env) {
	t.Helper()
	h, e := labHost(t, true, nil)
	for _, p := range injectorPaths {
		h.files[p] = fakeFile{}
	}
	a := load(t, e.StateDir).Current
	r := Resource{Kind: KindInjector, Name: lab.InjectorNetns}
	if err := a.Intent(r); err != nil {
		t.Fatal(err)
	}
	if err := a.Created(r); err != nil {
		t.Fatal(err)
	}
	return h, e
}

func TestDownRemoveInjector(t *testing.T) {
	h, e := injectorHost(t)
	if err := prepared(t, e).removeInjector(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []string{"sudo -n -- ip link delete lm-injector", "sudo -n -- ip netns delete dravoip-lab-injector"}
	if got := h.changing(); !slices.Equal(got, want) {
		t.Errorf("commands %q, want %q", got, want)
	}
	if s := removedSteps(t, e, KindInjector); s[lab.InjectorNetns] != StepRemoved {
		t.Errorf("injection point steps %v", s)
	}

	// Only the namespace left: the tap is not deleted again.
	h, e = injectorHost(t)
	delete(h.files, injectorPaths[0])
	if err := prepared(t, e).removeInjector(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, want := h.changing(), []string{"sudo -n -- ip netns delete dravoip-lab-injector"}; !slices.Equal(got, want) {
		t.Errorf("namespace only: commands %q, want %q", got, want)
	}

	// A delete that answers 0 and leaves the tap is caught.
	h, e = injectorHost(t)
	h.noop[sudoKey(lab.InjectorDown()[0]...)] = true
	if err := prepared(t, e).removeInjector(t.Context()); err == nil || !strings.Contains(err.Error(), "still there") {
		t.Errorf("tap left: %v", err)
	}
	if s := removedSteps(t, e, KindInjector); s[lab.InjectorNetns] == StepRemoved {
		t.Errorf("injection point steps %v", s)
	}
}

func TestDownInjectorNotRecorded(t *testing.T) {
	h, e := injectorHost(t)
	unrecord(t, e, KindInjector, lab.InjectorNetns)
	_, err := Down(t.Context(), e, DownOptions{})
	if err == nil || !strings.Contains(err.Error(), "injection point dravoip-lab-injector is in no inventory") {
		t.Errorf("Down = %v, want the injection point not proven the lab's", err)
	}
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changed %q", c)
	}
}

func TestDownWithInjector(t *testing.T) {
	h, e := injectorHost(t)
	downClean(t, h, e)
	if here, err := injectorHere(); here || err != nil {
		t.Errorf("injection point here %t: %v", here, err)
	}
	if i, n := h.indexOf(sudoKey("ip", "link", "delete")), h.indexOf(virshKey("net-destroy")); i < 0 || i > n {
		t.Errorf("tap deleted at %d, lab-media destroyed at %d", i, n)
	}
}

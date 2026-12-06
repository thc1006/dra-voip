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
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestVirsh(t *testing.T) {
	h := newFakeHost(t)
	h.domains["other-vm"] = &fakeDomain{state: "running", persistent: true}
	e := h.env()
	names, err := e.virshList(t.Context(), "list", "--all", "--name")
	if err != nil || !slices.Equal(names, []string{"other-vm"}) {
		t.Errorf("list: %q %v", names, err)
	}
	if want := []string{"env", "LC_ALL=C", "virsh", "-c", "qemu:///system", "list", "--all", "--name"}; !slices.Equal(h.calls[0], want) {
		t.Errorf("argv %q, want %q", h.calls[0], want)
	}
	h.fail[virshKey("list", "--name")] = &lab.ExitError{Code: 1, Stderr: "error: failed to connect to the hypervisor"}
	if names, err := e.virshList(t.Context(), "list", "--name"); err == nil {
		t.Errorf("a failed virsh listed %q", names)
	}
	for _, uri := range []string{"", "qemu+ssh://lab/system", "qemu:///session"} {
		e.URI = uri
		if _, err := e.virsh(t.Context(), "list", "--all", "--name"); err == nil {
			t.Errorf("URI %q was taken", uri)
		}
	}
	if len(h.calls) != 2 {
		t.Errorf("%d calls, want 2: another URI must not reach virsh", len(h.calls))
	}
}

func discoverDomainsOf(t *testing.T, h *fakeHost) (Found, error) {
	t.Helper()
	var f Found
	err := discoverDomains(t.Context(), h.env(), &f)
	return f, err
}

func TestDiscoverDomains(t *testing.T) {
	h := newFakeHost(t)
	h.labDomains(testBuild)
	h.domains["other-vm"] = &fakeDomain{uuid: "11111111-2222-3333-4444-555555555555", state: "running", persistent: true}
	f, err := discoverDomainsOf(t, h)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range f.Domains {
		names = append(names, d.Name)
		vm := strings.TrimPrefix(d.Name, lab.DomainPrefix)
		want, _ := lab.VMUUID(vm)
		if d.UUID != want || d.State != "running" || !d.Active || !d.Persistent {
			t.Errorf("%s: %+v", d.Name, d)
		}
	}
	if want := []string{"dravoip-lab-cp", "dravoip-lab-worker-a", "dravoip-lab-worker-b", "dravoip-lab-ua-1", "dravoip-lab-ua-2"}; !slices.Equal(names, want) {
		t.Errorf("domains %q, want %q", names, want)
	}
	if len(f.Unknown) != 0 {
		t.Errorf("unknown %q", f.Unknown)
	}
}

func TestDiscoverDomainStates(t *testing.T) {
	for _, c := range []struct {
		state              string
		persistent, active bool
	}{
		{"running", true, true},
		{"paused", true, true},
		{"pmsuspended", true, true},
		{"in shutdown", true, true},
		{"crashed", true, true},
		{"shut off", true, false},
		{"running", false, true},
	} {
		h := newFakeHost(t)
		h.labDomains(testBuild)
		cp := h.domains["dravoip-lab-cp"]
		cp.state, cp.persistent = c.state, c.persistent
		f, err := discoverDomainsOf(t, h)
		if err != nil {
			t.Fatal(err)
		}
		if d := f.Domains[0]; d.State != c.state || d.Active != c.active || d.Persistent != c.persistent {
			t.Errorf("%s persistent %v: found %+v", c.state, c.persistent, d)
		}
	}
}

// A domain that came between the lists is in the active or the transient
// list only.
func TestDiscoverActiveNotListed(t *testing.T) {
	for _, args := range [][]string{{"list", "--name"}, {"list", "--all", "--transient", "--name"}} {
		h := newFakeHost(t)
		h.labDomains(testBuild)
		delete(h.domains, "dravoip-lab-ua-1")
		h.out[virshKey(args...)] = "dravoip-lab-ua-1\n\n"
		f, err := discoverDomainsOf(t, h)
		if err != nil {
			t.Fatal(err)
		}
		if len(f.Unknown) != 1 || !strings.Contains(f.Unknown[0], "dravoip-lab-ua-1") {
			t.Errorf("%q lists ua-1: unknown %q", args, f.Unknown)
		}
	}
}

func TestDiscoverRefusesPrefixWithForeignUUID(t *testing.T) {
	h := newFakeHost(t)
	h.labDomains(testBuild)
	h.domains["dravoip-lab-cp"].uuid = "11111111-2222-3333-4444-555555555555"
	_, err := discoverDomainsOf(t, h)
	if err == nil {
		t.Fatal("a lab name with another UUID was taken")
	}
	for _, s := range []string{"dravoip-lab-cp", "11111111-2222-3333-4444-555555555555", "d53e25a8-fc83-5525-bf5a-1a69f1c9fc22"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q does not name %s", err, s)
		}
	}
}

func TestDiscoverRefusesUnknownLabName(t *testing.T) {
	h := newFakeHost(t)
	h.labDomains(testBuild)
	h.domains["dravoip-lab-worker-c"] = &fakeDomain{uuid: "11111111-2222-3333-4444-555555555555", state: "running", persistent: true}
	if _, err := discoverDomainsOf(t, h); err == nil || !strings.Contains(err.Error(), "dravoip-lab-worker-c") {
		t.Errorf("worker-c, which is no lab VM, gave %v", err)
	}
}

func TestDiscoverIgnoresOtherTools(t *testing.T) {
	h := newFakeHost(t)
	h.labDomains(testBuild)
	others := []string{"dravoip-spike-vm1", "dravoip-other-vm2", "default"}
	for _, n := range others {
		h.domains[n] = &fakeDomain{uuid: "11111111-2222-3333-4444-555555555555", state: "shut off", persistent: true}
	}
	f, err := discoverDomainsOf(t, h)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Domains {
		if slices.Contains(others, d.Name) {
			t.Errorf("found %s", d.Name)
		}
	}
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changing calls %q", c)
	}
	for _, c := range h.calls {
		if slices.Contains(others, c[len(c)-1]) {
			t.Errorf("queried %q", c)
		}
	}
}

func TestDiscoverRefusesForeignBuild(t *testing.T) {
	h := newFakeHost(t)
	h.labDomains(testBuild)
	h.domains["dravoip-lab-cp"].xml = domainXML("cp", "", "")
	h.domains["dravoip-lab-worker-a"].xml = strings.Replace(domainXML("worker-a", testBuild, ""), lab.MetadataNS, "https://example.com/lab", 1)
	h.domains["dravoip-lab-worker-b"].xml = domainXML("worker-b", otherBuild, "")
	f, err := discoverDomainsOf(t, h)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Domains {
		switch d.Name {
		case "dravoip-lab-cp", "dravoip-lab-worker-a":
			if d.MetaErr == "" || d.Meta != (lab.LabMeta{}) {
				t.Errorf("%s: meta %+v, error %q; want only an error", d.Name, d.Meta, d.MetaErr)
			}
		case "dravoip-lab-worker-b":
			if d.Meta.Build != otherBuild || d.MetaErr != "" {
				t.Errorf("%s: meta %+v, error %q; want build %s", d.Name, d.Meta, d.MetaErr, otherBuild)
			}
		default:
			if d.Meta != (lab.LabMeta{VM: strings.TrimPrefix(d.Name, lab.DomainPrefix), Build: testBuild, Commit: testCommit}) {
				t.Errorf("%s: meta %+v", d.Name, d.Meta)
			}
		}
	}
}

func TestDiscoverQueryFailureIsUnknown(t *testing.T) {
	for _, args := range [][]string{{"list", "--all", "--name"}, {"list", "--name"}, {"list", "--all", "--transient", "--name"}} {
		h := newFakeHost(t)
		h.labDomains(testBuild)
		h.fail[virshKey(args...)] = &lab.ExitError{Code: 1, Stderr: "error: failed to connect to the hypervisor"}
		if f, err := discoverDomainsOf(t, h); err == nil {
			t.Errorf("virsh %q failed and gave %d domains", args, len(f.Domains))
		}
	}
	for name, setup := range map[string]func(h *fakeHost){
		"domuuid fails":  func(h *fakeHost) { h.fail[virshKey("domuuid", "dravoip-lab-cp")] = &lab.ExitError{Code: 1} },
		"domstate fails": func(h *fakeHost) { h.fail[virshKey("domstate", "dravoip-lab-cp")] = &lab.ExitError{Code: 1} },
		"dumpxml fails":  func(h *fakeHost) { h.fail[virshKey("dumpxml", "dravoip-lab-cp")] = &lab.ExitError{Code: 1} },
		"dumpxml cut short": func(h *fakeHost) {
			x := h.domains["dravoip-lab-cp"].xml
			h.domains["dravoip-lab-cp"].xml = x[:len(x)/2]
		},
		"domuuid not a UUID": func(h *fakeHost) { h.domains["dravoip-lab-cp"].uuid = "d53e25a8" },
	} {
		h := newFakeHost(t)
		h.labDomains(testBuild)
		setup(h)
		f, err := discoverDomainsOf(t, h)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if len(f.Unknown) != 1 || !strings.Contains(f.Unknown[0], "dravoip-lab-cp") {
			t.Errorf("%s: unknown %q", name, f.Unknown)
		}
		if len(f.Domains) != 4 || f.Domains[0].Name == "dravoip-lab-cp" {
			t.Errorf("%s: %d domains found, cp among them", name, len(f.Domains))
		}
	}
}

func TestDiscoverDomainWithMonitorLeftover(t *testing.T) {
	h := newFakeHost(t)
	h.labDomains(testBuild)
	h.domains["dravoip-lab-cp"].xml = strings.Replace(domainXML("cp", testBuild, ""), "</metadata>",
		`<mon:mon xmlns:mon="https://github.com/thc1006/dra-voip/monitor"><mon:run>r1</mon:run></mon:mon></metadata>`, 1)
	f, err := discoverDomainsOf(t, h)
	if err != nil {
		t.Fatal(err)
	}
	if d := f.Domains[0]; d.Meta.Build != testBuild || d.MetaErr != "" {
		t.Errorf("cp with a monitor mark: meta %+v, error %q", d.Meta, d.MetaErr)
	}
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func discoverOf(t *testing.T, h *fakeHost) (Found, error) {
	t.Helper()
	return Discover(t.Context(), h.env())
}

func TestDiscoverEmpty(t *testing.T) {
	h := newFakeHost(t)
	h.domains["other-vm"] = &fakeDomain{uuid: "11111111-2222-3333-4444-555555555555", state: "running", persistent: true}
	h.networks["default"] = &fakeNetwork{uuid: "22222222-3333-4444-5555-666666666666", bridge: "virbr0"}
	h.tables = []string{"table inet filter", "table ip libvirt_network"}
	f, err := discoverOf(t, h)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Domains)+len(f.Networks)+len(f.Files)+len(f.Unknown) != 0 || f.Table.Present {
		t.Errorf("found %+v", f)
	}
}

func TestDiscoverLab(t *testing.T) {
	h := newFakeHost(t)
	h.labDomains(testBuild)
	h.labNetworks(testBuild)
	h.networks["default"] = &fakeNetwork{uuid: "22222222-3333-4444-5555-666666666666", bridge: "virbr0"}
	h.labTable = labListing
	h.labFiles()
	f, err := discoverOf(t, h)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Domains) != 5 || len(f.Unknown) != 0 {
		t.Errorf("%d domains, unknown %q", len(f.Domains), f.Unknown)
	}
	want := []FoundNetwork{
		{Name: "dravoip-lab-mgmt", UUID: mgmtUUID, Bridge: "lab-mgmt", Active: true, Meta: lab.LabMeta{Build: testBuild, Commit: testCommit}},
		{Name: "dravoip-lab-media", UUID: mediaUUID, Bridge: "lab-media", Active: true, Meta: lab.LabMeta{Build: testBuild, Commit: testCommit}},
	}
	if len(f.Networks) != len(want) || !slices.Contains(f.Networks, want[0]) || !slices.Contains(f.Networks, want[1]) {
		t.Errorf("networks %+v, want %+v", f.Networks, want)
	}
	if !f.Table.Present || f.Table.StatelessSHA256 != sha256Hex(labListing) {
		t.Errorf("table %+v", f.Table)
	}
	files := map[string]FoundFile{}
	for _, ff := range f.Files {
		files[ff.Path] = ff
	}
	if len(f.Files) != 19 {
		t.Errorf("%d files, want 19", len(f.Files))
	}
	for p, want := range map[string]FoundFile{
		lab.ImageDir: {Mode: fs.ModeDir | 0o711},
		lab.ImageDir + "/boot/vmlinuz-" + bootVersion: {Mode: 0o644},
		lab.DiskPath("ua-2"):                          {Mode: 0o600, UID: 64055, GID: 992},
		lab.SerialPath("cp"):                          {Mode: 0o600},
	} {
		if want.Path = p; files[p] != want {
			t.Errorf("%s: %+v, want %+v", p, files[p], want)
		}
	}
}

func TestDiscoverRefusesForeignNetworkBridge(t *testing.T) {
	h := newFakeHost(t)
	h.labNetworks(testBuild)
	h.networks["dravoip-lab-mgmt"].bridge = "virbr9"
	if _, err := discoverOf(t, h); err == nil || !strings.Contains(err.Error(), "virbr9") {
		t.Errorf("lab-mgmt on virbr9 gave %v", err)
	}
	h = newFakeHost(t)
	h.networks["dravoip-lab-x"] = &fakeNetwork{uuid: mgmtUUID, bridge: "lab-x"}
	if _, err := discoverOf(t, h); err == nil {
		t.Error("dravoip-lab-x, which is no lab network, was taken")
	}
}

func TestDiscoverReportsEveryRefusal(t *testing.T) {
	h := newFakeHost(t)
	h.labDomains(testBuild)
	h.labNetworks(testBuild)
	h.labFiles()
	h.domains["dravoip-lab-cp"].uuid = "11111111-2222-3333-4444-555555555555"
	h.networks["dravoip-lab-mgmt"].bridge = "virbr9"
	h.files[lab.ImageDir+"/notes.txt"] = fakeFile{mode: 0o644}
	_, err := discoverOf(t, h)
	for _, s := range []string{"dravoip-lab-cp", "virbr9", "notes.txt"} {
		if err == nil || !strings.Contains(err.Error(), s) {
			t.Errorf("error %v does not name %s", err, s)
		}
	}
}

func TestDiscoverForeignNetworkBuild(t *testing.T) {
	h := newFakeHost(t)
	h.labNetworks(otherBuild)
	h.networks["dravoip-lab-media"].build = ""
	h.networks["spike-net"] = &fakeNetwork{uuid: "22222222-3333-4444-5555-666666666666", bridge: "lab-mgmt"}
	f, err := discoverOf(t, h)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]FoundNetwork{}
	for _, n := range f.Networks {
		got[n.Name] = n
	}
	if n := got["dravoip-lab-mgmt"]; n.Meta.Build != otherBuild || n.MetaErr != "" {
		t.Errorf("mgmt %+v", n)
	}
	if n := got["dravoip-lab-media"]; n.MetaErr == "" {
		t.Errorf("media without metadata %+v", n)
	}
	if n := got["spike-net"]; n.Bridge != "lab-mgmt" || n.MetaErr == "" {
		t.Errorf("spike-net on lab-mgmt %+v", n)
	}
}

func TestDiscoverNetworkUnknown(t *testing.T) {
	for name, setup := range map[string]func(h *fakeHost){
		"UUID not a UUID":   func(h *fakeHost) { h.networks[lab.MgmtNetwork].uuid = "6a1f0c52" },
		"net-dumpxml fails": func(h *fakeHost) { h.fail[virshKey("net-dumpxml", lab.MgmtNetwork)] = &lab.ExitError{Code: 1} },
	} {
		h := newFakeHost(t)
		h.labNetworks(testBuild)
		setup(h)
		f, err := discoverOf(t, h)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if len(f.Networks) != 1 || len(f.Unknown) != 1 || !strings.Contains(f.Unknown[0], lab.MgmtNetwork) {
			t.Errorf("%s: networks %+v, unknown %q", name, f.Networks, f.Unknown)
		}
	}
}

func TestDiscoverTableUnknown(t *testing.T) {
	for name, setup := range map[string]func(h *fakeHost){
		"list fails": func(h *fakeHost) {
			h.fail[sudoKey("nft", "list", "tables")] = &lab.ExitError{Code: 1, Stderr: "netlink: Error"}
		},
		"sudo refused": func(h *fakeHost) {
			h.fail[sudoKey("nft", "list", "tables")] = &lab.ExitError{Code: 1, Stderr: "sudo: a password is required"}
		},
		"other format": func(h *fakeHost) { h.out[sudoKey("nft", "list", "tables")] = "table bridge\n" },
		"listing fails": func(h *fakeHost) {
			h.labTable = labListing
			h.fail[sudoKey("nft", "-s", "list", "table", "bridge", "dravoip_lab")] = &lab.ExitError{Code: 1}
		},
	} {
		h := newFakeHost(t)
		h.tables = []string{"table inet filter"}
		setup(h)
		f, err := discoverOf(t, h)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if f.Table.Present || len(f.Unknown) != 1 {
			t.Errorf("%s: table %+v, unknown %q", name, f.Table, f.Unknown)
		}
	}
}

func TestDiscoverFiles(t *testing.T) {
	for name, c := range map[string]struct {
		setup   func(h *fakeHost)
		files   int
		unknown bool
		refused bool
	}{
		"empty directory": {setup: func(h *fakeHost) { h.files[lab.ImageDir] = fakeFile{mode: fs.ModeDir | 0o711} }, files: 1},
		"only .keep": {setup: func(h *fakeHost) {
			h.files[lab.ImageDir] = fakeFile{mode: fs.ModeDir | 0o711}
			h.files[lab.ImageDir+"/.keep"] = fakeFile{mode: 0o644}
		}, refused: true},
		"directory EACCES": {setup: func(h *fakeHost) { h.lstatErr[lab.ImageDir] = syscall.EACCES }, unknown: true},
		"file EACCES": {setup: func(h *fakeHost) {
			h.labFiles()
			h.lstatErr[lab.DiskPath("cp")] = syscall.EACCES
		}, files: 18, unknown: true},
		"ls fails": {setup: func(h *fakeHost) {
			h.labFiles()
			h.fail[sudoKey("ls", "-1A", "--", lab.ImageDir)] = &lab.ExitError{Code: 1, Stderr: "sudo: a password is required"}
		}, files: 1, unknown: true},
		"disk is a symlink": {setup: func(h *fakeHost) {
			h.labFiles()
			h.files[lab.DiskPath("cp")] = fakeFile{mode: fs.ModeSymlink | 0o777}
		}, refused: true},
		"disk is a directory": {setup: func(h *fakeHost) {
			h.labFiles()
			h.files[lab.DiskPath("cp")] = fakeFile{mode: fs.ModeDir | 0o700}
		}, refused: true},
		"image directory is a symlink": {setup: func(h *fakeHost) {
			h.files[lab.ImageDir] = fakeFile{mode: fs.ModeSymlink | 0o777}
		}, refused: true},
	} {
		h := newFakeHost(t)
		c.setup(h)
		f, err := discoverOf(t, h)
		if (err != nil) != c.refused {
			t.Errorf("%s: error %v", name, err)
		}
		if c.refused {
			continue
		}
		if len(f.Files) != c.files || (len(f.Unknown) != 0) != c.unknown {
			t.Errorf("%s: %d files, unknown %q", name, len(f.Files), f.Unknown)
		}
	}
}

func TestDiscoverRefusesStrayFile(t *testing.T) {
	for _, p := range []string{"notes.txt", "worker-c.qcow2", "boot/vmlinuz-a b", "boot/vmlinuz-", "boot/grub.cfg", "cp-serial.log.10", "cp-serial.log.a", "cp.qcow2.bak"} {
		h := newFakeHost(t)
		h.labFiles()
		h.files[lab.ImageDir+"/"+p] = fakeFile{mode: 0o600}
		if _, err := discoverOf(t, h); err == nil || !strings.Contains(err.Error(), p) {
			t.Errorf("%s: %v", p, err)
		}
	}
	h := newFakeHost(t)
	h.labFiles()
	for _, p := range []string{"cp-serial.log.0", "ua-2-serial.log.9"} {
		h.files[lab.ImageDir+"/"+p] = fakeFile{mode: 0o600}
	}
	if f, err := discoverOf(t, h); err != nil || len(f.Files) != 21 {
		t.Errorf("rotated serial logs: %d files, %v", len(f.Files), err)
	}
}

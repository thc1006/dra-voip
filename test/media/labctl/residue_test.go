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
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	labfiles "github.com/thc1006/dra-voip/hack/lab"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// cleanHost is a fake host after lab teardown: libvirt's two tables are
// empty, as no network is active, and another firewall table is there.
func cleanHost(t *testing.T) *fakeHost {
	t.Helper()
	h := newFakeHost(t)
	tmpl, err := labfiles.EmptyLibvirtTable()
	if err != nil {
		t.Fatal(err)
	}
	h.tables = []string{"table inet someone_else", "table ip libvirt_network", "table ip6 libvirt_network"}
	h.libvirt = map[string]string{"ip": emptyLibvirt(string(tmpl), "ip"), "ip6": emptyLibvirt(string(tmpl), "ip6")}
	h.iptables = "*filter\n:INPUT ACCEPT [0:0]\nCOMMIT\n"
	return h
}

// emptyLibvirt is the empty template for family fam, as nft lists it.
func emptyLibvirt(tmpl, fam string) string {
	for strings.HasPrefix(tmpl, "#") {
		_, tmpl, _ = strings.Cut(tmpl, "\n")
	}
	return strings.Replace(tmpl, "table ip ", "table "+fam+" ", 1)
}

func TestGatherResidueInputs(t *testing.T) {
	h := cleanHost(t)
	h.networks["default"] = &fakeNetwork{uuid: "22222222-3333-4444-5555-666666666666", bridge: "virbr0", active: true}
	e := h.env()
	base := Baseline{BuildID: testBuild, Tables: []string{"table inet someone_else"}}
	in, err := gatherNFT(t.Context(), e, base)
	if err != nil {
		t.Fatal(err)
	}
	tmpl, _ := labfiles.EmptyLibvirtTable()
	names := []string{"lab-mgmt", "lab-media", "lg-cp", "lm-cp", "lg-worker-a", "lm-worker-a", "lg-worker-b", "lm-worker-b", "lg-ua-1", "lm-ua-1", "lg-ua-2", "lm-ua-2"}
	switch {
	case !slices.Contains(in.Tables, "table inet someone_else"):
		t.Errorf("tables %q", in.Tables)
	case !slices.Equal(in.BaselineTables, base.Tables):
		t.Errorf("baseline tables %q", in.BaselineTables)
	case !slices.Equal(in.ActiveNetworks, []string{"default"}):
		t.Errorf("active networks %q", in.ActiveNetworks)
	case string(in.LibvirtTables["ip"]) != h.libvirt["ip"] || string(in.LibvirtTables["ip6"]) != h.libvirt["ip6"]:
		t.Errorf("libvirt tables %q", in.LibvirtTables)
	case in.Template != string(tmpl):
		t.Errorf("template %q", in.Template)
	case !slices.Equal(in.LabNames, names):
		t.Errorf("lab names %q, want %q", in.LabNames, names)
	case !slices.Equal(in.LabCIDRs, []netip.Prefix{netip.MustParsePrefix("10.77.0.0/24"), netip.MustParsePrefix("10.78.0.0/24")}):
		t.Errorf("lab CIDRs %v", in.LabCIDRs)
	case in.IPTablesSave != h.iptables || in.IP6TablesSave != h.iptables:
		t.Errorf("iptables-save %q %q", in.IPTablesSave, in.IP6TablesSave)
	}

	delete(h.libvirt, "ip6")
	h.tables = h.tables[:2]
	if in, err = gatherNFT(t.Context(), e, base); err != nil || in.LibvirtTables["ip6"] != nil {
		t.Errorf("without ip6 libvirt_network: %q %v", in.LibvirtTables["ip6"], err)
	}
	for _, k := range []string{sudoKey("nft", "list", "tables"), sudoKey("iptables-save"), virshKey("net-list", "--name")} {
		h := cleanHost(t)
		h.fail[k] = &lab.ExitError{Code: 1}
		if _, err := GatherResidue(t.Context(), h.env(), base); err == nil {
			t.Errorf("%s failed, and the residue was gathered", k)
		}
	}
}

func TestGatherResidueViolations(t *testing.T) {
	h := cleanHost(t)
	r, err := GatherResidue(t.Context(), h.env(), Baseline{BuildID: testBuild, Tables: []string{"table inet someone_else"}})
	if err != nil || len(r.Violations) != 0 {
		t.Fatalf("clean host: %q %v", r.Violations, err)
	}
	h.labTable = labListing
	r, err = GatherResidue(t.Context(), h.env(), Baseline{BuildID: testBuild})
	if err != nil || !slices.ContainsFunc(r.Violations, func(v string) bool { return strings.Contains(v, "dravoip_lab") }) {
		t.Errorf("lab table left: %q %v", r.Violations, err)
	}
}

func TestGatherResidueNoBuild(t *testing.T) {
	h := cleanHost(t)
	e := h.env()
	base, err := loadBaseline(e.StateDir, nil)
	if err != nil || !base.NoBuild || base.BuildID != "" || base.Tables != nil {
		t.Fatalf("no build: %+v %v", base, err)
	}
	before, evBefore := tree(t, e.StateDir), tree(t, e.EvidenceDir)
	r, err := GatherResidue(t.Context(), e, base)
	if err != nil || len(r.Violations) != 0 || !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "no lab build") }) {
		t.Errorf("no build: violations %q, notes %q, %v", r.Violations, r.Notes, err)
	}
	if !maps.Equal(before, tree(t, e.StateDir)) || !maps.Equal(evBefore, tree(t, e.EvidenceDir)) {
		t.Error("a file was written without a build")
	}

	// A build claimed by ID without its baseline is filed under that ID.
	h.appArmor["libvirt-"+uuidOf("cp")] = profile("cp")
	base.BuildID = testBuild
	if _, err := GatherResidue(t.Context(), e, base); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(e.StateDir, "builds", testBuild, "residue-full.json"),
		filepath.Join(e.EvidenceDir, "lab-build", testBuild, "residue.json")} {
		if _, err := os.Stat(p); err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(firstAppArmorPath(e.StateDir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a profile was recorded late without a build: %v", err)
	}
}

// profile is the text of a lab VM's AppArmor profile in the fake host.
func profile(vm string) string { return "profile libvirt-" + uuidOf(vm) + " {\n}\n" }

func uuidOf(vm string) string {
	u, err := lab.VMUUID(vm)
	if err != nil {
		panic(err)
	}
	return u
}

func TestGatherEtcInputs(t *testing.T) {
	h := cleanHost(t)
	h.appArmor["TEMPLATE.qemu"] = "template\n"
	h.appArmor["libvirt-"+uuidOf("cp")] = profile("cp")
	h.qemu["other-vm.xml"] = "f <domain/>"
	h.qemu["networks"] = "d"
	h.qemu["networks/default.xml"] = "f <network/>"
	h.qemu["networks/autostart"] = "d"
	h.qemu["networks/autostart/default.xml"] = "l"
	h.profiles = "libvirtd (enforce)\n"
	first := map[string]string{uuidOf("cp"): sha256Hex(profile("cp")), "NOT-A-UUID": "x"}
	h.files[appArmorDir+"/libvirt-"+uuidOf("cp")] = fakeFile{mode: 0o600, uid: 64055, gid: 992}
	access := map[string]string{uuidOf("cp"): "-rw-r--r-- 0:0"}
	in, err := gatherEtc(t.Context(), h.env(), Baseline{FirstAppArmor: first, FirstAccess: access})
	if err != nil {
		t.Fatal(err)
	}
	var uuids []string
	for _, vm := range append(lab.G0b().Names(), "worker-c") {
		uuids = append(uuids, uuidOf(vm))
	}
	want := lab.EtcResidueInput{
		AppArmorFiles:  map[string]string{"TEMPLATE.qemu": sha256Hex("template\n"), "libvirt-" + uuidOf("cp"): sha256Hex(profile("cp"))},
		LabUUIDs:       uuids,
		FirstSHA:       first,
		AppArmorAccess: map[string]string{"TEMPLATE.qemu": "-rw-r--r-- 0:0", "libvirt-" + uuidOf("cp"): "-rw------- 64055:992"},
		FirstAccess:    access,
		LoadedProfiles: "libvirtd (enforce)\n",
		QemuFiles: map[string]string{"other-vm.xml": sha256Hex("<domain/>"), "networks/default.xml": sha256Hex("<network/>"),
			"networks/autostart/default.xml": "type l"},
		LabVMs: []string{"dravoip-lab-cp", "dravoip-lab-worker-a", "dravoip-lab-worker-b", "dravoip-lab-ua-1", "dravoip-lab-ua-2",
			"dravoip-lab-worker-c"},
		LabNetworks: []string{"dravoip-lab-mgmt", "dravoip-lab-media"},
	}
	if !reflect.DeepEqual(in, want) {
		t.Errorf("input\n%+v\nwant\n%+v", in, want)
	}
	for _, k := range []string{"ls -1A -- /etc/apparmor.d/libvirt", sudoKey("cat", "--", "/sys/kernel/security/apparmor/profiles"),
		sudoKey("sha256sum", "--", "/etc/libvirt/qemu/other-vm.xml")} {
		h.fail[k] = &lab.ExitError{Code: 1}
		if _, err := gatherEtc(t.Context(), h.env(), Baseline{}); err == nil {
			t.Errorf("%s failed, and /etc was read", k)
		}
		delete(h.fail, k)
	}
}

func TestResidueVirginAndPartial(t *testing.T) {
	for name, started := range map[string][]string{"virgin host": nil, "failed before any VM started": {}, "only cp started": {"cp"},
		"after D13's worker-c": {"cp", "worker-c"}} {
		h := cleanHost(t)
		e := h.env()
		first := map[string]string{}
		for _, vm := range started {
			h.appArmor["libvirt-"+uuidOf(vm)] = profile(vm)
			first[uuidOf(vm)] = sha256Hex(profile(vm))
		}
		base := Baseline{NoBuild: started == nil, FirstAppArmor: first}
		if started != nil {
			base.BuildID, base.Tables = testBuild, []string{"table inet someone_else"}
		}
		r, err := GatherResidue(t.Context(), e, base)
		if err != nil || len(r.Violations) != 0 {
			t.Errorf("%s: %q %v", name, r.Violations, err)
		}
	}
}

func TestFirstAppArmorRecorded(t *testing.T) {
	h := cleanHost(t)
	e := h.env()
	cp, ua := uuidOf("cp"), uuidOf("ua-1")
	h.appArmor["libvirt-"+cp] = profile("cp")
	h.appArmor["libvirt-"+ua] = profile("ua-1")
	if err := writeFirst(firstAppArmorPath(e.StateDir), map[string]string{cp: sha256Hex(profile("cp"))}); err != nil {
		t.Fatal(err)
	}
	base, err := loadBaseline(e.StateDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	base.NoBuild, base.BuildID = false, testBuild
	r, err := GatherResidue(t.Context(), e, base)
	if err != nil || len(r.Violations) != 0 {
		t.Fatalf("an unrecorded profile: %q %v", r.Violations, err)
	}
	if !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "recorded late") && strings.Contains(n, ua) }) {
		t.Errorf("notes %q", r.Notes)
	}
	first, err := readFirst(firstAppArmorPath(e.StateDir))
	if err != nil || first[ua] != sha256Hex(profile("ua-1")) || first[cp] != sha256Hex(profile("cp")) {
		t.Errorf("persistent record %v %v", first, err)
	}
	access, err := readFirst(firstAccessPath(e.StateDir))
	if err != nil || access[ua] != "-rw-r--r-- 0:0" || access[cp] != "-rw-r--r-- 0:0" {
		t.Errorf("persistent record %v %v", access, err)
	}
	// The next teardown holds the profile to it.
	h.files[appArmorDir+"/libvirt-"+ua] = fakeFile{mode: 0o666}
	if base, err = loadBaseline(e.StateDir, nil); err != nil {
		t.Fatal(err)
	}
	base.NoBuild, base.BuildID = false, testBuild
	if r, err = GatherResidue(t.Context(), e, base); err != nil || len(r.Violations) != 1 || !strings.Contains(r.Violations[0], "mode and owner -rw-rw-rw- 0:0") {
		t.Errorf("a loosened mode: %q %v", r.Violations, err)
	}
	if access, err = readFirst(firstAccessPath(e.StateDir)); err != nil || access[ua] != "-rw-r--r-- 0:0" {
		t.Errorf("the record changed to %v %v", access, err)
	}
	delete(h.files, appArmorDir+"/libvirt-"+ua)

	// A recorded profile that is gone stays a violation, and so does a
	// record of no lab UUID, which is kept as it is.
	delete(h.appArmor, "libvirt-"+cp)
	first["NOT-A-UUID"] = "x"
	if err := writeFirst(firstAppArmorPath(e.StateDir), first); err != nil {
		t.Fatal(err)
	}
	if base.FirstAppArmor, err = readFirst(firstAppArmorPath(e.StateDir)); err != nil {
		t.Fatal(err)
	}
	if r, err = GatherResidue(t.Context(), e, base); err != nil || len(r.Violations) != 2 {
		t.Errorf("violations %q %v, want a missing profile and a bad record", r.Violations, err)
	}
	if after, _ := readFirst(firstAppArmorPath(e.StateDir)); !maps.Equal(after, first) {
		t.Errorf("the record changed to %v", after)
	}

	// Without a build nothing is recorded late; the note stays.
	h = cleanHost(t)
	e = h.env()
	h.appArmor["libvirt-"+ua] = profile("ua-1")
	if r, err = GatherResidue(t.Context(), e, Baseline{NoBuild: true, BuildID: testBuild, FirstAppArmor: map[string]string{}}); err != nil || len(r.Violations) != 0 {
		t.Fatalf("no build: %q %v", r.Violations, err)
	}
	if _, err := os.Stat(firstAppArmorPath(e.StateDir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a record was written without a build: %v", err)
	}
}

func TestResidueNeverWritesEtc(t *testing.T) {
	h := cleanHost(t)
	h.appArmor["libvirt-"+uuidOf("cp")] = profile("cp")
	h.qemu["networks/default.xml"] = "f <network/>"
	if _, err := GatherResidue(t.Context(), h.env(), Baseline{BuildID: testBuild, FirstAppArmor: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range h.calls {
		k := strings.Join(c, " ")
		if strings.Contains(k, "/etc") && !slices.ContainsFunc([]string{"ls -1A -- ", "sha256sum -- ", "find ", sudoKey("sha256sum -- ")}, func(p string) bool { return strings.HasPrefix(k, p) }) {
			t.Errorf("call %q touches /etc", k)
		}
	}
}

// TestResidueNotesLibvirtRunState checks the entries libvirt leaves in
// /run/libvirt/network after the lab networks are gone: noted for lab
// networks, never judged, and nothing for other networks.
func TestResidueNotesLibvirtRunState(t *testing.T) {
	h := cleanHost(t)
	h.runNetwork = []string{"default", "default.pid", "dravoip-lab-media", "dravoip-lab-mgmt", "dravoip-lab-mgmt.pid",
		"dravoip-lab-mgmt.xml", "dravoip-other-mgmt.pid", "dravoip-lab-mgmtx"}
	r, err := GatherResidue(t.Context(), h.env(), Baseline{NoBuild: true})
	if err != nil || len(r.Violations) != 0 {
		t.Fatalf("%q %v", r.Violations, err)
	}
	var got []string
	for _, n := range r.Notes {
		if strings.Contains(n, libvirtRunDir+"/") {
			got = append(got, strings.Fields(n)[0])
		}
	}
	want := []string{libvirtRunDir + "/dravoip-lab-media", libvirtRunDir + "/dravoip-lab-mgmt", libvirtRunDir + "/dravoip-lab-mgmt.pid",
		libvirtRunDir + "/dravoip-lab-mgmt.xml"}
	if !slices.Equal(got, want) {
		t.Errorf("noted %q, want %q", got, want)
	}
	h = cleanHost(t)
	h.fail["ls -1A -- "+libvirtRunDir] = &lab.ExitError{Code: 2, Stderr: "ls: cannot access"}
	r, err = GatherResidue(t.Context(), h.env(), Baseline{NoBuild: true})
	if err != nil || len(r.Violations) != 0 || !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "are not known") }) {
		t.Errorf("a failed listing: %q, notes %q, %v", r.Violations, r.Notes, err)
	}
}

func TestResidueSummary(t *testing.T) {
	for name, dirty := range map[string]bool{"clean": false, "dirty": true} {
		h := cleanHost(t)
		h.qemu["other-vm.xml"] = "f <domain/>"
		if dirty {
			h.labTable = labListing
			h.profiles = "libvirt-" + uuidOf("cp") + " (enforce)\n"
		}
		e := h.env()
		r, err := GatherResidue(t.Context(), e, Baseline{BuildID: testBuild, FirstAppArmor: map[string]string{}})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "someone_else") }) ||
			!slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "other-vm.xml") }) {
			t.Fatalf("%s: notes %q lack the other table or file", name, r.Notes)
		}
		full, err := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "residue-full.json"))
		if err != nil {
			t.Fatal(err)
		}
		pub, err := os.ReadFile(filepath.Join(e.EvidenceDir, "lab-build", testBuild, "residue.json"))
		if err != nil {
			t.Fatal(err)
		}
		_, s, err := summarize(testBuild, r)
		if err != nil {
			t.Fatal(err)
		}
		var onDisk lab.ResidueSummary
		if err := decodeStrict(pub, &onDisk); err != nil || !reflect.DeepEqual(onDisk, s) {
			t.Errorf("%s: residue.json %+v %v, want %+v", name, onDisk, err, s)
		}
		if s.FullSHA256 != sha256Hex(string(full)) || s.Notes != len(r.Notes) || s.BuildID != testBuild {
			t.Errorf("%s: summary %+v", name, s)
		}
		want := []string{}
		if dirty {
			want = []string{"lab-table-present", "apparmor-profile-loaded"}
		}
		if !slices.Equal(s.Violations, want) {
			t.Errorf("%s: violations %q, want %q", name, s.Violations, want)
		}
		for _, secret := range []string{"someone_else", "other-vm"} {
			if strings.Contains(string(pub), secret) || strings.Contains(fmt.Sprint(s), secret) {
				t.Errorf("%s: the summary names %s", name, secret)
			}
		}
	}
}

func TestResidueCodes(t *testing.T) {
	uuid := uuidOf("cp")
	var violations []string
	for _, r := range []lab.Residue{
		lab.CheckNFTResidue(lab.NFTResidueInput{
			Tables:        []string{"table bridge dravoip_lab", "table ip libvirt_network", "table ip6 libvirt_network", "table bridge"},
			LibvirtTables: map[string][]byte{"ip6": []byte("table ip6 libvirt_network {\n}\n")},
			LabNames:      []string{"lab-mgmt", "bad name"}, LabCIDRs: []netip.Prefix{netip.MustParsePrefix("10.78.0.0/24"), netip.MustParsePrefix("fd00::/64")},
			IPTablesSave: "-A FORWARD -i lab-mgmt -j ACCEPT\n", IP6TablesSave: "-A FORWARD -o lab-mgmt -j ACCEPT\n",
		}),
		lab.CheckNFTResidue(lab.NFTResidueInput{ActiveNetworks: []string{"default"}, LabNames: []string{"lab-mgmt"},
			LabCIDRs: []netip.Prefix{netip.MustParsePrefix("10.78.0.0/24")}, LibvirtTables: map[string][]byte{"ip": []byte("iifname lab-mgmt accept\n")}}),
		lab.CheckNFTResidue(lab.NFTResidueInput{}),
		lab.CheckEtcResidue(lab.EtcResidueInput{
			AppArmorFiles:  map[string]string{"libvirt-" + uuid: strings.Repeat("a", 64), "libvirt-" + uuid + ".files": "x"},
			LabUUIDs:       []string{uuid, uuidOf("ua-1"), uuidOf("ua-2"), "BAD"},
			FirstSHA:       map[string]string{uuid: strings.Repeat("b", 64), uuidOf("ua-1"): strings.Repeat("c", 64), uuidOf("ua-2"): "short", "other": strings.Repeat("d", 64)},
			AppArmorAccess: map[string]string{"libvirt-" + uuid: "-rw-rw-rw- 0:0"},
			FirstAccess:    map[string]string{uuid: "-rw-r--r-- 0:0"},
			LoadedProfiles: "libvirt-" + uuid + " (enforce)\n",
			QemuFiles:      map[string]string{"dravoip-lab-cp.xml": "x"},
			LabVMs:         []string{"dravoip-lab-cp", "bad name"}, LabNetworks: []string{"dravoip-lab-mgmt"},
		}),
		lab.CheckEtcResidue(lab.EtcResidueInput{}),
	} {
		violations = append(violations, r.Violations...)
	}
	got := map[string]bool{}
	for _, v := range violations {
		c := residueCode(v)
		if c == "unclassified" {
			t.Errorf("no code for %q", v)
		}
		got[c] = true
	}
	for _, c := range residueCodes {
		if !got[c.code] {
			t.Errorf("no violation gave %s", c.code)
		}
	}
	if c := residueCode("something new"); c != "unclassified" {
		t.Errorf("an unknown violation gave %s", c)
	}
}

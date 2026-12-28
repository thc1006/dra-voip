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

package lab

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// otherUUID belongs to a domain that is not the lab's.
const otherUUID = "00000000-0000-4000-8000-000000000001"

// etcAfter is a lab teardown after a build that started the first n lab
// VMs, which left only their profiles, recorded and unchanged.
func etcAfter(t *testing.T, n int) (EtcResidueInput, []string) {
	t.Helper()
	in := EtcResidueInput{
		AppArmorFiles: map[string]string{
			"TEMPLATE.qemu":                   strings.Repeat("0", 64),
			"libvirt-" + otherUUID:            strings.Repeat("e", 64),
			"libvirt-" + otherUUID + ".files": strings.Repeat("f", 64),
		},
		FirstSHA:       map[string]string{},
		AppArmorAccess: map[string]string{},
		FirstAccess:    map[string]string{},
		LoadedProfiles: "/usr/sbin/chronyd (enforce)\nlibvirt-" + otherUUID + " (enforce)\n",
		QemuFiles: map[string]string{
			"foo.xml":                        strings.Repeat("1", 64),
			"networks/default.xml":           strings.Repeat("2", 64),
			"networks/autostart/default.xml": strings.Repeat("2", 64),
		},
		LabNetworks: []string{MediaNetwork, MgmtNetwork},
	}
	for i, vm := range []string{"cp", "worker-a", "worker-b", "ua-1", "ua-2"} {
		in.LabVMs = append(in.LabVMs, DomainName(vm))
		u, err := VMUUID(vm)
		if err != nil {
			t.Fatal(err)
		}
		in.LabUUIDs = append(in.LabUUIDs, u)
		if i < n {
			sum := strings.Repeat(string(rune('a'+i)), 64)
			in.AppArmorFiles["libvirt-"+u] = sum
			in.FirstSHA[u] = sum
			in.AppArmorAccess["libvirt-"+u], in.FirstAccess[u] = "-rw-r--r-- 0:0", "-rw-r--r-- 0:0"
		}
	}
	return in, in.LabUUIDs
}

// cleanEtc is a lab teardown after a build that started every lab VM.
func cleanEtc(t *testing.T) (EtcResidueInput, []string) { t.Helper(); return etcAfter(t, 5) }

func hasNote(r Residue, s string) bool {
	return slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, s) })
}

func TestEtcClean(t *testing.T) {
	in, _ := cleanEtc(t)
	r := CheckEtcResidue(in)
	if len(r.Violations) != 0 {
		t.Errorf("violations %q; want none", r.Violations)
	}
	for _, f := range []string{"TEMPLATE.qemu " + strings.Repeat("0", 64), "libvirt-" + otherUUID + " ", "libvirt-" + otherUUID + ".files "} {
		if !hasNote(r, f) {
			t.Errorf("notes %q; want %q", r.Notes, f)
		}
	}
	if !hasNote(r, "/etc/libvirt/qemu/foo.xml "+strings.Repeat("1", 64)) || !hasNote(r, "networks/autostart/default.xml") {
		t.Errorf("notes %q; want the qemu files of others", r.Notes)
	}
	if hasNote(r, "libvirt-"+in.LabUUIDs[0]) {
		t.Errorf("notes %q; a lab profile is judged, not noted", r.Notes)
	}
}

func TestEtcPartialBuild(t *testing.T) {
	// A first build that stopped after starting n lab VMs left no profile
	// or record of the others; n = 0 is also a host that never had the lab.
	for n := range 6 {
		in, uuids := etcAfter(t, n)
		if r := CheckEtcResidue(in); len(r.Violations) != 0 || slices.ContainsFunc(uuids, func(u string) bool { return hasNote(r, u) }) {
			t.Errorf("%d VMs started: violations %q, notes %q; want none, and no note of the lab", n, r.Violations, r.Notes)
		}
	}
}

func TestEtcRecordedProfile(t *testing.T) {
	for _, tc := range []struct {
		want   string
		change func(EtcResidueInput, string)
	}{
		{"changed", func(in EtcResidueInput, u string) { in.AppArmorFiles["libvirt-"+u] = strings.Repeat("9", 64) }},
		{"changed", func(in EtcResidueInput, u string) { in.AppArmorFiles["libvirt-"+u] = "" }},
		{"changed: mode and owner -rw-rw-rw- 0:0, first -rw-r--r-- 0:0", func(in EtcResidueInput, u string) { in.AppArmorAccess["libvirt-"+u] = "-rw-rw-rw- 0:0" }},
		{"changed: mode and owner -rw-r--r-- 1000:0", func(in EtcResidueInput, u string) { in.AppArmorAccess["libvirt-"+u] = "-rw-r--r-- 1000:0" }},
		{"missing", func(in EtcResidueInput, u string) { delete(in.AppArmorFiles, "libvirt-"+u) }},
		{"64 lowercase hex", func(in EtcResidueInput, u string) { in.FirstSHA[u], in.AppArmorFiles["libvirt-"+u] = "", "" }},
		{"64 lowercase hex", func(in EtcResidueInput, u string) { in.FirstSHA[u] = strings.ToUpper(in.FirstSHA[u]) }},
		{"64 lowercase hex", func(in EtcResidueInput, u string) { in.FirstSHA[u] = in.FirstSHA[u][1:] }},
		{"64 lowercase hex", func(in EtcResidueInput, u string) { in.FirstSHA[u] += "b" }},
		{"64 lowercase hex", func(in EtcResidueInput, u string) { in.FirstSHA[u] = "g" + in.FirstSHA[u][1:] }},
	} {
		in, uuids := cleanEtc(t)
		tc.change(in, uuids[1])
		r := CheckEtcResidue(in)
		if len(r.Violations) != 1 || !strings.Contains(r.Violations[0], uuids[1]) || !strings.Contains(r.Violations[0], tc.want) {
			t.Errorf("violations %q; want one about %s, %s", r.Violations, uuids[1], tc.want)
		}
	}
}

func TestEtcProfileUnrecorded(t *testing.T) {
	// libvirt wrote the profile, but the build stopped before recording it.
	for _, sum := range []string{strings.Repeat("9", 64), ""} {
		in, uuids := etcAfter(t, 1)
		in.AppArmorFiles["libvirt-"+uuids[1]] = sum
		r := CheckEtcResidue(in)
		if len(r.Violations) != 0 || !hasNote(r, fmt.Sprintf("libvirt-%s has SHA-256 %q and no first SHA-256", uuids[1], sum)) {
			t.Errorf("%q: violations %q, notes %q; want only a note for the build record", sum, r.Violations, r.Notes)
		}
	}
}

func TestEtcAccessUnrecorded(t *testing.T) {
	// Builds before the record of modes and owners have only the SHA-256.
	in, uuids := cleanEtc(t)
	delete(in.FirstAccess, uuids[1])
	if r := CheckEtcResidue(in); len(r.Violations) != 0 {
		t.Errorf("violations %q, want none", r.Violations)
	}
}

func TestEtcRecordOfNoLabUUID(t *testing.T) {
	// A record under another key leaves its lab VM unrecorded, so its
	// removed profile would pass.
	_, uuids := cleanEtc(t)
	for _, k := range []string{strings.ToUpper(uuids[1]), uuids[1] + " ", otherUUID} {
		in, _ := cleanEtc(t)
		in.FirstSHA[k] = in.FirstSHA[uuids[1]]
		delete(in.FirstSHA, uuids[1])
		delete(in.AppArmorFiles, "libvirt-"+uuids[1])
		if r := CheckEtcResidue(in); len(r.Violations) != 1 || !strings.Contains(r.Violations[0], fmt.Sprintf("for %q, which is not a lab UUID", k)) {
			t.Errorf("%q: violations %q; want one about the record", k, r.Violations)
		}
	}
}

func TestEtcFilesLeft(t *testing.T) {
	// A lab VM's .files must be gone, whether its profile was recorded or not.
	for _, n := range []int{5, 2} {
		in, uuids := etcAfter(t, n)
		in.AppArmorFiles["libvirt-"+uuids[2]+".files"] = strings.Repeat("d", 64)
		if r := CheckEtcResidue(in); len(r.Violations) != 1 || !strings.Contains(r.Violations[0], uuids[2]+".files") || hasNote(r, uuids[2]+".files") {
			t.Errorf("%d VMs started: violations %q, notes %q; want one violation about %s.files and no note", n, r.Violations, r.Notes, uuids[2])
		}
	}
}

func TestEtcProfileLoaded(t *testing.T) {
	// Any loaded profile of a lab UUID counts, recorded or not: a child, a
	// copy or one in a namespace, in any mode or case.
	for _, form := range []string{"libvirt-%s (enforce)", "libvirt-%s-x (enforce)", "libvirt-%s//passt (enforce)",
		"libvirt-%s (complain)", "libvirt-%s (enforce)\r", "libvirt-%s.bak (enforce)", ":ns:libvirt-%s (enforce)",
		"  libvirt-%s (complain)", "LIBVIRT-%s (enforce)"} {
		for _, n := range []int{5, 2} {
			in, uuids := etcAfter(t, n)
			u := uuids[2]
			if strings.HasPrefix(form, "LIBVIRT") {
				u = strings.ToUpper(u)
			}
			in.LoadedProfiles += fmt.Sprintf(form, u) + "\n"
			if r := CheckEtcResidue(in); len(r.Violations) != 1 || !strings.Contains(r.Violations[0], "loaded") {
				t.Errorf("%q, %d VMs started: violations %q; want one about the loaded profile", form, n, r.Violations)
			}
		}
	}
}

func TestEtcNoLabUUIDs(t *testing.T) {
	in, _ := cleanEtc(t)
	in.LabUUIDs, in.FirstSHA = nil, nil
	if r := CheckEtcResidue(in); len(r.Violations) != 1 {
		t.Errorf("violations %q; want one", r.Violations)
	}
}

func TestEtcOtherLabFile(t *testing.T) {
	_, uuids := cleanEtc(t)
	for _, f := range []string{"libvirt-" + uuids[0] + ".files.dpkg-old", uuids[0]} {
		in, _ := cleanEtc(t)
		in.AppArmorFiles[f] = strings.Repeat("d", 64)
		r := CheckEtcResidue(in)
		if len(r.Violations) != 1 || !strings.Contains(r.Violations[0], f+" is left") || hasNote(r, f) {
			t.Errorf("%s: violations %q, notes %q; want only a violation", f, r.Violations, r.Notes)
		}
	}
}

func TestEtcBadLabUUIDs(t *testing.T) {
	_, uuids := cleanEtc(t)
	for _, u := range []string{"", "not-a-uuid", strings.ToUpper(uuids[0]), strings.ToUpper(uuids[0][:8]) + uuids[0][8:],
		uuids[0][:24] + strings.ToUpper(uuids[0][24:]), "x" + uuids[0], uuids[0] + "x"} {
		in, _ := cleanEtc(t)
		in.LabUUIDs = append(in.LabUUIDs, u)
		if r := CheckEtcResidue(in); len(r.Violations) != 1 || !strings.Contains(r.Violations[0], "is not a lowercase UUID") {
			t.Errorf("%q: violations %q; want one about the UUID", u, r.Violations)
		}
	}
}

func TestEtcQemuLeft(t *testing.T) {
	for _, f := range []string{"dravoip-lab-ua-1.xml", "autostart/dravoip-lab-cp.xml", "networks/dravoip-lab-mgmt.xml", "networks/autostart/dravoip-lab-media.xml",
		"dravoip-lab-ua-1.xml.new", "networks/dravoip-lab-media.xml.new", ".dravoip-lab-ua-1.xml.swp", "networks/autostart/.dravoip-lab-mgmt.xml.swp",
		"dravoip-lab-ua-1.xml-bak", "dravoip-lab-ua-1.xml_old", "dravoip-lab-ua-1.xml~", "dravoip-lab-ua-1.xml1", "networks/dravoip-lab-media.xml-bak", "dravoip-lab-ua-1.xml~.xml"} {
		in, _ := cleanEtc(t)
		in.QemuFiles[f] = strings.Repeat("3", 64)
		r := CheckEtcResidue(in)
		if len(r.Violations) != 1 || !strings.Contains(r.Violations[0], f) {
			t.Errorf("%s: violations %q; want one", f, r.Violations)
		}
		if hasNote(r, f) {
			t.Errorf("%s: notes %q; a lab file is judged, not noted", f, r.Notes)
		}
	}
	for _, f := range []string{"dravoip-lab-media.xml", "networks/dravoip-lab-ua-1.xml", "autostart/dravoip-lab-mgmt.xml", "dravoip-lab-ua-10.xml",
		"dravoip-lab-ua-1.xml2.xml", "dravoip-lab-ua-1.xml-old.xml", "x.dravoip-lab-ua-1.xml"} {
		in, _ := cleanEtc(t)
		in.QemuFiles[f] = strings.Repeat("3", 64)
		if r := CheckEtcResidue(in); len(r.Violations) != 0 {
			t.Errorf("%s: violations %q; want none", f, r.Violations)
		}
	}
}

func TestEtcFileOfAnInvalidUUID(t *testing.T) {
	// libvirt-<uuid>x holds a lab UUID; the invalid entry <uuid>x must
	// not make it pass as a profile.
	in, uuids := cleanEtc(t)
	in.LabUUIDs = append(in.LabUUIDs, uuids[0]+"x")
	in.AppArmorFiles["libvirt-"+uuids[0]+"x"] = strings.Repeat("d", 64)
	if r := CheckEtcResidue(in); len(r.Violations) != 2 {
		t.Errorf("violations %q; want the invalid UUID and the file left", r.Violations)
	}
}

func TestEtcNoLabNames(t *testing.T) {
	for name, change := range map[string]func(*EtcResidueInput){
		"no VMs":      func(in *EtcResidueInput) { in.LabVMs = nil },
		"no networks": func(in *EtcResidueInput) { in.LabNetworks = nil },
		"blank VM":    func(in *EtcResidueInput) { in.LabVMs = append(in.LabVMs, "") },
		"VM with a dot": func(in *EtcResidueInput) {
			in.LabVMs = append(in.LabVMs, "lab.cp")
			in.QemuFiles["lab.cp.xml"] = strings.Repeat("3", 64) // matched by no name
		},
		"blank network":  func(in *EtcResidueInput) { in.LabNetworks = append(in.LabNetworks, "") },
		"network with /": func(in *EtcResidueInput) { in.LabNetworks = append(in.LabNetworks, "lab/media") },
	} {
		in, _ := cleanEtc(t)
		change(&in)
		if r := CheckEtcResidue(in); len(r.Violations) != 1 {
			t.Errorf("%s: violations %q; want one", name, r.Violations)
		}
	}
}

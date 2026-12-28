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
	"maps"
	"regexp"
	"slices"
	"strings"
)

// EtcResidueInput is libvirt's state under /etc after lab teardown, once
// the lab's domains and networks are undefined.
type EtcResidueInput struct {
	// AppArmorFiles maps each file in /etc/apparmor.d/libvirt to its SHA-256.
	AppArmorFiles map[string]string
	// LabUUIDs are the lab VMs' fixed UUIDs, from VMUUID.
	LabUUIDs []string
	// FirstSHA maps a lab UUID to the first SHA-256 of its libvirt-<uuid>
	// profile, in 64 lowercase hex digits, from the build record; a lab VM
	// the build has not recorded has none.
	FirstSHA map[string]string
	// AppArmorAccess maps each file in /etc/apparmor.d/libvirt to its mode
	// and owner, and FirstAccess a lab UUID to the first of its profile,
	// both in one form.
	AppArmorAccess, FirstAccess map[string]string
	// LoadedProfiles is /sys/kernel/security/apparmor/profiles.
	LoadedProfiles string
	// QemuFiles maps each file and link under /etc/libvirt/qemu, by its
	// path relative to that directory, to its SHA-256.
	QemuFiles map[string]string
	// LabVMs and LabNetworks are the lab's libvirt domain and network names.
	LabVMs, LabNetworks []string
}

// labUUID is how VMUUID writes a UUID and libvirt names its files.
var labUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// CheckEtcResidue judges only files and loaded profiles whose
// names hold a lab UUID; other files are noted with their SHA-256.
// libvirt writes libvirt-<uuid> when a domain first starts and
// keeps it after the domain ends. It is not rewritten unless it is
// empty, so each profile the build recorded must be there unchanged,
// with its first mode and owner if the build recorded them. One there but
// not recorded is noted for the record, and none is asked for without a
// record. Any other file of a lab UUID, such as its
// .files, must be gone. Lab teardown deletes a lab UUID's .files only
// when no loaded profile holds that UUID; retiring a VM's profile is a
// manual step with a backup. The build record must hold only lab UUIDs,
// each with 64 lowercase hex digits.
func CheckEtcResidue(in EtcResidueInput) Residue {
	var r Residue
	bad := func(format string, a ...any) { r.Violations = append(r.Violations, fmt.Sprintf(format, a...)) }
	if len(in.LabUUIDs) == 0 {
		bad("no lab UUIDs given, so no AppArmor file can be judged")
	}
	var uuids []string
	for _, u := range in.LabUUIDs {
		if !labUUID.MatchString(u) {
			bad("lab UUID %q is not a lowercase UUID, so no file name can hold it", u)
			continue
		}
		uuids = append(uuids, u)
		p := "libvirt-" + u
		sum, ok := in.AppArmorFiles[p]
		switch first, rec := in.FirstSHA[u]; {
		case !rec && ok:
			r.Notes = append(r.Notes, fmt.Sprintf("/etc/apparmor.d/libvirt/%s has SHA-256 %q and no first SHA-256 in the build record, which is to take it up", p, sum))
		case !rec: // the VM may never have started
		case len(first) != 64 || strings.Trim(first, "0123456789abcdef") != "":
			bad("the build record's first SHA-256 for %s, %q, is not 64 lowercase hex digits", u, first)
		case !ok:
			bad("%s is missing, though the build record has its first SHA-256", p)
		case sum != first:
			bad("%s changed: SHA-256 %s, first %s", p, sum, first)
		}
		if first, rec := in.FirstAccess[u]; rec && ok && in.AppArmorAccess[p] != first {
			bad("%s changed: mode and owner %s, first %s", p, in.AppArmorAccess[p], first)
		}
	}
	// A record under any other key would leave its lab VM unrecorded.
	for _, k := range slices.Sorted(maps.Keys(in.FirstSHA)) {
		if !slices.Contains(uuids, k) {
			bad("the build record has a first SHA-256 for %q, which is not a lab UUID", k)
		}
	}
	// A lab UUID written in upper case counts too.
	holdsLab := func(s string) bool {
		return slices.ContainsFunc(uuids, func(u string) bool { return strings.Contains(strings.ToLower(s), u) })
	}
	// Any loaded profile of a lab UUID counts, whether a child, a copy or
	// in a namespace.
	for l := range strings.SplitSeq(in.LoadedProfiles, "\n") {
		if holdsLab(l) {
			bad("AppArmor profile %s is still loaded", strings.TrimSpace(l))
		}
	}
	for _, f := range slices.Sorted(maps.Keys(in.AppArmorFiles)) {
		u, isProfile := strings.CutPrefix(f, "libvirt-")
		switch {
		case !holdsLab(f):
			r.Notes = append(r.Notes, fmt.Sprintf("/etc/apparmor.d/libvirt/%s %s", f, in.AppArmorFiles[f]))
		case !isProfile || !slices.Contains(uuids, u):
			bad("%s is left", f)
		}
	}
	// Undefining a domain or network removes its definition; autostart
	// links would be removed with it, though the lab sets none.
	if len(in.LabVMs) == 0 || len(in.LabNetworks) == 0 {
		bad("no lab domain or network names given, so no qemu file can be judged")
	}
	// Copies such as <name>.xml.new, <name>.xml-bak and editor files such as
	// .<name>.xml.swp count too. Only a file that continues the name and
	// ends in .xml, such as <name>.xml2.xml, can be another domain's
	// definition: libvirt reads nothing else.
	var prefixes []string
	for _, kind := range []struct {
		dir   string
		names []string
	}{{"", in.LabVMs}, {"networks/", in.LabNetworks}} {
		for _, n := range kind.names {
			if !labName.MatchString(n) {
				bad("lab domain or network name %q is not letters, digits, _ and -", n)
				continue
			}
			for _, d := range []string{kind.dir, kind.dir + "autostart/"} {
				prefixes = append(prefixes, d+n+".xml", d+"."+n+".xml")
			}
		}
	}
	for _, f := range slices.Sorted(maps.Keys(in.QemuFiles)) {
		if slices.ContainsFunc(prefixes, func(p string) bool {
			rest, ok := strings.CutPrefix(f, p)
			return ok && (rest == "" || !labName.MatchString(rest[:1]) || !strings.HasSuffix(f, ".xml"))
		}) {
			bad("/etc/libvirt/qemu/%s is left", f)
		} else {
			r.Notes = append(r.Notes, fmt.Sprintf("/etc/libvirt/qemu/%s %s", f, in.QemuFiles[f]))
		}
	}
	return r
}

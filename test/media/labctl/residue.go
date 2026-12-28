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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	labfiles "github.com/thc1006/dra-voip/hack/lab"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// Baseline is what the residue check compares the host with. Tables,
// AppArmor and Qemu are from before the build; FirstAppArmor, the first
// SHA-256 of each lab VM's profile, outlives builds. NoBuild means there
// is no build to compare with; BuildID may still name one that teardown
// adopted, which the results are filed under.
type Baseline struct {
	NoBuild        bool
	BuildID        string
	Tables         []string
	AppArmor, Qemu map[string]string
	FirstAppArmor  map[string]string
	FirstAccess    map[string]string
}

// GatherResidue reads what lab teardown may have left on the host and
// judges it with lab.CheckNFTResidue and lab.CheckEtcResidue. Only lab
// names and UUIDs count; other tables and files are noted. A failed query
// is an error, not a clean host. With a build ID, the full residue goes to
// the build's directory and only its summary to the evidence directory.
func GatherResidue(ctx context.Context, e Env, base Baseline) (lab.Residue, error) {
	in, err := gatherNFT(ctx, e, base)
	if err != nil {
		return lab.Residue{}, fmt.Errorf("residue: %w", err)
	}
	r := lab.CheckNFTResidue(in)
	etc, err := gatherEtc(ctx, e, base)
	if err != nil {
		return lab.Residue{}, fmt.Errorf("residue: %w", err)
	}
	er := lab.CheckEtcResidue(etc)
	r.Violations = append(r.Violations, er.Violations...)
	r.Notes = append(r.Notes, er.Notes...)
	r.Notes = append(r.Notes, runNotes(ctx, e)...)
	if base.NoBuild {
		r.Notes = append(r.Notes, "no lab build to compare with, so only lab names were judged")
	} else {
		r.Notes = append(r.Notes, sinceBaseline(appArmorDir, base.AppArmor, etc.AppArmorFiles)...)
		r.Notes = append(r.Notes, sinceBaseline(qemuDir, base.Qemu, etc.QemuFiles)...)
	}
	// Profiles libvirt made before up could record them are recorded
	// now, so the next check holds them to what they are; without a
	// build, the note above is all.
	for _, l := range []struct {
		path, what  string
		first, late map[string]string
	}{
		{firstAppArmorPath(e.StateDir), "SHA-256", base.FirstAppArmor, lateProfiles(etc)},
		{firstAccessPath(e.StateDir), "mode and owner", base.FirstAccess, lateAccess(etc)},
	} {
		if len(l.late) == 0 || base.NoBuild {
			continue
		}
		first := map[string]string{}
		maps.Copy(first, l.first)
		maps.Copy(first, l.late)
		if err := writeFirst(l.path, first); err != nil {
			return lab.Residue{}, err
		}
		for _, u := range slices.Sorted(maps.Keys(l.late)) {
			r.Notes = append(r.Notes, fmt.Sprintf("libvirt-%s recorded late with %s %s", u, l.what, l.late[u]))
		}
	}
	if base.BuildID != "" {
		if _, err := writeResidue(e, base.BuildID, r); err != nil {
			return lab.Residue{}, err
		}
	}
	return r, nil
}

// sinceBaseline notes how the files of dir changed since before the
// build; only the residue check above judges them.
func sinceBaseline(dir string, before, now map[string]string) []string {
	var notes []string
	for _, f := range slices.Sorted(maps.Keys(now)) {
		if b, ok := before[f]; !ok {
			notes = append(notes, fmt.Sprintf("%s/%s was not there before the build", dir, f))
		} else if b != now[f] {
			notes = append(notes, fmt.Sprintf("%s/%s changed since before the build", dir, f))
		}
	}
	for _, f := range slices.Sorted(maps.Keys(before)) {
		if _, ok := now[f]; !ok {
			notes = append(notes, fmt.Sprintf("%s/%s was there before the build and is gone", dir, f))
		}
	}
	return notes
}

func gatherNFT(ctx context.Context, e Env, base Baseline) (lab.NFTResidueInput, error) {
	out, err := e.sudo(ctx, "nft", "list", "tables")
	if err != nil {
		return lab.NFTResidueInput{}, err
	}
	in := lab.NFTResidueInput{Tables: strings.Split(string(out), "\n"), BaselineTables: base.Tables,
		LibvirtTables: map[string][]byte{}, LabCIDRs: []netip.Prefix{e.Lab.MediaPrefix, e.Lab.MgmtPrefix}}
	for _, fam := range []string{"ip", "ip6"} {
		if !slices.Contains(in.Tables, "table "+fam+" libvirt_network") {
			continue
		}
		if in.LibvirtTables[fam], err = e.sudo(ctx, "nft", "-s", "list", "table", fam, "libvirt_network"); err != nil {
			return lab.NFTResidueInput{}, err
		}
	}
	if in.ActiveNetworks, err = e.virshList(ctx, "net-list", "--name"); err != nil {
		return lab.NFTResidueInput{}, err
	}
	for _, save := range []struct {
		cmd string
		dst *string
	}{{"iptables-save", &in.IPTablesSave}, {"ip6tables-save", &in.IP6TablesSave}} {
		out, err := e.sudo(ctx, save.cmd)
		if err != nil {
			return lab.NFTResidueInput{}, err
		}
		*save.dst = string(out)
	}
	tmpl, err := labfiles.EmptyLibvirtTable()
	if err != nil {
		return lab.NFTResidueInput{}, err
	}
	in.Template = string(tmpl)
	in.LabNames = []string{lab.MgmtBridge, lab.MediaBridge}
	for _, vm := range e.Lab.Names() {
		in.LabNames = append(in.LabNames, lab.MgmtTap(vm), lab.MediaTap(vm))
	}
	return in, nil
}

// loadBaseline reads the baseline of build a from its host directory, or
// of no build when a is nil, and the first profile hashes.
func loadBaseline(stateDir string, a *Attempt) (Baseline, error) {
	first, err := readFirst(firstAppArmorPath(stateDir))
	if err != nil {
		return Baseline{}, err
	}
	access, err := readFirst(firstAccessPath(stateDir))
	if err != nil {
		return Baseline{}, err
	}
	b := Baseline{NoBuild: a == nil, FirstAppArmor: first, FirstAccess: access}
	if a == nil {
		return b, nil
	}
	b.BuildID = a.StateFile.BuildID
	host := filepath.Join(a.dir(), "host")
	out, err := os.ReadFile(filepath.Join(host, "tables-before-prereq.txt"))
	if err == nil {
		b.Tables, err = tableLines(out)
	}
	var etc etcBaseline
	if err == nil {
		err = readJSON(filepath.Join(host, "etc-baseline.json"), &etc)
	}
	if err != nil {
		return Baseline{}, unknown("baseline of lab build %s: %v", b.BuildID, err)
	}
	b.AppArmor, b.Qemu = etc.AppArmor, etc.Qemu
	return b, nil
}

// firstAppArmorPath is where the first SHA-256 of each lab VM's AppArmor
// profile is kept across builds, by lab UUID.
func firstAppArmorPath(stateDir string) string {
	return filepath.Join(stateDir, "persistent", "apparmor-first-sha256.json")
}

// firstAccessPath is where the first mode and owner of each lab VM's
// AppArmor profile is kept, as accessOf writes it.
func firstAccessPath(stateDir string) string {
	return filepath.Join(stateDir, "persistent", "apparmor-first-access.json")
}

// accessOf is the mode and owner of f, such as "-rw-r--r-- 0:0".
func accessOf(f FoundFile) string { return fmt.Sprintf("%v %d:%d", f.Mode, f.UID, f.GID) }

// readFirst reads one of the two records above; none is an empty map.
func readFirst(path string) (map[string]string, error) {
	m := map[string]string{}
	err := readJSON(path, &m)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, unknown("%v", err)
	}
	return m, nil
}

const (
	appArmorDir = "/etc/apparmor.d/libvirt"
	qemuDir     = "/etc/libvirt/qemu"
)

// sha256Of returns the hash sha256sum printed for one file.
func sha256Of(out []byte) (string, error) {
	sum, _, _ := strings.Cut(string(out), " ")
	if len(sum) != 64 || strings.Trim(sum, "0123456789abcdef") != "" {
		return "", fmt.Errorf("sha256sum printed %q", out)
	}
	return sum, nil
}

// gatherEtc reads libvirt's files under /etc. The AppArmor directory is
// readable to all; files under /etc/libvirt/qemu are hashed as root, as
// network definitions are 0600, and the loaded profiles are read as root.
func gatherEtc(ctx context.Context, e Env, base Baseline) (lab.EtcResidueInput, error) {
	in := lab.EtcResidueInput{AppArmorFiles: map[string]string{}, QemuFiles: map[string]string{}, FirstSHA: base.FirstAppArmor,
		AppArmorAccess: map[string]string{}, FirstAccess: base.FirstAccess}
	out, _, err := e.Exec(ctx, []string{"ls", "-1A", "--", appArmorDir}, nil)
	if err != nil {
		return in, fmt.Errorf("ls %s: %w", appArmorDir, err)
	}
	for name := range strings.Lines(string(out)) {
		p := appArmorDir + "/" + strings.TrimSuffix(name, "\n")
		out, _, err := e.Exec(ctx, []string{"sha256sum", "--", p}, nil)
		if err == nil {
			in.AppArmorFiles[path.Base(p)], err = sha256Of(out)
		}
		if err != nil {
			return in, fmt.Errorf("sha256sum %s: %w", p, err)
		}
		f, err := statFile(p)
		if err != nil {
			return in, err
		}
		in.AppArmorAccess[path.Base(p)] = accessOf(f)
	}
	// %y is the type: f a file, l a link, d a directory.
	if out, _, err = e.Exec(ctx, []string{"find", qemuDir, "-mindepth", "1", "-printf", `%y %P\n`}, nil); err != nil {
		return in, fmt.Errorf("find %s: %w", qemuDir, err)
	}
	for l := range strings.Lines(string(out)) {
		typ, rel, _ := strings.Cut(strings.TrimSuffix(l, "\n"), " ")
		switch typ {
		case "d":
		case "f":
			out, err := e.sudo(ctx, "sha256sum", "--", qemuDir+"/"+rel)
			if err == nil {
				in.QemuFiles[rel], err = sha256Of(out)
			}
			if err != nil {
				return in, err
			}
		default:
			in.QemuFiles[rel] = "type " + typ
		}
	}
	if out, err = e.sudo(ctx, "cat", "--", "/sys/kernel/security/apparmor/profiles"); err != nil {
		return in, err
	}
	in.LoadedProfiles = string(out)
	// D13's worker-c leaves a profile and its first SHA-256 as the five do.
	for _, vm := range append(e.Lab.Names(), lab.WorkerC().Name) {
		u, err := lab.VMUUID(vm)
		if err != nil {
			return in, err
		}
		in.LabUUIDs = append(in.LabUUIDs, u)
		in.LabVMs = append(in.LabVMs, lab.DomainName(vm))
	}
	for _, n := range e.Lab.Networks() {
		in.LabNetworks = append(in.LabNetworks, n.Name)
	}
	return in, nil
}

// lateProfiles returns the profiles of lab UUIDs that are there with a
// valid hash but not yet recorded: libvirt made them, and the process
// ended before up recorded them.
func lateProfiles(in lab.EtcResidueInput) map[string]string {
	late := map[string]string{}
	for _, u := range in.LabUUIDs {
		sum, ok := in.AppArmorFiles["libvirt-"+u]
		if _, rec := in.FirstSHA[u]; ok && !rec && len(sum) == 64 && strings.Trim(sum, "0123456789abcdef") == "" {
			late[u] = sum
		}
	}
	return late
}

// lateAccess is the mode and owner of the profiles of lab UUIDs that have
// none recorded, as after a build that recorded only the SHA-256.
func lateAccess(in lab.EtcResidueInput) map[string]string {
	late := map[string]string{}
	for _, u := range in.LabUUIDs {
		access, ok := in.AppArmorAccess["libvirt-"+u]
		if _, rec := in.FirstAccess[u]; ok && !rec {
			late[u] = access
		}
	}
	return late
}

func writeFirst(path string, first map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(first, "", "  ")
	if err != nil {
		return err
	}
	return WriteFile(path, append(b, '\n'))
}

// libvirtRunDir is where libvirt keeps the run state of its networks.
// libvirt 11.3.0 leaves an entry per network there, and the dnsmasq pid
// file of a network with addresses, after net-destroy and net-undefine,
// and does not remove them later either. They are libvirt's, like the
// libvirt_network tables, so teardown leaves them and the check only
// notes those of lab networks.
const libvirtRunDir = "/run/libvirt/network"

// runNotes lists libvirtRunDir, readable to all, and notes each entry of a
// lab network: the network's own, <name>.pid and <name>.xml.
func runNotes(ctx context.Context, e Env) []string {
	out, _, err := e.Exec(ctx, []string{"ls", "-1A", "--", libvirtRunDir}, nil)
	if err != nil {
		return []string{fmt.Sprintf("ls %s failed, so its lab network entries are not known: %v", libvirtRunDir, err)}
	}
	var notes []string
	for l := range strings.Lines(string(out)) {
		entry := strings.TrimSuffix(l, "\n")
		for _, n := range e.Lab.Networks() {
			if entry == n.Name || entry == n.Name+".pid" || entry == n.Name+".xml" {
				notes = append(notes, fmt.Sprintf("%s/%s of lab network %s is libvirt's run state, left as libvirt keeps it", libvirtRunDir, entry, n.Name))
			}
		}
	}
	return notes
}

// residueCodes turn the violations of lab.CheckNFTResidue and
// lab.CheckEtcResidue into codes that name nothing on the host. The first
// match wins.
var residueCodes = []struct {
	code string
	re   *regexp.Regexp
}{
	{"lab-table-present", regexp.MustCompile(`^table bridge dravoip_lab is still loaded$`)},
	{"nft-tables-unreadable", regexp.MustCompile(`^nft list tables line `)},
	{"libvirt-table-unread", regexp.MustCompile(`^table ip6? libvirt_network is listed by nft list tables, but its text was not given$`)},
	{"libvirt-table-not-empty", regexp.MustCompile(`^table ip6? libvirt_network is not the empty template `)},
	{"libvirt-table-mentions-lab", regexp.MustCompile(`^table ip6? libvirt_network mentions `)},
	{"iptables-mentions-lab", regexp.MustCompile(`^ip6?tables-save mentions `)},
	{"apparmor-profile-loaded", regexp.MustCompile(`^AppArmor profile .* is still loaded$`)},
	{"apparmor-profile-missing", regexp.MustCompile(`^libvirt-\S+ is missing, though the build record has its first SHA-256$`)},
	{"apparmor-profile-changed", regexp.MustCompile(`^libvirt-\S+ changed: (SHA-256|mode and owner) `)},
	{"apparmor-record-invalid", regexp.MustCompile(`^the build record('s first| has a first) SHA-256 for `)},
	{"qemu-file-left", regexp.MustCompile(`^/etc/libvirt/qemu/.* is left$`)},
	{"apparmor-file-left", regexp.MustCompile(` is left$`)},
	{"residue-input", regexp.MustCompile(`^(no lab |lab (name|CIDR|UUID|domain or network name) )`)},
}

func residueCode(violation string) string {
	for _, c := range residueCodes {
		if c.re.MatchString(violation) {
			return c.code
		}
	}
	return "unclassified"
}

// summarize returns the full residue as written to the state directory
// and its public summary.
func summarize(buildID string, r lab.Residue) ([]byte, lab.ResidueSummary, error) {
	full, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, lab.ResidueSummary{}, err
	}
	full = append(full, '\n')
	sum := sha256.Sum256(full)
	s := lab.ResidueSummary{Schema: schema, BuildID: buildID, Violations: []string{}, Notes: len(r.Notes), FullSHA256: hex.EncodeToString(sum[:])}
	for _, v := range r.Violations {
		s.Violations = append(s.Violations, residueCode(v))
	}
	return full, s, nil
}

// writeResidue files r under its build: whole in the state directory,
// where the names of other tables and files may stay, and as a summary in
// the evidence directory.
func writeResidue(e Env, buildID string, r lab.Residue) (lab.ResidueSummary, error) {
	full, s, err := summarize(buildID, r)
	if err != nil {
		return s, err
	}
	pub, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return s, err
	}
	dir, ev := buildDir(e.StateDir, buildID), filepath.Join(e.EvidenceDir, "lab-build", buildID)
	for _, d := range []string{dir, ev} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return s, err
		}
	}
	if err := WriteFile(filepath.Join(dir, "residue-full.json"), full); err != nil {
		return s, err
	}
	return s, WriteFile(filepath.Join(ev, "residue.json"), append(pub, '\n'))
}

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
	"strconv"
	"strings"
)

// Residue is what a check after lab teardown found: Violations fail the
// teardown, Notes are only recorded.
type Residue struct {
	Violations, Notes []string
}

// NFTResidueInput is the nftables state read after lab teardown.
type NFTResidueInput struct {
	// Tables is nft list tables, one table per line.
	Tables []string
	// ActiveNetworks is virsh net-list --name without blank lines.
	ActiveNetworks []string
	// LibvirtTables maps ip and ip6 to nft -s list table <family>
	// libvirt_network, or to nil if that table does not exist.
	LibvirtTables map[string][]byte
	// Template is hack/lab/libvirt-network-empty.nft. Its leading comment
	// lines are not compared.
	Template string
}

// CheckNFTResidue judges the nftables state after lab teardown. The
// libvirt_network tables belong to libvirt and stay: once they are
// deleted, the next net-create in the same libvirtd fails.
func CheckNFTResidue(in NFTResidueInput) Residue {
	var r Residue
	tables := trimmed(in.Tables)
	for _, t := range tables {
		// A line in any other form could hide a table.
		if f := strings.Fields(t); len(f) != 3 || f[0] != "table" || t != strings.Join(f, " ") {
			r.Violations = append(r.Violations, fmt.Sprintf("nft list tables line %q is not table <family> <name>", t))
		}
	}
	if slices.Contains(tables, "table bridge dravoip_lab") {
		r.Violations = append(r.Violations, "table bridge dravoip_lab is still loaded")
	}
	tmpl := in.Template
	for strings.HasPrefix(tmpl, "#") {
		_, tmpl, _ = strings.Cut(tmpl, "\n")
	}
	active := trimmed(in.ActiveNetworks)
	for _, fam := range []string{"ip", "ip6"} {
		name := "table " + fam + " libvirt_network"
		text := in.LibvirtTables[fam]
		switch {
		case text == nil && slices.Contains(tables, name):
			r.Violations = append(r.Violations, name+" is listed by nft list tables, but its text was not given")
		case text == nil:
			r.Notes = append(r.Notes, name+" is gone: before the next lab build, wait until libvirtd exits idle, so that a new libvirtd recreates it")
		case len(active) == 0:
			want := strings.Replace(tmpl, "table ip ", "table "+fam+" ", 1)
			if string(text) != want {
				r.Violations = append(r.Violations, fmt.Sprintf("%s is not the empty template while no libvirt network is active: %s", name, firstDiff(want, string(text))))
			}
		default:
			r.Notes = append(r.Notes, name+" is not compared with the template while another libvirt network is active")
		}
	}
	return r
}

// trimmed returns lines without surrounding blanks or empty lines.
func trimmed(lines []string) []string {
	var out []string
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// firstDiff describes the first line where got differs from want.
func firstDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	i := 0
	for i < len(w) && i < len(g) && w[i] == g[i] {
		i++
	}
	line := func(s []string) string {
		if i < len(s) {
			return strconv.Quote(s[i])
		}
		return "the end"
	}
	return fmt.Sprintf("line %d is %s, want %s", i+1, line(g), line(w))
}

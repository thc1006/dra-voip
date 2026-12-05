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
	"encoding/binary"
	"fmt"
	"math/bits"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Residue is what a check after lab teardown found: Violations fail the
// teardown, Notes are only recorded.
type Residue struct {
	Violations, Notes []string
}

// NFTResidueInput is the nftables state read after lab teardown.
type NFTResidueInput struct {
	// Tables is nft list tables, one table per line, and BaselineTables
	// the same from before the lab was built.
	Tables, BaselineTables []string
	// ActiveNetworks is virsh net-list --name without blank lines.
	ActiveNetworks []string
	// LibvirtTables maps ip and ip6 to nft -s list table <family>
	// libvirt_network, or to nil if that table does not exist.
	LibvirtTables map[string][]byte
	// Template is hack/lab/libvirt-network-empty.nft. Its leading comment
	// lines are not compared.
	Template string
	// LabNames are the lab's bridge and tap names.
	LabNames []string
	LabCIDRs []netip.Prefix
	// IPTablesSave and IP6TablesSave are the output of iptables-save and
	// ip6tables-save.
	IPTablesSave, IP6TablesSave string
}

// CheckNFTResidue judges the nftables state after lab teardown. The
// libvirt_network tables belong to libvirt and stay: once they are
// deleted, the next net-create in the same libvirtd fails.
func CheckNFTResidue(in NFTResidueInput) Residue {
	var r Residue
	if len(in.LabNames) == 0 || len(in.LabCIDRs) == 0 {
		r.Violations = append(r.Violations, "no lab names or no lab CIDRs given, so no rule can be found to mention the lab")
	}
	// Invalid entries are reported and left out of the matching.
	var names []string
	for _, n := range in.LabNames {
		if !labName.MatchString(n) {
			r.Violations = append(r.Violations, fmt.Sprintf("lab name %q is not letters, digits, _ and -", n))
			continue
		}
		names = append(names, n)
	}
	var cidrs []netip.Prefix
	for _, c := range in.LabCIDRs {
		if !c.IsValid() || !c.Addr().Is4() {
			r.Violations = append(r.Violations, fmt.Sprintf("lab CIDR %s is not an IPv4 prefix", c))
			continue
		}
		cidrs = append(cidrs, c)
	}
	tables, before := trimmed(in.Tables), trimmed(in.BaselineTables)
	for _, t := range slices.Concat(tables, before) {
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
			for l := range strings.SplitSeq(string(text), "\n") {
				if m := mentionsLab(l, names, cidrs); m != "" {
					r.Violations = append(r.Violations, fmt.Sprintf("%s mentions %s: %s", name, m, strings.TrimSpace(l)))
				}
			}
		}
	}
	for _, s := range []struct{ name, text string }{{"iptables-save", in.IPTablesSave}, {"ip6tables-save", in.IP6TablesSave}} {
		chains := 0
		for l := range strings.SplitSeq(s.text, "\n") {
			if strings.HasPrefix(l, ":LIBVIRT") {
				chains++
			}
			// Only rules can match lab traffic; a chain line cannot. -c puts
			// the counters first.
			rule := saveCounters.ReplaceAllLiteralString(l, "")
			if m := mentionsLab(l, names, cidrs); m != "" && strings.HasPrefix(rule, "-A ") {
				r.Violations = append(r.Violations, fmt.Sprintf("%s mentions %s: %s", s.name, m, l))
			}
		}
		r.Notes = append(r.Notes, fmt.Sprintf("%s has %d LIBVIRT chains", s.name, chains))
	}
	// Other tables are someone else's: only how they changed is noted.
	other := func(t string) bool {
		return t != "table bridge dravoip_lab" && !strings.HasSuffix(t, " libvirt_network")
	}
	for _, t := range tables {
		if other(t) && !slices.Contains(before, t) {
			r.Notes = append(r.Notes, t+" was not there before the lab")
		}
	}
	for _, t := range before {
		if other(t) && !slices.Contains(tables, t) {
			r.Notes = append(r.Notes, t+" was there before the lab and is gone")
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

var saveCounters = regexp.MustCompile(`^\[[0-9]+:[0-9]+\] `)

// labName is what a word of mentionsLab can equal.
var labName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// mentionsLab returns the first word of line that names the lab, or "".
// Names are compared with words of letters, digits, _, -, * and +, so
// lm-ua-10 is not lm-ua-1 while lm-ua-1:spoof and lm-ua-1.100 are; a word
// such as lm-* or lg-+ is an nft or iptables wildcard and names every lab
// name it matches, a bare * or + none. Addresses are the runs of digits,
// dots and slashes, parsed with netip, so 110.77.0.1 is not 10.77.0.1; an
// address or prefix names the lab when it lies within a lab CIDR, so
// 10.0.0.0/8 does not.
func mentionsLab(line string, names []string, cidrs []netip.Prefix) string {
	for _, w := range strings.FieldsFunc(line, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_-*+", r)
	}) {
		pre := strings.TrimRight(w, "*+")
		for _, n := range names {
			if w == n || pre != w && pre != "" && strings.HasPrefix(n, pre) {
				return w
			}
		}
	}
	for _, w := range strings.FieldsFunc(line, func(r rune) bool { return (r < '0' || r > '9') && r != '.' && r != '/' }) {
		if p, ok := parseIPv4Prefix(w); ok && slices.ContainsFunc(cidrs, func(c netip.Prefix) bool {
			return p.Bits() >= c.Bits() && c.Contains(p.Addr())
		}) {
			return w
		}
	}
	return ""
}

// parseIPv4Prefix reads a.b.c.d, a.b.c.d/n or a.b.c.d/m.m.m.m, taking the
// leading one bits of a dotted mask as the prefix length.
func parseIPv4Prefix(w string) (netip.Prefix, bool) {
	as, ms, hasMask := strings.Cut(w, "/")
	a, err := netip.ParseAddr(as)
	if err != nil || !a.Is4() {
		return netip.Prefix{}, false
	}
	n := 32
	if hasMask {
		if n, err = strconv.Atoi(ms); err != nil {
			m, err := netip.ParseAddr(ms)
			if err != nil || !m.Is4() {
				return netip.Prefix{}, false
			}
			n = bits.LeadingZeros32(^binary.BigEndian.Uint32(m.AsSlice()))
		}
	}
	p := netip.PrefixFrom(a, n)
	return p, p.IsValid()
}

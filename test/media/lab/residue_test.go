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
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
)

// emptyIP is nft -s list table ip libvirt_network after net-destroy.
const emptyIP = "table ip libvirt_network {\n" +
	"\tchain forward {\n" +
	"\t\ttype filter hook forward priority filter; policy accept;\n" +
	"\t\tcounter jump guest_cross\n" +
	"\t\tcounter jump guest_input\n" +
	"\t\tcounter jump guest_output\n" +
	"\t}\n\n" +
	"\tchain guest_output {\n\t}\n\n" +
	"\tchain guest_input {\n\t}\n\n" +
	"\tchain guest_cross {\n\t}\n\n" +
	"\tchain guest_nat {\n" +
	"\t\ttype nat hook postrouting priority srcnat; policy accept;\n" +
	"\t}\n" +
	"}\n"

var emptyIP6 = strings.Replace(emptyIP, "table ip ", "table ip6 ", 1)

// cleanNFT is a lab teardown with nothing left over.
func cleanNFT(t *testing.T) NFTResidueInput {
	t.Helper()
	tmpl, err := os.ReadFile("../../../hack/lab/libvirt-network-empty.nft")
	if err != nil {
		t.Fatal(err)
	}
	return NFTResidueInput{
		Tables:        []string{"table ip libvirt_network", "table ip6 libvirt_network", "table inet host_firewall"},
		LibvirtTables: map[string][]byte{"ip": []byte(emptyIP), "ip6": []byte(emptyIP6)},
		Template:      string(tmpl),
		LabNames:      []string{"lab-media", "lab-mgmt", "lm-ua-1", "lg-ua-1", "lg-worker-a"},
		LabCIDRs:      []netip.Prefix{netip.MustParsePrefix("10.77.0.0/24"), netip.MustParsePrefix("10.78.0.0/24")},
	}
}

func TestResidueClean(t *testing.T) {
	if r := CheckNFTResidue(cleanNFT(t)); len(r.Violations) != 0 {
		t.Errorf("violations %q; want none", r.Violations)
	}
}

func TestResidueLabTableLeft(t *testing.T) {
	in := cleanNFT(t)
	in.Tables = append(in.Tables, "table bridge dravoip_lab")
	if r := CheckNFTResidue(in); len(r.Violations) != 1 || !strings.Contains(r.Violations[0], "dravoip_lab") {
		t.Errorf("violations %q; want one about dravoip_lab", r.Violations)
	}
}

func TestResidueTemplateDiff(t *testing.T) {
	for _, fam := range []string{"ip", "ip6"} {
		in := cleanNFT(t)
		in.LibvirtTables[fam] = []byte(strings.Replace(string(in.LibvirtTables[fam]),
			"chain guest_input {\n", "chain guest_input {\n\t\tiifname \"virbr9\" counter reject\n", 1))
		if r := CheckNFTResidue(in); len(r.Violations) != 1 || !strings.Contains(r.Violations[0], "table "+fam+" ") {
			t.Errorf("%s: violations %q; want one about table %s", fam, r.Violations, fam)
		}
	}
	// The ip6 table must not pass as the ip template.
	in := cleanNFT(t)
	in.LibvirtTables["ip6"] = []byte(emptyIP)
	if r := CheckNFTResidue(in); len(r.Violations) != 1 {
		t.Errorf("ip text as ip6: violations %q; want one", r.Violations)
	}
}

func TestResidueTablesGone(t *testing.T) {
	in := cleanNFT(t)
	in.Tables = []string{"table inet host_firewall"}
	in.LibvirtTables = map[string][]byte{"ip": nil, "ip6": nil}
	r := CheckNFTResidue(in)
	if len(r.Violations) != 0 {
		t.Errorf("violations %q; want none", r.Violations)
	}
	if !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "wait until libvirtd exits") }) {
		t.Errorf("notes %q; want the wait for libvirtd", r.Notes)
	}
}

func TestResidueOtherNetworkActive(t *testing.T) {
	withRule := func(rule string) NFTResidueInput {
		in := cleanNFT(t)
		in.ActiveNetworks = []string{"default"}
		in.LibvirtTables["ip"] = []byte(strings.Replace(emptyIP, "chain guest_output {\n",
			"chain guest_output {\n\t\tiifname \"virbr0\" ip saddr 192.168.122.0/24 counter accept\n\t\t"+rule+"\n", 1))
		return in
	}
	for rule, bad := range map[string]bool{
		`oifname "virbr0" ip daddr 192.168.122.0/24 counter accept`: false,
		`oifname "lm-ua-1" counter accept`:                          true,
		`iifname { "virbr0", "lg-worker-a" } counter accept`:        true,
		`ip daddr 10.78.0.5 counter accept`:                         true,
		`ip daddr 10.77.0.0/25 counter accept`:                      true,
		`ip daddr 10.77.0.1-10.77.0.9 counter accept`:               true,
		`ip daddr 110.77.0.1 counter accept`:                        false,
		`ip daddr 10.0.0.0/8 counter accept`:                        false,
		`ip daddr 10.77.0.0/16 counter accept`:                      false,
		`oifname "lm-ua-10" counter accept`:                         false,
		`oifname "xlm-ua-1" counter accept`:                         false,
		`oifname "lm-ua-*" counter accept`:                          true,
		`oifname "lm-*" counter accept`:                             true,
		`oifname "virbr*" counter accept`:                           false,
		`counter accept comment "lm-ua-1:spoof"`:                    true,
		`oifname "lm-ua-1.100" counter accept`:                      true,
		`ip daddr & 255.255.255.0 == 10.77.0.0 accept`:              true,
	} {
		r := CheckNFTResidue(withRule(rule))
		if got := len(r.Violations) != 0; got != bad {
			t.Errorf("%s: violations %q; want violation %v", rule, r.Violations, bad)
		}
	}
}

func TestResidueBlankActiveNetwork(t *testing.T) {
	in := cleanNFT(t)
	in.ActiveNetworks = []string{"", " "}
	in.LibvirtTables["ip"] = []byte(strings.Replace(emptyIP, "chain guest_input {\n", "chain guest_input {\n\t\tiifname \"virbr9\" counter reject\n", 1))
	if r := CheckNFTResidue(in); len(r.Violations) != 1 {
		t.Errorf("blank network names: violations %q; want the template difference", r.Violations)
	}
}

func TestResidueTablesListedWithoutText(t *testing.T) {
	in := cleanNFT(t)
	in.LibvirtTables = nil
	if r := CheckNFTResidue(in); len(r.Violations) != 2 {
		t.Errorf("violations %q; want one per listed table without its text", r.Violations)
	}
	in.Tables = []string{" table bridge dravoip_lab "}
	if r := CheckNFTResidue(in); len(r.Violations) != 1 || !strings.Contains(r.Violations[0], "dravoip_lab") {
		t.Errorf("lab table with blanks: violations %q; want one about dravoip_lab", r.Violations)
	}
}

func TestResidueTablesForm(t *testing.T) {
	for _, line := range []string{"table bridge dravoip_lab # handle 9", "table ip", "tables ip nat", "table ip nat extra", "table  ip nat"} {
		in := cleanNFT(t)
		in.Tables = append(in.Tables, line)
		if r := CheckNFTResidue(in); len(r.Violations) != 1 || !strings.Contains(r.Violations[0], line) {
			t.Errorf("%q: violations %q; want one naming the line", line, r.Violations)
		}
	}
}

func TestResidueNoLabNames(t *testing.T) {
	for name, change := range map[string]func(*NFTResidueInput){
		"no names":        func(in *NFTResidueInput) { in.LabNames = nil },
		"no CIDRs":        func(in *NFTResidueInput) { in.LabCIDRs = nil },
		"blank name":      func(in *NFTResidueInput) { in.LabNames = append(in.LabNames, "") },
		"name with a dot": func(in *NFTResidueInput) { in.LabNames = append(in.LabNames, "br.lab") },
		"wildcard name":   func(in *NFTResidueInput) { in.LabNames = append(in.LabNames, "lm-*") },
		"zero CIDR":       func(in *NFTResidueInput) { in.LabCIDRs = append(in.LabCIDRs, netip.Prefix{}) },
		"33-bit CIDR": func(in *NFTResidueInput) {
			in.LabCIDRs = append(in.LabCIDRs, netip.PrefixFrom(netip.MustParseAddr("10.77.0.0"), 33))
		},
		"name with +": func(in *NFTResidueInput) { in.LabNames = append(in.LabNames, "lm+1") },
		"IPv6 CIDR":   func(in *NFTResidueInput) { in.LabCIDRs = append(in.LabCIDRs, netip.MustParsePrefix("2001:db8::/64")) },
	} {
		in := cleanNFT(t)
		change(&in)
		if r := CheckNFTResidue(in); len(r.Violations) != 1 {
			t.Errorf("%s: violations %q; want one", name, r.Violations)
		}
	}
}

// libvirtChains is iptables-save with the chains an iptables libvirt left.
const libvirtChains = `# Generated by iptables-save v1.8.11 (nf_tables)
*filter
:INPUT ACCEPT [0:0]
:FORWARD ACCEPT [0:0]
:OUTPUT ACCEPT [0:0]
:LIBVIRT_FWI - [0:0]
:LIBVIRT_FWO - [0:0]
:LIBVIRT_FWX - [0:0]
:LIBVIRT_INP - [0:0]
:LIBVIRT_OUT - [0:0]
-A INPUT -j LIBVIRT_INP
-A FORWARD -j LIBVIRT_FWX
-A FORWARD -j LIBVIRT_FWI
-A FORWARD -j LIBVIRT_FWO
-A OUTPUT -j LIBVIRT_OUT
COMMIT
`

func TestResidueIPTables(t *testing.T) {
	in := cleanNFT(t)
	in.IPTablesSave = libvirtChains
	r := CheckNFTResidue(in)
	if len(r.Violations) != 0 {
		t.Errorf("LIBVIRT chains only: violations %q; want none", r.Violations)
	}
	if !slices.Contains(r.Notes, "iptables-save has 5 LIBVIRT chains") {
		t.Errorf("notes %q; want the LIBVIRT chain count", r.Notes)
	}
	in.IPTablesSave = libvirtChains + ":lm-ua-1 - [0:0]\n"
	if r := CheckNFTResidue(in); len(r.Violations) != 0 {
		t.Errorf("chain line only: violations %q; want none", r.Violations)
	}
	// A malformed lab name is reported, not matched.
	bad := cleanNFT(t)
	bad.LabNames = append(bad.LabNames, "x+")
	bad.IPTablesSave = libvirtChains + "-A FORWARD -i x+ -j DROP\n"
	if r := CheckNFTResidue(bad); len(r.Violations) != 1 {
		t.Errorf("malformed name: violations %q; want only the one about the name", r.Violations)
	}

	for name, rule := range map[string]string{
		"tap":                 "-A LIBVIRT_FWO -i lg-worker-a -j REJECT --reject-with icmp-port-unreachable\n",
		"address":             "-A LIBVIRT_FWI -d 10.77.0.0/24 -j ACCEPT\n",
		"wildcard":            "-A LIBVIRT_FWO -i lg-worker-a+ -j REJECT\n",
		"dotted mask":         "-A LIBVIRT_FWI -d 10.77.0.0/255.255.255.0 -j ACCEPT\n",
		"in a chain":          ":lm-ua-1 - [0:0]\n-A lm-ua-1 -j ACCEPT\n",
		"with counters":       "[0:0] -A LIBVIRT_FWO -i lg-worker-a -j REJECT\n",
		"with large counters": "[12:3456] -A LIBVIRT_FWO -i lg-worker-a -j REJECT\n",
	} {
		in.IPTablesSave = libvirtChains + rule
		if r := CheckNFTResidue(in); len(r.Violations) != 1 || !strings.HasPrefix(r.Violations[0], "iptables-save ") {
			t.Errorf("%s in iptables-save: violations %q; want one", name, r.Violations)
		}
		in.IPTablesSave = libvirtChains
		in.IP6TablesSave = strings.ReplaceAll(libvirtChains, "v1.8.11", "v1.8.11 ip6") + rule
		if r := CheckNFTResidue(in); len(r.Violations) != 1 || !strings.HasPrefix(r.Violations[0], "ip6tables-save ") {
			t.Errorf("%s in ip6tables-save: violations %q; want one", name, r.Violations)
		}
		in.IP6TablesSave = ""
	}
}

func TestResidueOtherTables(t *testing.T) {
	in := cleanNFT(t)
	in.BaselineTables = slices.Clone(in.Tables)
	in.Tables = append(in.Tables, "table inet k8s-guard")
	in.BaselineTables = append(in.BaselineTables, "table ip nat")
	r := CheckNFTResidue(in)
	if len(r.Violations) != 0 {
		t.Errorf("violations %q; want none", r.Violations)
	}
	for _, want := range []string{
		"table inet k8s-guard was not there before the lab",
		"table ip nat was there before the lab and is gone",
	} {
		if !slices.Contains(r.Notes, want) {
			t.Errorf("notes %q; want %q", r.Notes, want)
		}
	}
}

func TestMentionsLab(t *testing.T) {
	in := cleanNFT(t)
	for line, want := range map[string]string{
		"-A LIBVIRT_FWO -i lg-worker-a+ -j REJECT":  "lg-worker-a+",
		"-A LIBVIRT_FWO -i lg-+ -j REJECT":          "lg-+",
		"-A LIBVIRT_FWI -d 10.77.0.0/255.255.255.0": "10.77.0.0/255.255.255.0",
		"-A LIBVIRT_FWI -d 10.0.0.0/255.0.0.0":      "",
		"-A LIBVIRT_FWI -d 10.77.0.5/33":            "",
		`counter accept comment "a * b + c"`:        "",
		`oifname "lab-mgmt" accept`:                 "lab-mgmt",
		"-A LIBVIRT_FWI -d 10.77.0.0/255.0.0.0":     "",
		`oifname "lm-ua" accept`:                    "",
		`oifname "x_lm-ua-1" accept`:                "",
		"-A LIBVIRT_FWI -d 10.77.0.0/255.255.0.255": "",
	} {
		if got := mentionsLab(line, in.LabNames, in.LabCIDRs); got != want {
			t.Errorf("mentionsLab(%q) = %q; want %q", line, got, want)
		}
	}
}

func TestResidueLabNameForms(t *testing.T) {
	in := cleanNFT(t)
	in.LabNames = append(in.LabNames, "lm_ua_9", "LM-UA-8")
	if r := CheckNFTResidue(in); len(r.Violations) != 0 {
		t.Errorf("_ and upper case: violations %q; want none", r.Violations)
	}
	// An invalid name is reported once and not matched: x+ would equal the
	// word x+ in the rule below.
	in.LabNames = append(in.LabNames, "x+")
	in.ActiveNetworks = []string{"default"}
	in.LibvirtTables["ip"] = []byte(strings.Replace(emptyIP, "chain guest_output {\n", "chain guest_output {\n\t\toifname \"x+\" accept\n", 1))
	if r := CheckNFTResidue(in); len(r.Violations) != 1 {
		t.Errorf("invalid name: violations %q; want only the one about the name", r.Violations)
	}
}

func TestResidueOtherTablesSkipsOwn(t *testing.T) {
	in := cleanNFT(t)
	in.BaselineTables = slices.Clone(in.Tables)
	in.Tables = []string{"table inet host_firewall", "table bridge dravoip_lab"}
	in.LibvirtTables = map[string][]byte{"ip": nil, "ip6": nil}
	for _, n := range CheckNFTResidue(in).Notes {
		if strings.Contains(n, "before the lab") {
			t.Errorf("note %q: the lab and libvirt tables are judged or noted on their own", n)
		}
	}
}

func TestResidueBaselineBlanks(t *testing.T) {
	in := cleanNFT(t)
	in.BaselineTables = []string{" table ip libvirt_network", "table ip6 libvirt_network ", " table inet host_firewall ", ""}
	for _, n := range CheckNFTResidue(in).Notes {
		if strings.Contains(n, "before the lab") {
			t.Errorf("note %q: blanks in the baseline are not tables", n)
		}
	}
}

func TestResidueBaselineForm(t *testing.T) {
	in := cleanNFT(t)
	in.BaselineTables = append(slices.Clone(in.Tables), "table ip nat # handle 3")
	if r := CheckNFTResidue(in); len(r.Violations) != 1 || !strings.Contains(r.Violations[0], "# handle 3") {
		t.Errorf("violations %q; want one naming the baseline line", r.Violations)
	}
}

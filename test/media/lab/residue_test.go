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
	in := cleanNFT(t)
	in.ActiveNetworks = []string{"default"}
	in.LibvirtTables["ip"] = []byte(strings.Replace(emptyIP, "chain guest_output {\n",
		"chain guest_output {\n\t\tiifname \"virbr0\" ip saddr 192.168.122.0/24 counter accept\n", 1))
	r := CheckNFTResidue(in)
	if len(r.Violations) != 0 || !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "not compared") }) {
		t.Errorf("violations %q, notes %q; want only a note that the tables are not compared", r.Violations, r.Notes)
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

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
	"net/netip"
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
	r, err := GatherResidue(t.Context(), e, base)
	if err != nil || len(r.Violations) != 0 || !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "no lab build") }) {
		t.Errorf("no build: violations %q, notes %q, %v", r.Violations, r.Notes, err)
	}
}

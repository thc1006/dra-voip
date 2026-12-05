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
	"encoding/xml"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

var testCommit = strings.Repeat("0123456789abcdef", 4)

// netSummary decodes network XML into one line, "-" for absent elements.
func netSummary(t *testing.T, data []byte) string {
	t.Helper()
	var n struct {
		Name    string `xml:"name"`
		Forward *struct {
			Mode string `xml:"mode,attr"`
		} `xml:"forward"`
		Bridge struct {
			Name  string `xml:"name,attr"`
			STP   string `xml:"stp,attr"`
			Delay string `xml:"delay,attr"`
		} `xml:"bridge"`
		MAC struct {
			Address string `xml:"address,attr"`
		} `xml:"mac"`
		IP []struct {
			Address string    `xml:"address,attr"`
			Netmask string    `xml:"netmask,attr"`
			DHCP    *struct{} `xml:"dhcp"`
		} `xml:"ip"`
	}
	if err := xml.Unmarshal(data, &n); err != nil {
		t.Fatalf("%v in\n%s", err, data)
	}
	fwd, ip := "-", "-"
	if n.Forward != nil {
		fwd = n.Forward.Mode
	}
	for _, i := range n.IP {
		ip = fmt.Sprintf("%s/%s dhcp=%t", i.Address, i.Netmask, i.DHCP != nil)
	}
	return fmt.Sprintf("%s forward=%s bridge=%s stp=%s delay=%s mac=%s ip=%s len(ip)=%d",
		n.Name, fwd, n.Bridge.Name, n.Bridge.STP, n.Bridge.Delay, n.MAC.Address, ip, len(n.IP))
}

func TestNetworkXML(t *testing.T) {
	want := []string{
		"dravoip-lab-mgmt forward=nat bridge=lab-mgmt stp=off delay=0 mac=52:54:00:4e:00:01 ip=10.78.0.1/255.255.255.0 dhcp=false len(ip)=1",
		"dravoip-lab-media forward=- bridge=lab-media stp=off delay=0 mac=52:54:00:4d:00:01 ip=- len(ip)=0",
	}
	nets := G0b().Networks()
	if len(nets) != len(want) {
		t.Fatalf("%d networks, want %d", len(nets), len(want))
	}
	for i, n := range nets {
		data, err := NetworkXML(n, "build-1", testCommit)
		if err != nil {
			t.Fatal(err)
		}
		if got := netSummary(t, data); got != want[i] {
			t.Errorf("network %d:\n got %s\nwant %s", i, got, want[i])
		}
		if m, err := ParseLabMetadata(data); err != nil || m != (LabMeta{Build: "build-1", Commit: testCommit}) {
			t.Errorf("%s metadata %+v, %v", n.Name, m, err)
		}
	}
}

func TestNetworkXMLRejects(t *testing.T) {
	ok := NetSpec{Name: "dravoip-lab-x", Bridge: "lab-x", MAC: "52:54:00:4d:00:01"}
	if _, err := NetworkXML(ok, "b", testCommit); err != nil {
		t.Fatal(err)
	}
	for name, n := range map[string]NetSpec{
		"other prefix": {Name: "dravoip-x", Bridge: ok.Bridge, MAC: ok.MAC},
		"prefix only":  {Name: DomainPrefix, Bridge: ok.Bridge, MAC: ok.MAC},
		"no bridge":    {Name: ok.Name, MAC: ok.MAC},
		"long bridge":  {Name: ok.Name, Bridge: "lab-0123456789ab", MAC: ok.MAC},
		"IPv6 host":    {Name: ok.Name, Bridge: ok.Bridge, MAC: ok.MAC, Host: netip.MustParsePrefix("fd00::1/64")},
		"bridge Lab-x": {Name: ok.Name, Bridge: "Lab-x", MAC: ok.MAC},
		"bridge lab_x": {Name: ok.Name, Bridge: "lab_x", MAC: ok.MAC},
		"bridge -x":    {Name: ok.Name, Bridge: "-x", MAC: ok.MAC},
		"no MAC":       {Name: ok.Name, Bridge: ok.Bridge},
		"other OUI":    {Name: ok.Name, Bridge: ok.Bridge, MAC: "52:54:01:4d:00:01"},
		"uppercase":    {Name: ok.Name, Bridge: ok.Bridge, MAC: "52:54:00:4D:00:01"},
		"short MAC":    {Name: ok.Name, Bridge: ok.Bridge, MAC: "52:54:00:4d:00"},
	} {
		if _, err := NetworkXML(n, "b", testCommit); err == nil {
			t.Errorf("%s: NetworkXML(%+v) did not fail", name, n)
		} else if !strings.HasPrefix(err.Error(), "lab network "+n.Name+": ") {
			t.Errorf("%s: error %q does not start with the network", name, err)
		}
	}
	if _, err := NetworkXML(ok, "", testCommit); err == nil {
		t.Error("NetworkXML without a build ID did not fail")
	}
	if _, err := NetworkXML(ok, "b", testCommit[1:]); err == nil {
		t.Error("NetworkXML with a 63 digit commit did not fail")
	}
}

func TestCheckBuildID(t *testing.T) {
	for _, id := range []string{"b", "lab-20261206T010203Z-ab12", "a.b_c-d", strings.Repeat("x", 64)} {
		if err := CheckBuildID(id); err != nil {
			t.Errorf("CheckBuildID(%q): %v", id, err)
		}
	}
	for _, id := range []string{"", "..", ".x", "-x", "-rf", "_x", "a/b", "a b", "a\n", strings.Repeat("x", 65)} {
		if err := CheckBuildID(id); err == nil {
			t.Errorf("CheckBuildID(%q) did not fail", id)
		}
	}
}

var (
	netDump = strings.ReplaceAll(`<network>
  <name>dravoip-lab-mgmt</name>
  <uuid>5f0c7e43-3f6b-4b8e-9a51-0d2f1c6b7e10</uuid>
  <metadata>
    <lab:lab xmlns:lab="https://github.com/thc1006/dra-voip/lab">
      <lab:build>build-1</lab:build>
      <lab:commit>COMMIT</lab:commit>
    </lab:lab>
  </metadata>
  <forward mode='nat'/>
</network>`, "COMMIT", testCommit)
	domDump = strings.ReplaceAll(`<domain type='kvm' id='3'>
  <name>dravoip-lab-cp</name>
  <metadata>
    <mon xmlns="https://example.com/mon"><build>other</build></mon>
    <lab xmlns="https://github.com/thc1006/dra-voip/lab"><vm>cp</vm><build>build-2</build><commit>COMMIT</commit></lab>
  </metadata>
</domain>`, "COMMIT", testCommit)
)

func TestParseLabMetadata(t *testing.T) {
	for in, want := range map[string]LabMeta{
		netDump: {Build: "build-1", Commit: testCommit},
		domDump: {VM: "cp", Build: "build-2", Commit: testCommit},
		domDump + "\n<!-- dumped -->\n<?note dumped?>\n":          {VM: "cp", Build: "build-2", Commit: testCommit},
		`<?xml version="1.0"?>` + "\n<!-- dumped -->\n" + domDump: {VM: "cp", Build: "build-2", Commit: testCommit},
	} {
		if got, err := ParseLabMetadata([]byte(in)); err != nil || got != want {
			t.Errorf("ParseLabMetadata = %+v, %v; want %+v", got, err, want)
		}
	}
	for name, in := range map[string]string{
		"no metadata":     `<domain><name>dravoip-lab-cp</name></domain>`,
		"other namespace": strings.ReplaceAll(domDump, "dra-voip/lab", "dra-voip/other"),
		"no namespace":    `<domain><metadata><lab><build>b</build></lab></metadata></domain>`,
		"empty build":     strings.Replace(domDump, "build-2", "", 1),
		"build b/2":       strings.Replace(domDump, "build-2", "b/2", 1),
		"short commit":    strings.Replace(domDump, testCommit, testCommit[1:], 1),
		"uppercase":       strings.Replace(domDump, testCommit, strings.ToUpper(testCommit), 1),
		"two lab":         strings.Replace(netDump, "</metadata>", `<lab xmlns="https://github.com/thc1006/dra-voip/lab"><build>b</build></lab></metadata>`, 1),
		"two metadata":    strings.Replace(domDump, "</metadata>", "</metadata><metadata/>", 1),
		"two build":       strings.Replace(domDump, "<build>build-2</build>", "<build>build-2</build><build>build-3</build>", 1),
		"two commit":      strings.Replace(domDump, "</commit>", "</commit><commit>"+testCommit+"</commit>", 1),
		"two vm":          strings.Replace(domDump, "<vm>cp</vm>", "<vm>cp</vm><vm>ua-1</vm>", 1),
		"build elsewhere": strings.Replace(domDump, "<build>build-2</build>", `<o:build xmlns:o="urn:other">build-2</o:build>`, 1),
		"build ..":        strings.Replace(domDump, "build-2", "..", 1),
		"build -rf":       strings.Replace(domDump, "build-2", "-rf", 1),
	} {
		_, err := ParseLabMetadata([]byte(in))
		if _, ok := errors.AsType[*NotLabError](err); !ok {
			t.Errorf("%s: got %v, want a NotLabError", name, err)
		}
	}
	for name, in := range map[string]string{
		"unreadable":       `<domain><metadata>`,
		"markup after end": domDump + "\n<domain/>",
		"text after end":   domDump + "\nx",
		"text before":      "x\n" + domDump,
		"element before":   "<x/>\n" + domDump,
		"doctype before":   "<!DOCTYPE domain>\n" + domDump,
		"pool":             strings.NewReplacer("<domain", "<pool", "</domain>", "</pool>").Replace(domDump),
	} {
		_, err := ParseLabMetadata([]byte(in))
		if _, ok := errors.AsType[*NotLabError](err); err == nil || ok {
			t.Errorf("%s: got %v, want an error other than NotLabError", name, err)
		}
	}
}

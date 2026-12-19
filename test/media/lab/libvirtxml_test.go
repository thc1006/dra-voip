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
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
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

// flatXML decodes XML into one line per element that has attributes, text
// or no children: its path, its attributes in order and its text.
func flatXML(t *testing.T, data []byte) []string {
	t.Helper()
	type elem struct {
		path, attrs, text string
		parent            bool
	}
	var out []string
	var stack []*elem
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("%v in\n%s", err, data)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			e := &elem{path: tok.Name.Local}
			if n := len(stack); n > 0 {
				stack[n-1].parent = true
				e.path = stack[n-1].path + "/" + e.path
			}
			for _, a := range tok.Attr {
				if a.Name.Local != "xmlns" {
					e.attrs += " " + a.Name.Local + "=" + a.Value
				}
			}
			stack = append(stack, e)
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].text += strings.TrimSpace(string(tok))
			}
		case xml.EndElement:
			e := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if e.text != "" {
				e.attrs += ": " + e.text
			}
			if e.attrs != "" || !e.parent {
				out = append(out, e.path+e.attrs)
			}
		}
	}
}

const cpDomain = `domain/name: dravoip-lab-cp
domain/uuid: d53e25a8-fc83-5525-bf5a-1a69f1c9fc22
domain/genid
domain/metadata/lab/vm: cp
domain/metadata/lab/build: build-1
domain/metadata/lab/commit: COMMIT
domain/memory unit=MiB: 8192
domain/currentMemory unit=MiB: 8192
domain/vcpu placement=static: 4
domain/os/type arch=x86_64 machine=q35: hvm
domain/os/kernel: DIR/boot/vmlinuz-6.12.118+deb13-cloud-amd64
domain/os/initrd: DIR/boot/initrd.img-6.12.118+deb13-cloud-amd64
domain/os/cmdline: root=PARTUUID=x ro  console=ttyS0,115200 a<b&c
domain/features/acpi
domain/features/apic
domain/cpu mode=host-passthrough
domain/clock offset=utc
domain/on_poweroff: destroy
domain/on_reboot: restart
domain/on_crash: destroy
domain/devices/disk/driver name=qemu type=qcow2
domain/devices/disk/source file=DIR/cp.qcow2
domain/devices/disk/target dev=vda bus=virtio
domain/devices/disk type=file device=disk
domain/devices/disk/driver name=qemu type=raw
domain/devices/disk/source file=DIR/cp-seed.iso
domain/devices/disk/target dev=sda bus=sata
domain/devices/disk/readonly
domain/devices/disk type=file device=cdrom
domain/devices/interface/mac address=52:54:00:4e:00:0a
domain/devices/interface/source network=dravoip-lab-mgmt
domain/devices/interface/target dev=lg-cp
domain/devices/interface/model type=virtio
domain/devices/interface type=network
domain/devices/interface/mac address=52:54:00:4d:00:0a
domain/devices/interface/source network=dravoip-lab-media
domain/devices/interface/target dev=lm-cp
domain/devices/interface/model type=virtio
domain/devices/interface type=network
domain/devices/serial/log file=DIR/cp-serial.log append=off
domain/devices/serial/target port=0
domain/devices/serial type=pty
domain/devices/console type=pty
domain type=kvm`

func domainInput(t *testing.T, vm string) DomainInput {
	t.Helper()
	v, err := G0b().VM(vm)
	if err != nil {
		t.Fatal(err)
	}
	const kv = "6.12.118+deb13-cloud-amd64"
	return DomainInput{
		VM:   v,
		Boot: Boot{Kernel: ImageDir + "/boot/vmlinuz-" + kv, Initrd: ImageDir + "/boot/initrd.img-" + kv, Cmdline: "root=PARTUUID=x ro  console=ttyS0,115200 a<b&c"},
		Disk: DiskPath(vm), Seed: SeedPath(vm), SerialLog: SerialPath(vm), BuildID: "build-1", Commit: testCommit,
	}
}

func TestDomainXML(t *testing.T) {
	cp := strings.NewReplacer("COMMIT", testCommit, "DIR", ImageDir).Replace(cpDomain)
	for vm, want := range map[string]string{
		"cp": cp,
		"ua-2": strings.NewReplacer("d53e25a8-fc83-5525-bf5a-1a69f1c9fc22", "6e4b6a9b-0d6f-54e7-a025-1d5992e153b4",
			"-cp", "-ua-2", "/cp.", "/ua-2.", "/cp-", "/ua-2-", "vm: cp", "vm: ua-2", "8192", "2048", "static: 4", "static: 2", "00:0a", "00:16").Replace(cp),
	} {
		data, err := DomainXML(domainInput(t, vm))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(flatXML(t, data), "\n"); got != want {
			t.Errorf("%s domain:\n%s\nwant\n%s", vm, got, want)
		}
		if m, err := ParseLabMetadata(data); err != nil || m != (LabMeta{VM: vm, Build: "build-1", Commit: testCommit}) {
			t.Errorf("%s metadata %+v, %v", vm, m, err)
		}
		if !bytes.Contains(data, []byte(`<lab xmlns="`+MetadataNS+`">`)) {
			t.Errorf("%s domain XML has no lab element in %s:\n%s", vm, MetadataNS, data)
		}
	}
}

func TestDomainXMLDiskCache(t *testing.T) {
	in := domainInput(t, "cp")
	in.DiskCache = DiskCacheUnsafe
	data, err := DomainXML(in)
	if err != nil {
		t.Fatal(err)
	}
	got := flatXML(t, data)
	for _, want := range []string{"domain/devices/disk/driver name=qemu type=qcow2 cache=unsafe", "domain/devices/disk/driver name=qemu type=raw"} {
		if !slices.Contains(got, want) {
			t.Errorf("domain has no %q:\n%s", want, strings.Join(got, "\n"))
		}
	}
}

func TestDomainXMLBootRoundTrip(t *testing.T) {
	in := domainInput(t, "worker-b")
	data, err := DomainXML(in)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ParseDomainBoot(data); err != nil || got != in.Boot {
		t.Errorf("ParseDomainBoot = %+v, %v; want %+v", got, err, in.Boot)
	}
}

func TestDomainXMLRejects(t *testing.T) {
	if _, err := DomainXML(domainInput(t, "cp")); err != nil {
		t.Fatal(err)
	}
	paths := map[string]func(*DomainInput, string){
		"disk":   func(in *DomainInput, p string) { in.Disk = p },
		"seed":   func(in *DomainInput, p string) { in.Seed = p },
		"kernel": func(in *DomainInput, p string) { in.Boot.Kernel = p },
		"initrd": func(in *DomainInput, p string) { in.Boot.Initrd = p },
		"serial": func(in *DomainInput, p string) { in.SerialLog = p },
	}
	ok := domainInput(t, "cp")
	own := map[string]string{"disk": ok.Disk, "seed": ok.Seed, "kernel": ok.Boot.Kernel, "initrd": ok.Boot.Initrd, "serial": ok.SerialLog}
	for name, set := range paths {
		// Each path is refused anywhere else, as another VM's or another
		// file's path, so that one domain never writes over another file.
		for _, p := range []string{"", "x", "/var/lib/libvirt/images/x", ImageDir, ImageDir + "/", ImageDir + "-x/y",
			ImageDir + "/../x", ImageDir + "/./x", ImageDir + "//x", ImageDir + "/x/",
			ImageDir + "/a b", ImageDir + "/a\tb", ImageDir + "/a\nb", ImageDir + "/a\x7fb",
			ImageDir + "/a\u00a0b", ImageDir + "/caf\u00e9", ImageDir + "/x",
			ok.Disk, ok.Seed, ok.SerialLog, ok.Boot.Kernel, ok.Boot.Initrd, DiskPath("worker-a"), SerialPath("worker-a"),
			ImageDir + "/boot/vmlinuz-", ImageDir + "/boot/initrd.img-", ImageDir + "/boot/x/vmlinuz-6", ImageDir + "/vmlinuz-6"} {
			if p == own[name] {
				continue
			}
			in := domainInput(t, "cp")
			set(&in, p)
			if _, err := DomainXML(in); err == nil {
				t.Errorf("%s %q did not fail", name, p)
			} else if !strings.HasPrefix(err.Error(), "lab domain cp: ") {
				t.Errorf("%s %q: error %q does not start with the domain", name, p, err)
			}
		}
	}
	for name, set := range map[string]func(*DomainInput){
		"empty cmdline":      func(in *DomainInput) { in.Boot.Cmdline = "" },
		"< in build":         func(in *DomainInput) { in.BuildID = "build<1" },
		"empty build":        func(in *DomainInput) { in.BuildID = "" },
		"short commit":       func(in *DomainInput) { in.Commit = testCommit[1:] },
		"uppercase":          func(in *DomainInput) { in.Commit = strings.ToUpper(testCommit) },
		"no commit":          func(in *DomainInput) { in.Commit = "" },
		"unnamed machine":    func(in *DomainInput) { in.VM.Name = "" },
		"long name":          func(in *DomainInput) { in.VM.Name = "worker-abcdefghij" },
		"no mgmt address":    func(in *DomainInput) { in.VM.Mgmt = netip.Addr{} },
		"no media address":   func(in *DomainInput) { in.VM.Media = nil },
		"newline in cmdline": func(in *DomainInput) { in.Boot.Cmdline += "\n" },
		"NUL in cmdline":     func(in *DomainInput) { in.Boot.Cmdline += "\x00" },
		"tab in cmdline":     func(in *DomainInput) { in.Boot.Cmdline = "root=PARTUUID=x\tro" },
		"spaces as cmdline":  func(in *DomainInput) { in.Boot.Cmdline = "   " },
		"NBSP in cmdline":    func(in *DomainInput) { in.Boot.Cmdline = "root=PARTUUID=x\u00a0ro" },
		"e acute in cmdline": func(in *DomainInput) { in.Boot.Cmdline += " caf\u00e9" },
		"writeback cache":    func(in *DomainInput) { in.DiskCache = "writeback" },
	} {
		in := domainInput(t, "cp")
		set(&in)
		if _, err := DomainXML(in); err == nil {
			t.Errorf("%s did not fail", name)
		} else if !strings.HasPrefix(err.Error(), "lab domain "+in.VM.Name+": ") {
			t.Errorf("%s: error %q does not start with the domain", name, err)
		}
	}
}

func TestDomainHasGenID(t *testing.T) {
	for _, c := range []struct {
		xml  string
		want bool
		err  bool
	}{
		{"<domain><genid/></domain>", true, false},
		{"<domain><genid>43dc0cf8-809b-4adb-9bea-a9abb5f3d90d</genid></domain>", true, false},
		{"<domain><uuid>x</uuid></domain>", false, false},
		{"<domain><genid/><genid/></domain>", false, true},
		{"<network/>", false, true},
	} {
		got, err := DomainHasGenID([]byte(c.xml))
		if got != c.want || (err != nil) != c.err {
			t.Errorf("%s: %v, %v; want %v, error %v", c.xml, got, err, c.want, c.err)
		}
	}
}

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
	"net"
	"net/netip"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// NetSpec is a libvirt network of the lab. An invalid Host means the host
// has no address on the network.
type NetSpec struct {
	Name, Bridge, MAC string
	NAT               bool
	Host              netip.Prefix
}

// Networks returns lab-mgmt, a NAT network on which the host is the
// gateway, and lab-media, an isolated network without a host address.
func (l Lab) Networks() []NetSpec {
	return []NetSpec{
		{Name: MgmtNetwork, Bridge: MgmtBridge, MAC: mac(0x4e, l.MgmtGateway), NAT: true,
			Host: netip.PrefixFrom(l.MgmtGateway, l.MgmtPrefix.Bits())},
		{Name: MediaNetwork, Bridge: MediaBridge, MAC: mac(0x4d, l.MediaPrefix.Addr().Next())},
	}
}

// attr is an element with attributes and text. Unset ones are left out;
// attributes are written in field order.
type attr struct {
	Name    string `xml:"name,attr,omitempty"`
	Type    string `xml:"type,attr,omitempty"`
	Mode    string `xml:"mode,attr,omitempty"`
	STP     string `xml:"stp,attr,omitempty"`
	Delay   string `xml:"delay,attr,omitempty"`
	Addr    string `xml:"address,attr,omitempty"`
	Mask    string `xml:"netmask,attr,omitempty"`
	Arch    string `xml:"arch,attr,omitempty"`
	Machine string `xml:"machine,attr,omitempty"`
	Unit    string `xml:"unit,attr,omitempty"`
	Place   string `xml:"placement,attr,omitempty"`
	Offset  string `xml:"offset,attr,omitempty"`
	Net     string `xml:"network,attr,omitempty"`
	File    string `xml:"file,attr,omitempty"`
	Append  string `xml:"append,attr,omitempty"`
	Dev     string `xml:"dev,attr,omitempty"`
	Bus     string `xml:"bus,attr,omitempty"`
	Port    string `xml:"port,attr,omitempty"`
	Cache   string `xml:"cache,attr,omitempty"`
	Text    string `xml:",chardata"`
}

// LabMeta is the lab element of a domain's or network's <metadata>. VM is
// empty for a network.
type LabMeta struct {
	VM, Build, Commit string
}

// labMeta is LabMeta in the MetadataNS namespace.
type labMeta struct {
	XMLName xml.Name `xml:"https://github.com/thc1006/dra-voip/lab lab"`
	VM      string   `xml:"vm,omitempty"`
	Build   string   `xml:"build"`
	Commit  string   `xml:"commit"`
}

var (
	buildIDChars = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	objectID     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// CheckBuildID refuses a build ID that is not 1 to 64 letters, digits, '.',
// '_' or '-' after a letter or digit, so that it is never empty, an option
// or a path part such as "..".
func CheckBuildID(id string) error {
	if !buildIDChars.MatchString(id) {
		return fmt.Errorf("build ID %q is not 1 to 64 letters, digits, '.', '_' or '-' after a letter or digit", id)
	}
	return nil
}

// checkMeta checks the build ID and the commit, a full SHA-256 object ID,
// that mark a lab resource.
func checkMeta(buildID, commit string) error {
	if err := CheckBuildID(buildID); err != nil {
		return err
	}
	if !objectID.MatchString(commit) {
		return fmt.Errorf("commit %q is not 64 lowercase hex digits", commit)
	}
	return nil
}

// NotLabError is returned for readable XML that carries no valid lab
// metadata: the resource is someone else's.
type NotLabError struct{ Reason string }

func (e *NotLabError) Error() string { return "not a lab resource: " + e.Reason }

// ParseLabMetadata reads the lab element in the <metadata> of virsh dumpxml
// or net-dumpxml output, whose root must be <domain> or <network>. Elements
// of other namespaces are ignored. The lab element must hold one build and
// one commit, and at most one vm, all in its namespace.
func ParseLabMetadata(data []byte) (LabMeta, error) {
	var x struct {
		XMLName  xml.Name
		Metadata []struct {
			Lab []struct {
				VM     []string `xml:"https://github.com/thc1006/dra-voip/lab vm"`
				Build  []string `xml:"https://github.com/thc1006/dra-voip/lab build"`
				Commit []string `xml:"https://github.com/thc1006/dra-voip/lab commit"`
			} `xml:"https://github.com/thc1006/dra-voip/lab lab"`
		} `xml:"metadata"`
	}
	if err := decodeRoot(data, &x); err != nil {
		return LabMeta{}, err
	}
	if r := x.XMLName; r.Space != "" || (r.Local != "domain" && r.Local != "network") {
		return LabMeta{}, fmt.Errorf("libvirt XML root is <%s>, want <domain> or <network>", r.Local)
	}
	if len(x.Metadata) != 1 || len(x.Metadata[0].Lab) != 1 {
		return LabMeta{}, &NotLabError{"no single lab element in one <metadata>"}
	}
	m := x.Metadata[0].Lab[0]
	if len(m.VM) > 1 || len(m.Build) != 1 || len(m.Commit) != 1 {
		return LabMeta{}, &NotLabError{fmt.Sprintf("lab element in %s has %d vm, %d build and %d commit elements, want at most one, one and one",
			MetadataNS, len(m.VM), len(m.Build), len(m.Commit))}
	}
	var vm string
	if len(m.VM) == 1 {
		vm = m.VM[0]
	}
	if err := checkMeta(m.Build[0], m.Commit[0]); err != nil {
		return LabMeta{}, &NotLabError{err.Error()}
	}
	return LabMeta{vm, m.Build[0], m.Commit[0]}, nil
}

// decodeRoot decodes the root element of libvirt XML into v. Only an XML
// declaration, comments, processing instructions and white space may come
// before or after it: encoding/xml would skip other text and stop at the
// end of the first element.
func decodeRoot(data []byte, v any) error {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var root *xml.StartElement
	for root == nil {
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("libvirt XML: %w", err)
		}
		if t, ok := tok.(xml.StartElement); ok {
			root = &t
		} else if err := outsideRoot(tok); err != nil {
			return err
		}
	}
	if err := dec.DecodeElement(v, root); err != nil {
		return fmt.Errorf("libvirt XML: %w", err)
	}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("libvirt XML: %w", err)
		}
		if err := outsideRoot(tok); err != nil {
			return err
		}
	}
}

func outsideRoot(tok xml.Token) error {
	switch t := tok.(type) {
	case xml.Comment, xml.ProcInst:
		return nil
	case xml.CharData:
		if len(bytes.TrimSpace(t)) == 0 {
			return nil
		}
		return errors.New("libvirt XML has text outside its root element")
	}
	return errors.New("libvirt XML has markup outside its root element")
}

type networkXML struct {
	XMLName  xml.Name `xml:"network"`
	Name     string   `xml:"name"`
	Metadata struct {
		Lab labMeta
	} `xml:"metadata"`
	Forward *attr `xml:"forward"`
	Bridge  attr  `xml:"bridge"`
	MAC     attr  `xml:"mac"`
	IP      *attr `xml:"ip"`
}

// NetworkXML returns the virsh net-define XML of n, marked with the build
// and commit. lab-mgmt has no DHCP; libvirt still runs dnsmasq on it, which
// the VMs use for DNS.
func NetworkXML(n NetSpec, buildID, commit string) ([]byte, error) {
	err := checkNetSpec(n)
	if err == nil {
		err = checkMeta(buildID, commit)
	}
	if err != nil {
		return nil, fmt.Errorf("lab network %s: %w", n.Name, err)
	}
	x := networkXML{
		Name:   n.Name,
		Bridge: attr{Name: n.Bridge, STP: "off", Delay: "0"},
		MAC:    attr{Addr: n.MAC},
	}
	x.Metadata.Lab = labMeta{Build: buildID, Commit: commit}
	if n.NAT {
		x.Forward = &attr{Mode: "nat"}
	}
	if n.Host.IsValid() {
		x.IP = &attr{Addr: n.Host.Addr().String(), Mask: net.IP(net.CIDRMask(n.Host.Bits(), 32)).String()}
	}
	return xml.MarshalIndent(x, "", "  ")
}

var qemuMAC = regexp.MustCompile(`^52:54:00(:[0-9a-f]{2}){3}$`)

// checkNetSpec refuses a network that teardown would not see as the lab's
// or that libvirt and the kernel would name or address otherwise.
func checkNetSpec(n NetSpec) error {
	if rest, ok := strings.CutPrefix(n.Name, DomainPrefix); !ok || rest == "" {
		return fmt.Errorf("name does not start with %s and a name", DomainPrefix)
	}
	if !ifName.MatchString(n.Bridge) {
		return fmt.Errorf("bridge name %q is not 1 to 15 lowercase letters, digits or -, with no - first", n.Bridge)
	}
	if !qemuMAC.MatchString(n.MAC) {
		return fmt.Errorf("MAC %q is not 52:54:00 and three lowercase hex bytes", n.MAC)
	}
	if n.Host.IsValid() && !n.Host.Addr().Is4() {
		return fmt.Errorf("host address %v is not IPv4", n.Host)
	}
	return nil
}

// DiskPath returns the path of VM vm's qcow2 disk.
func DiskPath(vm string) string { return path.Join(ImageDir, vm+".qcow2") }

// SeedPath returns the path of VM vm's cloud-init seed ISO.
func SeedPath(vm string) string { return path.Join(ImageDir, vm+"-seed.iso") }

// SerialPath returns the path of VM vm's serial log.
func SerialPath(vm string) string { return path.Join(ImageDir, vm+"-serial.log") }

// DomainInput is what DomainXML needs for one VM. Disk, Seed and SerialLog
// must be the VM's own DiskPath, SeedPath and SerialPath, as libvirt writes
// the serial log and QEMU the disk; the kernel and initrd must be
// vmlinuz-<version> and initrd.img-<version> in ImageDir/boot. DiskCache
// is the disk's cache mode, empty for QEMU's default.
type DomainInput struct {
	VM                                                VM
	Boot                                              Boot
	Disk, Seed, SerialLog, BuildID, Commit, DiskCache string
}

// DiskCacheUnsafe ignores the guest's flushes: a host crash can lose the
// VM disks' recent writes, which a rebuild makes again.
const DiskCacheUnsafe = "unsafe"

type diskXML struct {
	Type     string    `xml:"type,attr"`
	Device   string    `xml:"device,attr"`
	Driver   attr      `xml:"driver"`
	Source   attr      `xml:"source"`
	Target   attr      `xml:"target"`
	ReadOnly *struct{} `xml:"readonly"`
}

type nicXML struct {
	Type   string `xml:"type,attr"`
	MAC    attr   `xml:"mac"`
	Source attr   `xml:"source"`
	Target attr   `xml:"target"`
	Model  attr   `xml:"model"`
}

type domainXML struct {
	XMLName  xml.Name `xml:"domain"`
	Type     string   `xml:"type,attr"`
	Name     string   `xml:"name"`
	UUID     string   `xml:"uuid"`
	GenID    struct{} `xml:"genid"`
	Metadata struct {
		Lab labMeta
	} `xml:"metadata"`
	Memory  attr `xml:"memory"`
	Current attr `xml:"currentMemory"`
	VCPU    attr `xml:"vcpu"`
	OS      struct {
		Type    attr   `xml:"type"`
		Kernel  string `xml:"kernel"`
		Initrd  string `xml:"initrd,omitempty"`
		Cmdline string `xml:"cmdline"`
	} `xml:"os"`
	Features struct {
		ACPI struct{} `xml:"acpi"`
		APIC struct{} `xml:"apic"`
	} `xml:"features"`
	CPU      attr   `xml:"cpu"`
	Clock    attr   `xml:"clock"`
	Poweroff string `xml:"on_poweroff"`
	Reboot   string `xml:"on_reboot"`
	Crash    string `xml:"on_crash"`
	Devices  struct {
		Disks  []diskXML `xml:"disk"`
		NICs   []nicXML  `xml:"interface"`
		Serial struct {
			Type   string `xml:"type,attr"`
			Log    attr   `xml:"log"`
			Target attr   `xml:"target"`
		} `xml:"serial"`
		Console attr `xml:"console"`
	} `xml:"devices"`
}

// DomainXML returns the virsh define XML of a lab VM, marked with its build
// and commit: KVM on q35, the host's CPU, direct kernel boot without video,
// a virtio disk, the seed as a read-only SATA CD-ROM, one virtio NIC on each
// lab network with a fixed tap and a serial log rewritten at each start.
// ACPI lets virsh shutdown work. The domain has a fixed UUID and no
// autostart. Its empty <genid> makes libvirt add a VM generation ID, so
// the guest kernel reseeds its random numbers after a snapshot revert.
func DomainXML(in DomainInput) ([]byte, error) {
	v := in.VM
	uuid, err := VMUUID(v.Name)
	if err == nil {
		err = checkDomainInput(in)
	}
	if err != nil {
		return nil, fmt.Errorf("lab domain %s: %w", v.Name, err)
	}
	mem := strconv.Itoa(v.MemoryMiB)
	x := domainXML{
		Type:     "kvm",
		Name:     DomainName(v.Name),
		UUID:     uuid,
		Memory:   attr{Unit: "MiB", Text: mem},
		Current:  attr{Unit: "MiB", Text: mem},
		VCPU:     attr{Place: "static", Text: strconv.Itoa(v.VCPUs)},
		CPU:      attr{Mode: "host-passthrough"},
		Clock:    attr{Offset: "utc"},
		Poweroff: "destroy",
		Reboot:   "restart",
		Crash:    "destroy",
	}
	x.Metadata.Lab = labMeta{VM: v.Name, Build: in.BuildID, Commit: in.Commit}
	x.OS.Type = attr{Arch: "x86_64", Machine: "q35", Text: "hvm"}
	x.OS.Kernel, x.OS.Initrd, x.OS.Cmdline = in.Boot.Kernel, in.Boot.Initrd, in.Boot.Cmdline
	d := &x.Devices
	d.Disks = []diskXML{
		{Type: "file", Device: "disk", Driver: attr{Name: "qemu", Type: "qcow2", Cache: in.DiskCache},
			Source: attr{File: in.Disk}, Target: attr{Dev: "vda", Bus: "virtio"}},
		{Type: "file", Device: "cdrom", Driver: attr{Name: "qemu", Type: "raw"},
			Source: attr{File: in.Seed}, Target: attr{Dev: "sda", Bus: "sata"}, ReadOnly: &struct{}{}},
	}
	d.NICs = []nicXML{
		{Type: "network", MAC: attr{Addr: MgmtMAC(v)}, Source: attr{Net: MgmtNetwork},
			Target: attr{Dev: MgmtTap(v.Name)}, Model: attr{Type: "virtio"}},
		{Type: "network", MAC: attr{Addr: MediaMAC(v)}, Source: attr{Net: MediaNetwork},
			Target: attr{Dev: MediaTap(v.Name)}, Model: attr{Type: "virtio"}},
	}
	d.Serial.Type = "pty"
	d.Serial.Log = attr{File: in.SerialLog, Append: "off"}
	d.Serial.Target = attr{Port: "0"}
	d.Console = attr{Type: "pty"}
	return xml.MarshalIndent(x, "", "  ")
}

// DomainHasGenID reports whether domain XML has a <genid>, the VM
// generation ID device. More than one is an error.
func DomainHasGenID(data []byte) (bool, error) {
	var d struct {
		XMLName xml.Name `xml:"domain"`
		GenID   []string `xml:"genid"`
	}
	if err := decodeRoot(data, &d); err != nil {
		return false, fmt.Errorf("domain XML: %w", err)
	}
	if len(d.GenID) > 1 {
		return false, fmt.Errorf("domain XML has %d <genid> elements", len(d.GenID))
	}
	return len(d.GenID) == 1, nil
}

// checkDomainInput refuses a domain whose taps or MACs libvirt would make
// up, whose files lie outside ImageDir or would be cut or escaped on the
// way, or whose metadata ParseLabMetadata would not read back.
func checkDomainInput(in DomainInput) error {
	v := in.VM
	for _, tap := range []string{MgmtTap(v.Name), MediaTap(v.Name)} {
		if err := CheckTapName(tap); err != nil {
			return err
		}
	}
	if MgmtMAC(v) == "" || MediaMAC(v) == "" {
		return errors.New("no IPv4 lab-mgmt or primary lab-media address for a MAC")
	}
	if in.DiskCache != "" && in.DiskCache != DiskCacheUnsafe {
		return fmt.Errorf("disk cache %q is not %s or empty", in.DiskCache, DiskCacheUnsafe)
	}
	for _, p := range []struct{ what, path string }{
		{"disk", in.Disk}, {"seed", in.Seed}, {"kernel", in.Boot.Kernel}, {"initrd", in.Boot.Initrd}, {"serial log", in.SerialLog},
	} {
		if !strings.HasPrefix(p.path, ImageDir+"/") || p.path != filepath.Clean(p.path) ||
			strings.ContainsFunc(p.path, func(r rune) bool { return r <= ' ' || r > '~' }) {
			return fmt.Errorf("%s %q is not a clean path under %s, or has a space or anything but printable ASCII", p.what, p.path, ImageDir)
		}
	}
	for _, p := range []struct{ what, path, want string }{
		{"disk", in.Disk, DiskPath(v.Name)}, {"seed", in.Seed, SeedPath(v.Name)}, {"serial log", in.SerialLog, SerialPath(v.Name)},
	} {
		if p.path != p.want {
			return fmt.Errorf("%s %q is not %s", p.what, p.path, p.want)
		}
	}
	for _, p := range []struct{ what, path, prefix string }{
		{"kernel", in.Boot.Kernel, "vmlinuz-"}, {"initrd", in.Boot.Initrd, "initrd.img-"},
	} {
		if dir, file := path.Split(p.path); dir != ImageDir+"/boot/" || len(file) <= len(p.prefix) || !strings.HasPrefix(file, p.prefix) {
			return fmt.Errorf("%s %q is not %s/boot/%s<version>", p.what, p.path, ImageDir, p.prefix)
		}
	}
	c := in.Boot.Cmdline
	if strings.Trim(c, " ") == "" || strings.ContainsFunc(c, func(r rune) bool { return r < ' ' || r > '~' }) {
		return fmt.Errorf("kernel command line %q is blank or has anything but printable ASCII", c)
	}
	return checkMeta(in.BuildID, in.Commit)
}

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
	"cmp"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

// Role is what a lab VM runs.
type Role string

const (
	RoleControlPlane Role = "control-plane"
	RoleWorker       Role = "worker"
	RoleUA           Role = "ua"
)

// VM is one lab VM. Media[0] is the primary address of its lab-media NIC.
// Probed VMs run resp. Node is the VM's name in the cluster where that is
// not Name.
type VM struct {
	Name, Node                string
	Role                      Role
	VCPUs, MemoryMiB, DiskGiB int
	Mgmt                      netip.Addr
	Media                     []netip.Addr
	Probed                    bool
}

// Lab is the VMs of a lab, its lab-mgmt and lab-media networks, and the
// lab-media address of its injection point.
type Lab struct {
	VMs                     []VM
	MgmtPrefix, MediaPrefix netip.Prefix
	MgmtGateway             netip.Addr
	Injector                netip.Addr
}

// G0b is the five VM lab of stage G0b. Disk sizes are initial values.
func G0b() Lab {
	mgmt := func(last byte) netip.Addr { return netip.AddrFrom4([4]byte{10, 78, 0, last}) }
	media := func(last ...byte) []netip.Addr {
		var a []netip.Addr
		for _, b := range last {
			a = append(a, netip.AddrFrom4([4]byte{10, 77, 0, b}))
		}
		return a
	}
	return Lab{
		VMs: []VM{
			{Name: "cp", Role: RoleControlPlane, VCPUs: 4, MemoryMiB: 8192, DiskGiB: 20, Mgmt: mgmt(10), Media: media(10), Probed: true},
			{Name: "worker-a", Role: RoleWorker, VCPUs: 4, MemoryMiB: 6144, DiskGiB: 20, Mgmt: mgmt(11), Media: media(11), Probed: true},
			{Name: "worker-b", Role: RoleWorker, VCPUs: 4, MemoryMiB: 6144, DiskGiB: 20, Mgmt: mgmt(12), Media: media(12), Probed: true},
			{Name: "ua-1", Role: RoleUA, VCPUs: 2, MemoryMiB: 2048, DiskGiB: 10, Mgmt: mgmt(21), Media: media(21, 23), Probed: true},
			{Name: "ua-2", Role: RoleUA, VCPUs: 2, MemoryMiB: 2048, DiskGiB: 10, Mgmt: mgmt(22), Media: media(22, 24), Probed: true},
		},
		MgmtPrefix:  netip.PrefixFrom(mgmt(0), 24),
		MediaPrefix: netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 77, 0, 0}), 24),
		MgmtGateway: mgmt(1),
		Injector:    media(25)[0],
	}
}

// WorkerC is the VM that D13 adds as a new machine under the node name
// of an old worker. It is not one of G0b's five, so labctl's base
// snapshot, revert and check leave it out.
func WorkerC() VM {
	return VM{Name: "worker-c", Role: RoleWorker, VCPUs: 4, MemoryMiB: 6144, DiskGiB: 20,
		Mgmt: netip.AddrFrom4([4]byte{10, 78, 0, 13}), Media: []netip.Addr{netip.AddrFrom4([4]byte{10, 77, 0, 13})}, Probed: true}
}

// WithWorkerC is l once D13 has replaced worker-a: worker-c is Node
// worker-a in its place, and has its lab-media address too.
func (l Lab) WithWorkerC() Lab {
	l.VMs = slices.Clone(l.VMs)
	i := slices.IndexFunc(l.VMs, func(v VM) bool { return v.Name == "worker-a" })
	c := WorkerC()
	c.Node, c.Media = "worker-a", append(c.Media, l.VMs[i].Media...)
	l.VMs[i] = c
	return l
}

// VMNames are the names of every VM a lab may run: G0b's five and
// worker-c.
func VMNames() []string { return append(G0b().Names(), WorkerC().Name) }

// VM returns the VM with the given name.
func (l Lab) VM(name string) (VM, error) {
	for _, v := range l.VMs {
		if v.Name == name {
			return v, nil
		}
	}
	return VM{}, fmt.Errorf("no lab VM %q", name)
}

// NodeVM returns the VM that is Node node of the cluster.
func (l Lab) NodeVM(node string) (VM, error) {
	for _, v := range l.VMs {
		if cmp.Or(v.Node, v.Name) == node {
			return v, nil
		}
	}
	return VM{}, fmt.Errorf("no lab VM is Node %q", node)
}

// Names returns the VM names in a fixed order, whatever the call.
func (l Lab) Names() []string {
	var n []string
	for _, v := range l.VMs {
		n = append(n, v.Name)
	}
	return n
}

// StealHosts returns the machines whose steal time every run samples: the
// lab host, recorded by its role, and each VM.
func (l Lab) StealHosts() []string {
	return append([]string{"lab-host"}, l.Names()...)
}

// Names of lab objects on the host and in the cluster. A libvirt network
// and its Linux bridge are named apart, one to one.
const (
	DomainPrefix = "dravoip-lab-"
	MgmtNetwork  = DomainPrefix + "mgmt"
	MediaNetwork = DomainPrefix + "media"
	MgmtBridge   = "lab-mgmt"
	MediaBridge  = "lab-media"
	ImageDir     = "/var/lib/libvirt/images/dravoip-lab"
	SnapshotName = "dravoip-base"
	Namespace    = "dravoip-g0b"
	MetadataNS   = "https://github.com/thc1006/dra-voip/lab"
)

// DomainName returns the libvirt domain name of VM vm.
func DomainName(vm string) string { return DomainPrefix + vm }

// MgmtTap returns the name of VM vm's tap on lab-mgmt.
func MgmtTap(vm string) string { return "lg-" + vm }

// MediaTap returns the name of VM vm's tap on lab-media.
func MediaTap(vm string) string { return "lm-" + vm }

// MgmtMAC returns v's MAC on lab-mgmt: the QEMU prefix, 4e (78) and the
// last byte of v.Mgmt. It returns "" without an IPv4 address.
func MgmtMAC(v VM) string { return mac(0x4e, v.Mgmt) }

// MediaMAC is MgmtMAC for lab-media, 4d (77), and v.Media[0].
func MediaMAC(v VM) string {
	if len(v.Media) == 0 {
		return ""
	}
	return mac(0x4d, v.Media[0])
}

func mac(net byte, a netip.Addr) string {
	if !a.Is4() {
		return ""
	}
	return fmt.Sprintf("52:54:00:%02x:00:%02x", net, a.As4()[3])
}

// ifName is what lab bridge and tap names may be: lowercase letters,
// digits and -, at most 15 bytes, which is all the kernel takes, and no -
// first, so that the name never reads as an option in an argv.
var ifName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,14}$`)

// CheckTapName refuses a tap name that is not an ifName or that libvirt
// treats as its own: it ignores a target with a vnet, vif, macvtap or
// macvlan prefix and generates a name instead.
func CheckTapName(name string) error {
	if !ifName.MatchString(name) {
		return fmt.Errorf("tap name %q is not 1 to 15 lowercase letters, digits or -, with no - first", name)
	}
	for _, p := range []string{"vnet", "vif", "macvtap", "macvlan"} {
		if strings.HasPrefix(name, p) {
			return fmt.Errorf("tap name %q starts with %s, which libvirt reserves", name, p)
		}
	}
	return nil
}

// hostOf maps topology names to the VM that runs them, by its Node name.
var hostOf = map[string]string{
	"kamailio": "cp", "relay-1": "worker-a", "relay-2": "worker-b",
	"ua-a": "ua-1", "ua-c": "ua-1", "ua-b": "ua-2", "ua-d": "ua-2",
	"ua-e": "ua-1", "ua-g": "ua-1", "ua-f": "ua-2", "ua-h": "ua-2",
	"ua-i": "ua-1", "ua-j": "ua-2",
}

// HostOf returns the VM that runs the topology host topologyName, whose
// name may end with a relay's set, as g2.Relays names it.
func (l Lab) HostOf(topologyName string) (VM, error) {
	name, _, _ := strings.Cut(topologyName, "-set-")
	vm, ok := hostOf[name]
	if !ok {
		return VM{}, fmt.Errorf("no lab VM runs %q", topologyName)
	}
	return l.NodeVM(vm)
}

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
	"slices"
	"strings"
	"testing"
)

const img = ImageDir

// call splits a command line on spaces.
func call(line string) SudoCall { return SudoCall{Argv: strings.Split(line, " ")} }

func sudoTable() string {
	return LabTable(TableConfig{
		UATaps:   []Tap{{Name: "lm-ua-1", IP: netip.MustParseAddr("10.77.0.21")}, {Name: "lm-ua-2", IP: netip.MustParseAddr("10.77.0.22")}},
		ProbeTap: "lm-worker-a",
	})
}

func TestSudoAllowed(t *testing.T) {
	state := t.TempDir()
	calls := []SudoCall{
		call("nft -j list table bridge dravoip_lab"),
		call("nft -s list table bridge dravoip_lab"),
		call("nft delete table bridge dravoip_lab"),
		call("nft list tables"),
		call("nft -s list table ip libvirt_network"),
		call("nft -s list table ip6 libvirt_network"),
		call("nft -s list ruleset"),
		call("nft -j list ruleset"),
		call("iptables-save"),
		call("ip6tables-save"),
		call("install -d -m 0711 " + img),
		call("install -d -m 0711 " + img + "/boot"),
		call("rm -f -- " + img + "/cp.qcow2"),
		call("rm -f -- " + img + "/worker-b-seed.iso"),
		call("rm -f -- " + img + "/ua-2-serial.log"),
		call("rm -f -- " + img + "/ua-2-serial.log.3"),
		call("rm -f -- " + img + "/boot/vmlinuz-6.12.118+deb13-cloud-amd64"),
		call("rm -f -- " + img + "/boot/initrd.img-6.12.118+deb13-cloud-amd64"),
		call("rmdir -- " + img),
		call("rmdir -- " + img + "/boot"),
		call("sha256sum -- " + img + "/boot/vmlinuz-6.12.118+deb13-cloud-amd64"),
		call("sha256sum -- /etc/libvirt/qemu/dravoip-lab-cp.xml"),
		call("sha256sum -- /etc/libvirt/qemu/networks/dravoip-lab-mgmt.xml"),
		call("cat -- /sys/kernel/security/apparmor/profiles"),
		call("cat -- " + img + "/cp-serial.log"),
		call("cat -- " + img + "/cp-serial.log.1"),
		call("tcpdump -i lab-media --immediate-mode -s 0 -U -w -"),
		call("tcpdump -i lm-ua-1 --immediate-mode -s 0 -U -w -"),
		call("tcpdump -i lg-worker-b --immediate-mode -s 0 -U -w -"),
		{Argv: []string{"nft", "-f", "-"}, Stdin: []byte(sudoTable())},
		call("ls -1A -- " + img),
		call("ls -1A -- " + img + "/boot"),
		call("journalctl -n 1 -o json --output-fields=_BOOT_ID"),
		call("journalctl --cursor s=4f1c;i=2a;b=9e;m=1d;t=5f;x=77 -o json --output-fields=_BOOT_ID"),
		call("journalctl _TRANSPORT=kernel --after-cursor s=4f1c;i=2a -o json --output-fields=MESSAGE"),
		call("journalctl -u chrony --after-cursor s=4f1c;i=2a -o json --output-fields=MESSAGE"),
	}
	for _, c := range calls {
		got, err := Sudo(c, state)
		if err != nil {
			t.Errorf("%q: %v", c.Argv, err)
			continue
		}
		if !slices.Equal(got.Argv, append([]string{"sudo", "-n", "--"}, c.Argv...)) || string(got.Stdin) != string(c.Stdin) {
			t.Errorf("%q gave %q with stdin %q", c.Argv, got.Argv, got.Stdin)
		}
	}
}

func TestSudoRefused(t *testing.T) {
	state := t.TempDir()
	refused := []SudoCall{
		call("rm -rf /"),
		call("systemctl restart nftables"),
		call("cat /etc/shadow"),
		{Argv: []string{"sh", "-c", "nft list ruleset"}},
		call("kill -INT 1234"),
		call("qemu-img convert -f qcow2 -O raw " + img + "/cp.qcow2 /tmp/x"),
		call("qemu-img resize " + img + "/cp.qcow2 20G"),
		call("qemu-img info " + img + "/cp.qcow2"),
		call("tcpdump -i eth0 --immediate-mode -s 0 -U -w -"),
		call("tcpdump -i lm-other --immediate-mode -s 0 -U -w -"),
		call("tcpdump -i lm-ua-1 -s 0 -U -w -"),
		call("nft flush ruleset"),
		call("nft delete table inet host_firewall"),
		call("nft -f " + state + "/table.nft"),
		call("rm -f -- /var/lib/libvirt/images/base/x"),
		call("rm -f -- " + img + "/../x"),
		call("rm -f -- /var/lib/libvirt/images/dravoip-lab2/cp.qcow2"),
		call("rm -f -- " + img + "cp.qcow2"),
		call("ls -1A -- " + img + "boot"),
		call("rm -f -- " + img + "/./cp.qcow2"),
		call("rm -f -- " + img + "//cp.qcow2"),
		call("rm -f -- " + img + "/cp.qcow2/"),
		call("rm -f -- dravoip-lab/cp.qcow2"),
		call("rm -f " + img + "/cp.qcow2"),
		call("rm -f -- " + img + "/worker-c.qcow2"),
		call("rm -f -- " + img + "/cp-serial.log.10"),
		call("rm -f -- " + img + "/cp-serial.log.x"),
		{Argv: []string{"rm", "-f", "--", img + "/boot/vmlinuz-a b"}},
		call("rm -f -- " + img + "/boot/vmlinuz-x;y"),
		call("rm -f -- " + img + "/boot/vmlinuz-"),
		call("rm -f -- " + img + "/boot/other-6.12"),
		call("rmdir -- " + img + "/boot/x"),
		call("sha256sum -- /etc/shadow"),
		call("sha256sum -- /etc/libvirt/qemu/../shadow"),
		call("cat -- " + img + "/cp.qcow2"),
		call("install -d -m 0755 " + img),
		call("install -d -m 0711 /var/lib/libvirt/images"),
		{},
		{Argv: []string{"nft", "-f", "-"}},
		{Argv: []string{"nft", "-f", "-"}, Stdin: []byte("flush ruleset\n")},
		{Argv: []string{"nft", "-f", "-"}, Stdin: []byte(sudoTable() + "delete table inet host_firewall\n")},
		{Argv: []string{"nft", "-f", "-"}, Stdin: []byte(sudoTable() + "table bridge other {\n}\n")},
		{Argv: []string{"nft", "-f", "-"}, Stdin: []byte(strings.Replace(sudoTable(), "counter drop", "ct state new counter drop", 1))},
		{Argv: []string{"nft", "-f", "-"}, Stdin: []byte(strings.ReplaceAll(sudoTable(), "lm-ua-2", "lm-other"))},
		{Argv: []string{"nft", "-f", "-"}, Stdin: []byte(strings.ReplaceAll(sudoTable(), "lm-ua-2", "vnet0"))},
		call("ls -1 -- " + img),
		call("ls -1A " + img),
		call("ls -1A -- /etc"),
		call("journalctl -u ssh -o json --output-fields=MESSAGE"),
		call("journalctl -k --since 2026-12-06 -o json --output-fields=MESSAGE"),
		call("journalctl -n 1 -o json --output-fields=_BOOT_ID,_HOSTNAME"),
		{Argv: []string{"journalctl", "--cursor", "s=1 x", "-o", "json", "--output-fields=_BOOT_ID"}},
		call("journalctl --cursor s=1'x -o json --output-fields=_BOOT_ID"),
		call("journalctl _TRANSPORT=kernel --after-cursor s=1 -o json --output-fields=MESSAGE,_HOSTNAME"),
	}
	for _, c := range refused {
		if got, err := Sudo(c, state); err == nil {
			t.Errorf("%q was allowed as %q", c.Argv, got.Argv)
		}
	}
}

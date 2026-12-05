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
	"slices"
	"strings"
	"testing"
)

// call splits a command line on spaces.
func call(line string) SudoCall { return SudoCall{Argv: strings.Split(line, " ")} }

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
		call("cat -- /sys/kernel/security/apparmor/profiles"),
		call("tcpdump -i lab-media --immediate-mode -s 0 -U -w -"),
		call("tcpdump -i lm-ua-1 --immediate-mode -s 0 -U -w -"),
		call("tcpdump -i lg-worker-b --immediate-mode -s 0 -U -w -"),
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
		call("qemu-img convert -f qcow2 -O raw /var/lib/libvirt/images/dravoip-lab/cp.qcow2 /tmp/x"),
		call("qemu-img resize /var/lib/libvirt/images/dravoip-lab/cp.qcow2 20G"),
		call("qemu-img info /var/lib/libvirt/images/dravoip-lab/cp.qcow2"),
		call("tcpdump -i eth0 --immediate-mode -s 0 -U -w -"),
		call("tcpdump -i lm-other --immediate-mode -s 0 -U -w -"),
		call("tcpdump -i lm-ua-1 -s 0 -U -w -"),
		call("nft flush ruleset"),
		call("nft delete table inet host_firewall"),
		call("nft -f " + state + "/table.nft"),
		{},
	}
	for _, c := range refused {
		if got, err := Sudo(c, state); err == nil {
			t.Errorf("%q was allowed as %q", c.Argv, got.Argv)
		}
	}
}

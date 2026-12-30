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
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/topology"
)

const img = ImageDir

// call splits a command line on spaces.
func call(line string) SudoCall { return SudoCall{Argv: strings.Split(line, " ")} }

func sudoTable() string {
	return LabTable(TableConfig{
		UATaps:   []Tap{{Name: "lm-ua-1", IPs: []netip.Addr{netip.MustParseAddr("10.77.0.21")}}, {Name: "lm-ua-2", IPs: []netip.Addr{netip.MustParseAddr("10.77.0.22")}}},
		ProbeTap: "lm-worker-a",
	})
}

// stateFile makes a regular file in a new state directory.
func stateFile(t *testing.T) (state, file string) {
	t.Helper()
	state = t.TempDir()
	file = filepath.Join(state, "work", "cp.qcow2")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	return state, file
}

// beside makes the running lab tool /opt/lab/bin/g0run.
func beside(t *testing.T) {
	old := executable
	executable = func() (string, error) { return "/opt/lab/bin/g0run", nil }
	t.Cleanup(func() { executable = old })
}

func TestSudoAllowed(t *testing.T) {
	beside(t)
	state, src := stateFile(t)
	boot := filepath.Join(state, "work", "vmlinuz")
	if err := os.WriteFile(boot, []byte("kernel"), 0o600); err != nil {
		t.Fatal(err)
	}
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
		call("rm -f -- " + img + "/worker-c.qcow2"),
		call("cat -- " + img + "/worker-c-serial.log.2"),
		call("tcpdump -i lm-worker-c --immediate-mode -B 16384 -s 0 -U -w -"),
		call("install -m 0600 -o root -g root " + src + " " + img + "/worker-c-seed.iso"),
		call("rm -f -- /etc/apparmor.d/libvirt/libvirt-d53e25a8-fc83-5525-bf5a-1a69f1c9fc22.files"),
		call("rm -f -- /etc/apparmor.d/libvirt/libvirt-7cff7bb0-4e0f-5685-84ed-838df2b627c7.files"),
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
		call("/opt/lab/bin/nftclock -netlink"),
		call("tcpdump --version"),
		call("tcpdump -i lab-media --immediate-mode -B 16384 -s 0 -U -w -"),
		call("tcpdump -i lm-ua-1 --immediate-mode -B 16384 -s 0 -U -w -"),
		call("tcpdump -i lg-worker-b --immediate-mode -B 16384 -s 0 -U -w -"),
		call("tcpdump -i lm-injector --immediate-mode -B 16384 -s 0 -U -w -"),
		{Argv: []string{"nft", "-f", "-"}, Stdin: []byte(sudoTable())},
		call("install -m 0600 -o root -g root " + src + " " + img + "/cp.qcow2"),
		call("install -m 0600 -o root -g root " + src + " " + img + "/ua-1-seed.iso"),
		call("install -m 0644 -o root -g root " + boot + " " + img + "/boot/vmlinuz-6.12.118+deb13-cloud-amd64"),
		call("install -m 0644 -o root -g root " + boot + " " + img + "/boot/initrd.img-6.12.118+deb13-cloud-amd64"),
		call("ls -1A -- " + img),
		call("ls -1A -- " + img + "/boot"),
		call("journalctl -n 1 -o json --output-fields=_BOOT_ID"),
		call("journalctl --cursor s=4f1c;i=2a;b=9e;m=1d;t=5f;x=77 -o json --output-fields=_BOOT_ID"),
		call("journalctl _TRANSPORT=kernel --after-cursor s=4f1c;i=2a -o json --output-fields=MESSAGE"),
		call("journalctl -u chrony --after-cursor s=4f1c;i=2a -o json --output-fields=MESSAGE"),
		call("tc qdisc replace dev lm-ua-2 root handle 1: htb"),
		call("tc class add dev lm-ua-2 parent 1: classid 1:2 htb rate 1gbit"),
		call("tc qdisc add dev lm-ua-2 parent 1:2 handle 20: netem limit 1000 delay 150ms 140ms"),
		call("tc filter add dev lm-ua-1 parent 1: protocol ip prio 1 u32 match ip src 10.77.0.11/32 match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 4000 0xfffe flowid 1:2"),
		call("tc filter add dev lm-ua-1 parent 1: protocol ip prio 1 u32 match ip src 10.77.0.12/32 match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 40000 0xc000 flowid 1:2"),
		call("tc filter add dev lm-ua-1 parent 1: protocol ip prio 1 u32 match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 4100 0xfffe flowid 1:2"),
		call("tc -s -j qdisc show dev lm-ua-1"),
		call("tc -s -j filter show dev lm-ua-2"),
		call("tc qdisc replace dev lm-ua-1 root handle 0: noqueue"),
		call("install -d -m 0755 /run/netns"),
		call("ip netns add dravoip-lab-injector"),
		call("ip link add lm-injector type veth peer name media0 address 52:54:00:4d:00:19 netns dravoip-lab-injector"),
		call("ip -n dravoip-lab-injector addr add 10.77.0.25/24 dev media0"),
		call("ip -n dravoip-lab-injector link set media0 up"),
		call("ip link set lm-injector master lab-media up"),
		call("ip link delete lm-injector"),
		call("ip netns delete dravoip-lab-injector"),
		call("ip netns exec dravoip-lab-injector /opt/lab/bin/injector mark -from 10.77.0.25 -to 10.77.0.11:9 -run r -when before"),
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

// The netem filter the allowlist takes is for the UAs' RTP port.
func TestUARTPPort(t *testing.T) {
	for _, ua := range topology.G0b().UAs {
		if ua.RTPPort != uaRTPPort {
			t.Errorf("%s has RTP port %d, but the allowlist takes %d", ua.Name, ua.RTPPort, uaRTPPort)
		}
	}
}

func TestSudoRefused(t *testing.T) {
	beside(t)
	state := t.TempDir()
	refused := []SudoCall{
		call("/tmp/nftclock -netlink"),
		call("nftclock -netlink"),
		call("/opt/lab/bin/nftclock -netlink -a"),
		call("/opt/lab/bin/nftclock -a -nft /usr/sbin/nft"),
		call("rm -rf /"),
		call("ip netns exec dravoip-lab-injector /tmp/injector mark"),
		call("ip netns exec dravoip-lab-injector sh -c id"),
		call("ip netns exec dravoip-lab-injector"),
		call("ip netns exec other /opt/lab/bin/injector mark"),
		call("ip netns delete other"),
		call("ip link delete lm-ua-1"),
		call("ip -n dravoip-lab-injector addr add 10.77.0.22/24 dev media0"),
		call("ip link set lm-injector master lab-mgmt up"),
		call("systemctl restart nftables"),
		call("cat /etc/shadow"),
		{Argv: []string{"sh", "-c", "nft list ruleset"}},
		call("kill -INT 1234"),
		call("qemu-img convert -f qcow2 -O raw " + img + "/cp.qcow2 /tmp/x"),
		call("qemu-img resize " + img + "/cp.qcow2 20G"),
		call("qemu-img info " + img + "/cp.qcow2"),
		call("tcpdump -i eth0 --immediate-mode -B 16384 -s 0 -U -w -"),
		call("tcpdump -i lm-other --immediate-mode -B 16384 -s 0 -U -w -"),
		call("tcpdump -i lm-ua-1 -s 0 -U -w -"),
		call("tcpdump -i lm-ua-1 --immediate-mode -s 0 -U -w -"),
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
		call("rm -f -- " + img + "/worker-d.qcow2"),
		call("tcpdump -i lm-worker-d --immediate-mode -B 16384 -s 0 -U -w -"),
		call("rm -f -- " + img + "/cp-serial.log.10"),
		call("rm -f -- /etc/apparmor.d/libvirt/libvirt-d53e25a8-fc83-5525-bf5a-1a69f1c9fc22"),
		call("rm -f -- /etc/apparmor.d/libvirt/libvirt-11111111-2222-5333-8444-555555555555.files"),
		call("rm -f -- /etc/apparmor.d/libvirt/libvirt-d53e25a8-fc83-5525-bf5a-1a69f1c9fc22/../x.files"),
		call("rm -f -- /etc/apparmor.d/libvirt//libvirt-d53e25a8-fc83-5525-bf5a-1a69f1c9fc22.files"),
		call("rm -f -- /etc/apparmor.d/libvirt/libvirt-d53e25a8-fc83-5525-bf5a-1a69f1c9fc22.files/"),
		call("rm -f -- /etc/apparmor.d/libvirt/libvirt-d53e25a8-fc83-5525-bf5a-1a69f1c9fc22.files/../../../shadow"),
		call("rm -f -- /tmp/libvirt-d53e25a8-fc83-5525-bf5a-1a69f1c9fc22.files"),
		call("rm -f -- /etc/apparmor.d/libvirt/libvirt-d53e25a8-fc83-5525-bf5a-1a69f1c9fc22.files /etc/shadow"),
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
		call("tc qdisc replace dev lm-worker-a root handle 1: htb"),
		call("tc qdisc add dev lm-ua-2 root handle 1: htb"),
		call("tc qdisc del dev lm-ua-1 root"),
		call("tc qdisc replace dev lab-media root handle 0: noqueue"),
		call("tc qdisc add dev lab-media root handle 1: htb"),
		call("tc qdisc del dev lab-media root"),
		call("tc qdisc del dev lm-ua-3 root"),
		call("tc qdisc del dev lm-ua-1"),
		call("tc qdisc add dev lm-ua-2 root netem delay 150ms 140ms"),
		call("tc qdisc add dev lm-ua-2 parent 1:2 handle 20: netem limit 1000 delay 150ms 140ms distribution normal"),
		call("tc qdisc add dev lm-ua-2 parent 1:2 handle 20: netem limit 1000 delay 150ms 140ms loss 50%"),
		call("tc filter add dev lm-ua-1 parent 1: protocol ip prio 1 u32 match ip src 10.0.0.1/32 match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 4000 0xfffe flowid 1:2"),
		call("tc filter add dev lm-ua-1 parent 1: protocol ip prio 1 u32 match ip src 10.77.0.0/24 match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 4000 0xfffe flowid 1:2"),
		call("tc filter add dev lm-ua-1 parent 1: protocol ip prio 1 u32 match ip src 10.77.0.11/32 match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 4000 0x0000 flowid 1:2"),
		call("tc filter add dev lm-ua-1 parent 1: protocol ip prio 1 u32 match ip src 10.77.0.11/32 match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 4002 0xfffe flowid 1:2"),
		call("tc filter add dev lm-ua-1 parent 1: protocol ip prio 1 u32 match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 40000 0xc000 flowid 1:2"),
		call("tc filter add dev lm-ua-1 parent 1: protocol ip prio 1 u32 match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 4102 0xfffe flowid 1:2"),
		call("tc filter add dev lm-ua-1 parent 1: protocol ip prio 1 u32 match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 4100 0xc000 flowid 1:2"),
		call("tc filter add dev lm-ua-1 parent 1: protocol ip prio 1 u32 match ip src 10.77.0.11/32 match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 4100 0xfffe flowid 1:2"),
		call("tc filter add dev lm-ua-1 parent 1: protocol ip prio 1 u32 match ip src 10.77.0.12/32 match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 4000 0xc000 flowid 1:2"),
		call("tc filter add dev lm-ua-1 parent 1: protocol ip prio 1 u32 match ip src 10.77.0.12/32 match ip dst 10.77.0.21/32 match ip dport 40000 0xc000 flowid 1:2"),
		call("tc filter add dev lm-ua-1 parent 1: protocol ip prio 1 u32 match ip src 10.77.0.12/32 match ip dst 10.77.0.21/32 match ip protocol 1 0xff match ip dport 40000 0xc000 flowid 1:2"),
		call("tc -s -j qdisc show dev lm-ua-1 extra"),
		call("tc qdisc show"),
		call("tc qdisc del dev"),
	}
	for _, c := range refused {
		if got, err := Sudo(c, state); err == nil {
			t.Errorf("%q was allowed as %q", c.Argv, got.Argv)
		}
	}
}

func TestSudoInstall(t *testing.T) {
	state, src := stateFile(t)
	dst := img + "/cp.qcow2"
	install := func(mode, src, dst string) SudoCall {
		return SudoCall{Argv: []string{"install", "-m", mode, "-o", "root", "-g", "root", src, dst}}
	}
	link := filepath.Join(state, "work", "link.qcow2")
	if err := os.Symlink(src, link); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(state, "linked")
	if err := os.Symlink(filepath.Join(state, "work"), linkDir); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "cp.qcow2")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]SudoCall{
		"0644 disk":        install("0644", src, dst),
		"0644 seed":        install("0644", src, img+"/cp-seed.iso"),
		"0600 kernel":      install("0600", src, img+"/boot/vmlinuz-6.12.118+deb13-cloud-amd64"),
		"destination out":  install("0600", src, "/var/lib/libvirt/images/cp.qcow2"),
		"serial log":       install("0600", src, img+"/cp-serial.log"),
		"source out":       install("0600", other, dst),
		"source symlink":   install("0600", link, dst),
		"parent symlink":   install("0600", filepath.Join(linkDir, "cp.qcow2"), dst),
		"source directory": install("0600", filepath.Join(state, "work"), dst),
		"missing source":   install("0600", filepath.Join(state, "work", "none"), dst),
		"relative state":   {Argv: install("0600", src, dst).Argv},
		"no -o root":       {Argv: []string{"install", "-m", "0600", "-o", "nobody", "-g", "root", src, dst}},
	} {
		dir := state
		if name == "relative state" {
			dir = "state"
		}
		if got, err := Sudo(c, dir); err == nil {
			t.Errorf("%s: %q was allowed as %q", name, c.Argv, got.Argv)
		}
	}
	saved := fileUID
	defer func() { fileUID = saved }()
	fileUID = func(os.FileInfo) uint32 { return 0 }
	if _, err := Sudo(install("0600", src, dst), state); err == nil || !strings.Contains(err.Error(), "uid 0") {
		t.Errorf("a source owned by root: %v", err)
	}
}

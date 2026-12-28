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
	"fmt"
	"net/netip"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestG0bInventory(t *testing.T) {
	l := G0b()
	want := []string{
		"cp control-plane 4 8192 20 10.78.0.10 [10.77.0.10] true",
		"worker-a worker 4 6144 20 10.78.0.11 [10.77.0.11] true",
		"worker-b worker 4 6144 20 10.78.0.12 [10.77.0.12] true",
		"ua-1 ua 2 2048 10 10.78.0.21 [10.77.0.21 10.77.0.23] true",
		"ua-2 ua 2 2048 10 10.78.0.22 [10.77.0.22 10.77.0.24] true",
	}
	if len(l.VMs) != len(want) {
		t.Fatalf("%d VMs, want %d", len(l.VMs), len(want))
	}
	for i, v := range l.VMs {
		got := fmt.Sprint(v.Name, " ", v.Role, " ", v.VCPUs, v.MemoryMiB, v.DiskGiB, " ", v.Mgmt, " ", v.Media, " ", v.Probed)
		if got != want[i] {
			t.Errorf("VMs[%d] = %s, want %s", i, got, want[i])
		}
	}
	if l.MgmtPrefix != netip.MustParsePrefix("10.78.0.0/24") || l.MediaPrefix != netip.MustParsePrefix("10.77.0.0/24") ||
		l.MgmtGateway != netip.MustParseAddr("10.78.0.1") {
		t.Errorf("networks %v %v gateway %v", l.MgmtPrefix, l.MediaPrefix, l.MgmtGateway)
	}
	if v, err := l.VM("ua-2"); err != nil || v.Name != "ua-2" {
		t.Errorf(`VM("ua-2") = %s, %v`, v.Name, err)
	}
	if _, err := l.VM("worker-c"); err == nil {
		t.Error(`VM("worker-c") did not fail`)
	}
}

func TestG0bTotals(t *testing.T) {
	var cpu, mib int
	for _, v := range G0b().VMs {
		cpu += v.VCPUs
		mib += v.MemoryMiB
	}
	if cpu != 16 || mib != 24576 {
		t.Errorf("%d vCPUs and %d MiB, want 16 and 24576", cpu, mib)
	}
}

func TestUUIDsAreFixed(t *testing.T) {
	for _, v := range G0b().VMs {
		got, err := VMUUID(v.Name)
		if want, ok := vmUUIDs[v.Name]; err != nil || !ok || got != want {
			t.Errorf("VMUUID(%q) = %q, %v; want %q", v.Name, got, err, want)
		}
	}
}

func TestMachineSets(t *testing.T) {
	l := G0b()
	names := []string{"cp", "worker-a", "worker-b", "ua-1", "ua-2"}
	if got := l.Names(); !slices.Equal(got, names) {
		t.Errorf("Names() = %q, want %q", got, names)
	}
	steal := append([]string{"lab-host"}, names...)
	got := l.StealHosts()
	if !slices.Equal(got, steal) {
		t.Errorf("StealHosts() = %q, want %q", got, steal)
	}
	got[0] = "changed"
	if again := l.StealHosts(); !slices.Equal(again, steal) {
		t.Errorf("StealHosts() after a caller's change = %q", again)
	}
}

func TestNames(t *testing.T) {
	ua1, err := G0b().VM("ua-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ got, want string }{
		{DomainName("worker-a"), "dravoip-lab-worker-a"},
		{DomainPrefix, "dravoip-lab-"},
		{MgmtTap("worker-a"), "lg-worker-a"},
		{MediaTap("worker-a"), "lm-worker-a"},
		{MgmtMAC(ua1), "52:54:00:4e:00:15"},
		{MediaMAC(ua1), "52:54:00:4d:00:15"},
		{MgmtNetwork, "dravoip-lab-mgmt"},
		{MediaNetwork, "dravoip-lab-media"},
		{MgmtBridge, "lab-mgmt"},
		{MediaBridge, "lab-media"},
		{ImageDir, "/var/lib/libvirt/images/dravoip-lab"},
		{SnapshotName, "dravoip-base"},
		{Namespace, "dravoip-g0b"},
		{MetadataNS, "https://github.com/thc1006/dra-voip/lab"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
	for _, v := range G0b().VMs {
		if m := MgmtMAC(v); m[len(m)-2:] != fmt.Sprintf("%02x", v.Mgmt.As4()[3]) {
			t.Errorf("%s lab-mgmt MAC %s, address %v", v.Name, m, v.Mgmt)
		}
		if m := MediaMAC(v); m[len(m)-2:] != fmt.Sprintf("%02x", v.Media[0].As4()[3]) {
			t.Errorf("%s lab-media MAC %s, address %v", v.Name, m, v.Media[0])
		}
	}
}

func TestCheckTapName(t *testing.T) {
	for _, bad := range []string{"", "lm-0123456789abc", "vnet0", "vif1", "macvtap0", "macvlan0",
		"Lm-cp", "lm_cp", "lm.cp", "lm cp", "lm/cp", "lm-cp\n", "-x", "--", "-i"} {
		if err := CheckTapName(bad); err == nil {
			t.Errorf("CheckTapName(%q) did not fail", bad)
		}
	}
	good := []string{"lm-worker-a", "lm-0123456789ab"}
	for _, n := range G0b().Names() {
		good = append(good, MgmtTap(n), MediaTap(n))
	}
	for _, n := range good {
		if err := CheckTapName(n); err != nil {
			t.Errorf("CheckTapName(%q): %v", n, err)
		}
	}
}

func TestHostOf(t *testing.T) {
	l := G0b()
	for name, vm := range map[string]string{
		"kamailio": "cp", "relay-1": "worker-a", "relay-2": "worker-b",
		"ua-a": "ua-1", "ua-c": "ua-1", "ua-b": "ua-2", "ua-d": "ua-2", "relay-1-set-1101": "worker-a",
		"ua-e": "ua-1", "ua-g": "ua-1", "ua-f": "ua-2", "ua-h": "ua-2",
		"ua-i": "ua-1", "ua-j": "ua-2",
	} {
		if v, err := l.HostOf(name); err != nil || v.Name != vm {
			t.Errorf("HostOf(%q) = %s, %v; want %s", name, v.Name, err, vm)
		}
	}
	for _, name := range []string{"ua-k", "injector", "relay-3-set-1101"} {
		if v, err := l.HostOf(name); err == nil {
			t.Errorf("HostOf(%q) = %s, want an error", name, v.Name)
		}
	}
}

func TestWithWorkerC(t *testing.T) {
	g := G0b()
	l := g.WithWorkerC()
	if got, want := l.Names(), []string{"cp", "worker-c", "worker-b", "ua-1", "ua-2"}; !slices.Equal(got, want) {
		t.Errorf("VMs %q, want %q", got, want)
	}
	v, err := l.HostOf("relay-1")
	if got := fmt.Sprint(v.Name, " ", v.Node, " ", v.Mgmt, " ", v.Media, " ", v.Probed); err != nil || got != "worker-c worker-a 10.78.0.13 [10.77.0.13 10.77.0.11] true" {
		t.Errorf("relay-1 on %s, %v; want worker-c as Node worker-a", got, err)
	}
	if n, err := l.NodeVM("worker-c"); err == nil {
		t.Errorf("NodeVM(worker-c) = %s, want an error", n.Name)
	}
	if got := g.Names(); !slices.Contains(got, "worker-a") {
		t.Errorf("G0b's VMs are %q after WithWorkerC", got)
	}
}

func TestG0bMatchesLab(t *testing.T) {
	g, l := topology.G0b(), G0b()
	hosts := []topology.Host{g.Kamailio}
	for _, r := range g.Relays {
		hosts = append(hosts, r.Host)
	}
	for _, u := range g.UAs {
		hosts = append(hosts, u.Host)
	}
	for _, h := range hosts {
		v, err := l.HostOf(h.Name)
		if err != nil || !slices.Contains(v.Media, h.IP) {
			t.Errorf("%s %v on %s %v: %v", h.Name, h.IP, v.Name, v.Media, err)
		}
	}
	if g.Injector.IP != l.Injector || !l.MediaPrefix.Contains(l.Injector) {
		t.Errorf("the injector is at %v, the injection point at %v", g.Injector.IP, l.Injector)
	}
	for _, v := range l.VMs {
		if slices.Contains(v.Media, l.Injector) {
			t.Errorf("%s has the injection point's address %v", v.Name, l.Injector)
		}
	}
}

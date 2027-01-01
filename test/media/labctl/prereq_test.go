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
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/lab"
)

var testNow = time.Date(2026, 12, 7, 8, 42, 1, 0, time.UTC)

// upEnv is h's Env with a fixed clock and sleeps that only advance it.
func upEnv(h *fakeHost) Env {
	e := h.env()
	now := testNow
	e.Now = func() time.Time { return now }
	e.Sleep = func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }
	return e
}

func TestReadHostState(t *testing.T) {
	h := newFakeHost(t)
	_, mounts := newHostReads(t, h)
	e := upEnv(h)
	mounts[e.StateDir] = fakeMount{dev: 2, avail: 30 * gib, inodes: 900}
	s, raw, err := ReadHostState(context.Background(), e, "before:prereq")
	if err != nil {
		t.Fatal(err)
	}
	if s.Phase != "before:prereq" || !s.At.Equal(testNow) || s.Libvirt != "11.3.0" || s.QEMU != "10.0.13" ||
		s.IPv4Forward != 1 || s.MemAvailableKiB != 41943040 || s.Kernel.Release != "6.12.88+deb13-amd64" ||
		strings.Join(s.AptHolds, ",") != "kubeadm,kubectl,kubelet" || s.TableCount != 3 {
		t.Errorf("host state %+v", s)
	}
	if !s.Bridge.BrNetfilterLoaded || s.Bridge.Global == nil || *s.Bridge.Global != (bridgenf.Flags{}) || s.Bridge.BridgeCtRules {
		t.Errorf("bridge state %+v", s.Bridge)
	}
	if len(s.Free) != 2 || strings.Join(s.Free[0].Roles, ",") != "image,evidence" || s.Free[1].AvailKiB != 30*gib || s.Free[1].InodesFree != 900 {
		t.Errorf("free space %+v", s.Free)
	}
	for _, sum := range []string{s.TablesSHA256, s.RulesetSHA256, s.IPRuleSHA256, s.Table52SHA256} {
		if len(sum) != 64 {
			t.Errorf("hash %q", sum)
		}
	}
	if s.Table52SHA256 != sha256Hex(string(raw.Table52)) || len(raw.Ruleset) == 0 || len(raw.IPRule) == 0 {
		t.Errorf("raw %+v", raw)
	}
	var etc etcBaseline
	if err := json.Unmarshal(raw.EtcBaseline, &etc); err != nil || etc.AppArmor["TEMPLATE.qemu"] == "" || etc.Qemu["networks/default.xml"] == "" {
		t.Errorf("etc baseline %s: %v", raw.EtcBaseline, err)
	}
	if _, raw, _ := ReadHostState(context.Background(), e, "after:disks"); raw.EtcBaseline != nil {
		t.Errorf("after:disks lists /etc: %s", raw.EtcBaseline)
	}
	if left, err := os.ReadDir(e.StateDir); err != nil || len(left) != 0 {
		t.Errorf("state directory holds %v, %v", left, err)
	}
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changed the host: %q", c)
	}
}

func TestReadHostStateKeepsTableNamesOut(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	h.tables = append(h.tables, "table inet someone_else")
	e := upEnv(h)
	s, raw, err := ReadHostState(context.Background(), e, "before:prereq")
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "someone_else") || s.TableCount != 4 || s.TablesSHA256 != sha256Hex(string(raw.Tables)) {
		t.Errorf("host state %s", b)
	}
	a, err := NewAttempt(e.StateDir, "lab-20261207T084201Z-e324", raw)
	if err != nil {
		t.Fatal(err)
	}
	list, err := os.ReadFile(filepath.Join(a.dir(), "host", "tables-before-prereq.txt"))
	if err != nil || !strings.Contains(string(list), "table inet someone_else\n") {
		t.Errorf("table list %q: %v", list, err)
	}
}

func TestReadHostStateLabBridges(t *testing.T) {
	h := newFakeHost(t)
	root, _ := newHostReads(t, h)
	setFile(root, "sys/class/net/lab-mgmt/type", "1\n")
	h.out["ip -d -j link show lab-mgmt"] = `[{"ifname":"lab-mgmt","linkinfo":{"info_kind":"bridge","info_data":{"nf_call_iptables":1,"nf_call_ip6tables":0,"nf_call_arptables":0}}}]`
	h.out[sudoKey("nft", "-j", "list", "ruleset")] = bridgeCtJSON
	s, _, err := ReadHostState(context.Background(), upEnv(h), "after:networks")
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := s.Bridge.Bridges["lab-mgmt"]; !ok || f.IPTables != 1 || len(s.Bridge.Bridges) != 1 || !s.Bridge.BridgeCtRules {
		t.Errorf("bridge state %+v", s.Bridge)
	}
}

func TestReadHostStateFails(t *testing.T) {
	for name, change := range map[string]func(*fakeHost){
		"virsh version":     func(h *fakeHost) { h.out[virshKey("version")] = "Using library: libvirt 11.3.0\n" },
		"ip rule fails":     func(h *fakeHost) { delete(h.out, "ip rule"); h.fail["ip rule"] = errExit },
		"tables unreadable": func(h *fakeHost) { h.tables = []string{"tables: none"} },
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			newHostReads(t, h)
			change(h)
			if _, _, err := ReadHostState(context.Background(), upEnv(h), "before:prereq"); err == nil {
				t.Error("no error")
			}
		})
	}
}

func TestPrereqPass(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	s, raw, err := prereq(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	v := reflect.ValueOf(s)
	for i := range v.NumField() {
		if v.Field(i).IsZero() && v.Type().Field(i).Name != "Kernel" {
			t.Errorf("HostState.%s is empty", v.Type().Field(i).Name)
		}
	}
	if raw.Phase != prereqPhase || len(raw.EtcBaseline) == 0 {
		t.Errorf("raw %+v", raw)
	}
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changed the host: %q", c)
	}
}

func TestPrereqReferenceClock(t *testing.T) {
	// A lab host that is a VM may follow its hypervisor's PTP device.
	h := newFakeHost(t)
	newHostReads(t, h)
	h.out["chronyc -c sources"] = "#,*,PHC0,0,2,377,2,0.000000001,0.000000001,0.000000114\n" +
		"^,?,192.0.2.7,2,6,377,17,0.000652,0.000652,0.004\n"
	if _, _, err := prereq(context.Background(), upEnv(h)); err != nil {
		t.Error(err)
	}
}

// wantRefused runs prereq and wants an error with reason.
func wantRefused(t *testing.T, h *fakeHost, e Env, reason string) {
	t.Helper()
	_, _, err := prereq(context.Background(), e)
	if err == nil || !strings.Contains(err.Error(), reason) {
		t.Errorf("prereq: %v, want %s", err, reason)
	}
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changed the host: %q", c)
	}
}

func TestPrereqRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*fakeHost, fstest.MapFS, Env)
		reason string
	}{
		"libvirt 12.9.0": {func(h *fakeHost, _ fstest.MapFS, _ Env) {
			h.out[virshKey("version")] = strings.ReplaceAll(virshVersion, "libvirt 11.3.0", "libvirt 12.9.0")
		}, "precondition/libvirt:"},
		"firewall backend commented": {func(_ *fakeHost, r fstest.MapFS, _ Env) {
			setFile(r, "etc/libvirt/network.conf", "#firewall_backend = \"nftables\"\n")
		}, "precondition/firewall-backend"},
		"firewall backend set to iptables first": {func(_ *fakeHost, r fstest.MapFS, _ Env) {
			setFile(r, "etc/libvirt/network.conf", "firewall_backend = \"iptables\"\nfirewall_backend = \"nftables\"\n")
		}, "precondition/firewall-backend"},
		"bridge-nf-call-iptables 1": {func(_ *fakeHost, r fstest.MapFS, _ Env) {
			setFile(r, "proc/sys/net/bridge/bridge-nf-call-iptables", "1\n")
		}, "precondition/bridge-netfilter"},
		"ct in the bridge family": {func(h *fakeHost, _ fstest.MapFS, _ Env) {
			h.out[sudoKey("nft", "-j", "list", "ruleset")] = bridgeCtJSON
		}, "precondition/bridge-netfilter"},
		"taint 4096": {func(_ *fakeHost, r fstest.MapFS, _ Env) {
			setFile(r, "proc/sys/kernel/tainted", "4096\n")
		}, "precondition/taint"},
		"ip_forward 0": {func(_ *fakeHost, r fstest.MapFS, _ Env) {
			setFile(r, "proc/sys/net/ipv4/ip_forward", "0\n")
		}, "precondition/ip-forward: net.ipv4.ip_forward is 0; libvirt sets it to 1"},
		"no selected chrony source": {func(h *fakeHost, _ fstest.MapFS, _ Env) {
			h.out["chronyc -c sources"] = "^,-,192.0.2.7,2,10,377,220,0.00001,0.00004,0.03\n"
		}, "precondition/chrony: chrony has no selected source"},
		"chrony tracks another reference": {func(h *fakeHost, _ fstest.MapFS, _ Env) {
			h.out["chronyc -c tracking"] = "C6336404,198.51.100.4,2\n"
		}, "precondition/chrony: chrony tracks"},
		"table 52 overlaps": {func(h *fakeHost, _ fstest.MapFS, _ Env) {
			h.out["ip -j route show table 52"] = `[{"dst":"10.77.0.0/16","dev":"tailscale0"}]`
		}, "precondition/table52"},
		"table 52 default": {func(h *fakeHost, _ fstest.MapFS, _ Env) {
			h.out["ip -j route show table 52"] = `[{"dst":"default","dev":"tailscale0"}]`
		}, "precondition/table52"},
		"lab domain found": {func(h *fakeHost, _ fstest.MapFS, _ Env) {
			h.labDomains(testBuild)
		}, "precondition/not-clean"},
		"lab files unknown": {func(h *fakeHost, _ fstest.MapFS, _ Env) {
			h.lstatErr[lab.ImageDir] = syscall.EACCES
		}, "precondition/not-clean"},
		"current exists": {func(_ *fakeHost, _ fstest.MapFS, e Env) {
			a, err := NewAttempt(e.StateDir, testBuild, prereqRaw())
			if err == nil {
				err = a.Publish()
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "holds lab build " + testBuild + " (ready)"},
		"pending exists": {func(_ *fakeHost, _ fstest.MapFS, e Env) {
			if _, err := NewAttempt(e.StateDir, testBuild, prereqRaw()); err != nil {
				t.Fatal(err)
			}
		}, "(pending)"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			root, _ := newHostReads(t, h)
			e := upEnv(h)
			tc.change(h, root, e)
			wantRefused(t, h, e, tc.reason)
		})
	}
}

func TestPrereqTHPDefrag(t *testing.T) {
	const name = "sys/kernel/mm/transparent_hugepage/defrag"
	for defrag, ok := range map[string]bool{
		"[always] defer defer+madvise madvise never": false,
		"always [defer] defer+madvise madvise never": true,
		"always defer [defer+madvise] madvise never": false,
		"always defer defer+madvise [madvise] never": false,
		"always defer defer+madvise madvise [never]": true,
	} {
		t.Run(defrag, func(t *testing.T) {
			h := newFakeHost(t)
			root, _ := newHostReads(t, h)
			setFile(root, name, defrag+"\n")
			if !ok {
				wantRefused(t, h, upEnv(h), "precondition/thp-defrag")
				return
			}
			if _, _, err := prereq(context.Background(), upEnv(h)); err != nil {
				t.Error(err)
			}
		})
	}
	h := newFakeHost(t)
	root, _ := newHostReads(t, h)
	delete(root, name)
	wantRefused(t, h, upEnv(h), "precondition/thp-defrag")
}

func TestPrereqNeverWritesForwarding(t *testing.T) {
	h := newFakeHost(t)
	root, _ := newHostReads(t, h)
	setFile(root, "proc/sys/net/ipv4/ip_forward", "0\n")
	_, _, _ = prereq(context.Background(), upEnv(h))
	for _, c := range h.calls {
		if k := strings.Join(c, " "); strings.Contains(k, "sysctl") || strings.Contains(k, "ip_forward") {
			t.Errorf("argv %q", k)
		}
	}
}

func TestPrereqWaitsForLibvirtdIdle(t *testing.T) {
	for name, tables := range map[string][]string{
		"both missing": {"table inet host_firewall"},
		"ip missing":   {"table inet host_firewall", "table ip6 libvirt_network"},
		"ip6 missing":  {"table inet host_firewall", "table ip libvirt_network"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			newHostReads(t, h)
			h.tables = tables
			n := 0
			key := "systemctl is-active libvirtd"
			h.before[key] = func() {
				if n++; n < 3 {
					h.out[key] = "active\n"
				} else {
					h.out[key] = "inactive\n"
				}
			}
			e := upEnv(h)
			if _, _, err := prereq(context.Background(), e); err != nil {
				t.Fatal(err)
			}
			first := slices.IndexFunc(h.calls, func(c []string) bool { return slices.Contains(c, "virsh") })
			idle := slices.IndexFunc(h.calls, func(c []string) bool { return strings.Join(c, " ") == key })
			if n != 3 || first < 0 || idle < 0 || idle+2 >= first {
				t.Errorf("is-active %d times from argv %d, first virsh at %d", n, idle, first)
			}
			if !e.Now().Equal(testNow.Add(10 * time.Second)) {
				t.Errorf("waited until %v", e.Now())
			}
		})
	}
	h := newFakeHost(t)
	newHostReads(t, h)
	h.tables = []string{"table inet host_firewall"}
	h.out["systemctl is-active libvirtd"] = "active\n"
	_, _, err := prereq(context.Background(), upEnv(h))
	if err == nil || !strings.Contains(err.Error(), "precondition/libvirt-tables") || slices.ContainsFunc(h.calls, func(c []string) bool { return slices.Contains(c, "virsh") }) {
		t.Errorf("libvirtd never idle: %v", err)
	}
}

func TestPrereqLibvirtTables(t *testing.T) {
	for _, fam := range []string{"ip", "ip6"} {
		h := newFakeHost(t)
		newHostReads(t, h)
		h.libvirt[fam] += "\ttable extra\n"
		wantRefused(t, h, upEnv(h), "table "+fam+" libvirt_network is not the empty template")
	}
	// An active libvirt network may have filled the tables.
	h := newFakeHost(t)
	newHostReads(t, h)
	h.libvirt["ip"] += "\tchain x\n"
	h.networks["default"] = &fakeNetwork{uuid: mgmtUUID, bridge: "virbr0", active: true}
	if _, _, err := prereq(context.Background(), upEnv(h)); err != nil {
		t.Error(err)
	}
}

func TestPrereqBaselines(t *testing.T) {
	h := newFakeHost(t)
	newHostReads(t, h)
	h.appArmor["libvirt-0000"] = "someone's profile\n"
	h.qemu["vm1.xml"] = "f <domain/>"
	e := upEnv(h)
	_, raw, err := prereq(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	var etc etcBaseline
	if err := decodeStrict(raw.EtcBaseline, &etc); err != nil || len(etc.AppArmor) != 2 || len(etc.Qemu) != 2 ||
		etc.AppArmor["libvirt-0000"] != sha256Hex("someone's profile\n") || etc.Qemu["vm1.xml"] != sha256Hex("<domain/>") {
		t.Errorf("etc baseline %s: %v", raw.EtcBaseline, err)
	}
	if left, err := os.ReadDir(e.StateDir); err != nil || len(left) != 0 {
		t.Errorf("state directory holds %v, %v", left, err)
	}
}

func TestPrereqSpace(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(fstest.MapFS, map[string]fakeMount, Env)
		reason string
	}{
		"MemAvailable a KiB short": {func(r fstest.MapFS, _ map[string]fakeMount, _ Env) {
			setFile(r, "proc/meminfo", "MemAvailable:   28573695 kB\n")
		}, "precondition/memory: MemAvailable is 28573695 KiB, a build needs 28573696"},
		"image mount 26 GiB": {func(_ fstest.MapFS, m map[string]fakeMount, _ Env) {
			m[lab.ImageDir] = fakeMount{dev: 2, avail: 26 * gib, inodes: 1e6}
		}, "precondition/disk-space: the file system of the image directories has 27262976 KiB free, a build needs 28311552"},
		"state mount short, image fine": {func(_ fstest.MapFS, m map[string]fakeMount, e Env) {
			m[lab.ImageDir] = fakeMount{dev: 2, avail: 100 * gib, inodes: 1e6}
			m[e.StateDir] = fakeMount{dev: 3, avail: 4 * gib, inodes: 1e6}
		}, "the file system of the state directories has"},
		"shared mount short of the sum": {func(_ fstest.MapFS, m map[string]fakeMount, e Env) {
			for _, p := range []string{lab.ImageDir, e.StateDir, e.EvidenceDir} {
				m[p] = fakeMount{dev: 7, avail: 34 * gib, inodes: 1e6}
			}
		}, "the file system of the image and state and evidence directories has 35651584 KiB free, a build needs 36700160"},
		"inodes": {func(_ fstest.MapFS, m map[string]fakeMount, e Env) {
			m[e.EvidenceDir] = fakeMount{dev: 4, avail: 50 * gib, inodes: 99_999}
		}, "precondition/inodes"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			root, mounts := newHostReads(t, h)
			e := upEnv(h)
			tc.change(root, mounts, e)
			wantRefused(t, h, e, tc.reason)
		})
	}
	// The same three paths on one file system with exactly the sum pass,
	// and so does MemAvailable at what the five VMs need.
	h := newFakeHost(t)
	root, mounts := newHostReads(t, h)
	setFile(root, "proc/meminfo", "MemAvailable:   28573696 kB\n")
	e := upEnv(h)
	for _, p := range []string{lab.ImageDir, e.StateDir, e.EvidenceDir} {
		mounts[p] = fakeMount{dev: 7, avail: 35 * gib, inodes: 100_000}
	}
	if _, _, err := prereq(context.Background(), e); err != nil {
		t.Error(err)
	}
}

func TestPrereqTable52(t *testing.T) {
	// iproute2 prints [] and exits 2 when table 52 does not exist.
	h := newFakeHost(t)
	newHostReads(t, h)
	e := upEnv(h)
	e.Exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if strings.Join(argv, " ") == "ip -j route show table 52" {
			msg := "Error: ipv4: FIB table does not exist.\n"
			return []byte("[]\n"), []byte(msg), &lab.ExitError{Code: 2, Stderr: msg}
		}
		return h.exec(ctx, argv, stdin)
	}
	if _, raw, err := prereq(context.Background(), e); err != nil || string(raw.Table52) != "[]\n" {
		t.Errorf("no table 52: %q %v", raw.Table52, err)
	}
	h = newFakeHost(t)
	newHostReads(t, h)
	h.out["ip -j route show table 52"] = "not json\n"
	wantRefused(t, h, upEnv(h), "precondition/table52")
}

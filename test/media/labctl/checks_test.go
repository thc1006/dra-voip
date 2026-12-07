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
	"fmt"
	"io/fs"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/lab"
)

const (
	clocksourcePath = "/sys/devices/system/clocksource/clocksource0/current_clocksource"
	timesyncdCmd    = "dpkg-query -W -f=${db:Status-Abbrev} systemd-timesyncd"
	installDone     = "DRAVOIP_K8S_KEY_FINGERPRINT=DE15B14486CD377B9E876E1A234654DA9A296436\nk8s_key_sha256=" + keySum + " k8s_key_expires=1798507224\n"
)

const (
	criInfo          = `{"status":{"conditions":[{"type":"RuntimeReady","status":true},{"type":"NetworkReady","status":true}]},"config":{}}`
	containerdConfig = `version = 3

[plugins]
  [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc]
    runtime_type = 'io.containerd.runc.v2'

    [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
      BinaryName = ''
      SystemdCgroup = true
`
)

var checksNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// builtLab makes h a lab that passes every build check, and returns the
// record up has filled in by then.
func (h *vmHost) builtLab() *lab.BuildRecord {
	h.labVMs()
	setHostRoot(h.t, "kvm-clock\n")
	for _, v := range lab.G0b().VMs {
		h.vmFail[v.Name+" "+timesyncdCmd] = &lab.ExitError{Code: 1}
		h.vmFail[v.Name+" systemctl is-active systemd-timesyncd"] = &lab.ExitError{Code: 4}
		h.run[v.Name+" systemctl is-active chrony"] = "active\n"
		if v.Role != lab.RoleUA {
			h.labPackages(v.Name)
			h.labNodeImages(v.Name)
			h.run[v.Name+" cat /var/lib/dravoip/install-done"] = installDone
		}
	}
	for _, v := range lab.G0b().VMs {
		addrs := func(ifname string, as []netip.Addr) string {
			var info []string
			for _, a := range as {
				info = append(info, fmt.Sprintf(`{"family":"inet","local":"%s","prefixlen":24}`, a))
			}
			info = append(info, `{"family":"inet6","local":"fe80::1","prefixlen":64}`)
			return fmt.Sprintf(`[{"ifname":"%s","addr_info":[%s]}]`, ifname, strings.Join(info, ","))
		}
		h.run[v.Name+" ip -j addr show mgmt0"] = addrs("mgmt0", []netip.Addr{v.Mgmt})
		h.run[v.Name+" ip -j addr show media0"] = addrs("media0", v.Media)
		if v.Role == lab.RoleUA {
			h.run[v.Name+" ip -j route show type blackhole"] = `[{"type":"blackhole","dst":"192.0.2.0/24","flags":[]}]`
			continue
		}
		h.run[v.Name+" lsmod"] = "Module Size Used by\nvxlan 1 0\nbr_netfilter 1 0\noverlay 1 0\n"
		h.run[v.Name+" sudo -n crictl info"] = criInfo
		h.run[v.Name+" sudo -n containerd config dump"] = containerdConfig
		h.run["cp "+configzCmd(v.Name)] = `{"kubeletconfig":{"cgroupDriver":"systemd","logging":{"format":"text","verbosity":4}}}`
		h.run[v.Name+" systemctl show -p MainPID --value kubelet"] = "4242\n"
		h.run[v.Name+" cat /proc/4242/cmdline"] = "/usr/bin/kubelet\x00--config=/var/lib/kubelet/config.yaml\x00--volume-plugin-dir=/x\x00"
	}
	h.labFiles()
	old := qemuUID
	qemuUID = func() (uint32, error) { return 64055, nil }
	openable = map[string]bool{}
	oldOpen := openFile
	openFile = func(p string) error {
		if openable[p] {
			return nil
		}
		return fs.ErrPermission
	}
	h.t.Cleanup(func() { qemuUID, openFile = old, oldOpen })
	rec := &lab.BuildRecord{Forwarding: []lab.ForwardRead{{Phase: "before:prereq", Value: 1}}, HostStates: []lab.HostState{{Phase: "before:checks", Bridge: bridgenf.State{
		Bridges: map[string]bridgenf.Flags{lab.MgmtBridge: {}, lab.MediaBridge: {}}}}}, Versions: lab.DefaultVersions(), Boot: testBoot, KernelSHA256: kernelSum, InitrdSHA256: initrdSum,
		Grub: lab.GrubEntry{Kernel: "/boot/vmlinuz-" + bootVersion, Initrd: "/boot/initrd.img-" + bootVersion, Cmdline: testCmdline + " "}}
	return rec
}

func configzCmd(node string) string {
	return "sudo -n kubectl --kubeconfig /etc/kubernetes/admin.conf get --raw /api/v1/nodes/" + node + "/proxy/configz"
}

// setHostRoot gives the host clocksource and ip_forward.
func setHostRoot(t *testing.T, clocksource string) {
	old := hostRoot
	hostRoot = fstest.MapFS{clocksourcePath[1:]: {Data: []byte(clocksource)}, "proc/sys/net/ipv4/ip_forward": {Data: []byte("1\n")}}
	t.Cleanup(func() { hostRoot = old })
}

func (h *vmHost) checksEnv() Env {
	e := h.env()
	e.Now = func() time.Time { return checksNow }
	return e
}

func TestChecksPass(t *testing.T) {
	h := newVMHost(t)
	rec := h.builtLab()
	if err := Checks(t.Context(), h.checksEnv(), rec); err != nil {
		t.Fatalf("Checks: %v; failed %q", err, failed(rec.Checks))
	}
	if len(rec.VMs) != 5 || len(rec.VMs[0].Packages.Debs) != 5 || len(rec.VMs[4].Packages.Debs) != 0 {
		t.Errorf("VMs %+v", rec.VMs)
	}
	if rec.KeyExpiry.Unix() != 1798507224 || rec.KeySHA256 != keySum {
		t.Errorf("key %s expires %v", rec.KeySHA256, rec.KeyExpiry)
	}
	for _, c := range rec.Checks {
		if strings.HasPrefix(c.Detail, "warning") {
			t.Errorf("warning %+v", c)
		}
	}
}

func TestChecksFail(t *testing.T) {
	for _, c := range []struct {
		name, check string
		mod         func(h *vmHost)
	}{
		{"host clocksource", "clocksource/lab-host", func(h *vmHost) { setHostRoot(h.t, "tsc\n") }},
		{"VM clocksource", "clocksource/worker-a", func(h *vmHost) { h.vmFiles["worker-a "+clocksourcePath] = "hpet\n" }},
		{"VM facts", "facts/ua-1", func(h *vmHost) { h.vmFail["ua-1 lsmod"] = &lab.ExitError{Code: 255} }},
		{"release", "boot/ua-1", func(h *vmHost) { h.run["ua-1 uname -r"] = "6.12.119+deb13-cloud-amd64\n" }},
		{"cmdline", "boot/cp", func(h *vmHost) { h.run["cp cat /proc/cmdline"] = testCmdline + " quiet\n" }},
		{"timesyncd installed", "timesync/ua-2", func(h *vmHost) {
			delete(h.vmFail, "ua-2 "+timesyncdCmd)
			h.run["ua-2 "+timesyncdCmd] = "ii "
		}},
		{"timesyncd unknown", "timesync/ua-2", func(h *vmHost) { h.vmFail["ua-2 "+timesyncdCmd] = &lab.ExitError{Code: 2} }},
		{"timesyncd exit 1 with output", "timesync/ua-2", func(h *vmHost) { h.run["ua-2 "+timesyncdCmd] = "un " }},
		{"timesyncd active", "timesync/cp", func(h *vmHost) {
			delete(h.vmFail, "cp systemctl is-active systemd-timesyncd")
			h.run["cp systemctl is-active systemd-timesyncd"] = "active\n"
		}},
		{"chrony inactive", "timesync/worker-b", func(h *vmHost) {
			h.vmFail["worker-b systemctl is-active chrony"] = &lab.ExitError{Code: 3}
		}},
		{"key", "key/worker-b", func(h *vmHost) {
			h.run["worker-b cat /var/lib/dravoip/install-done"] = strings.Replace(installDone, "=DE15", "=0E15", 1)
		}},
		{"module", "runtime/worker-b", func(h *vmHost) { h.run["worker-b lsmod"] = "Module Size Used by\nvxlan 1 0\noverlay 1 0\n" }},
		{"network not ready", "runtime/cp", func(h *vmHost) { h.run["cp sudo -n crictl info"] = strings.Replace(criInfo, "true}]", "false}]", 1) }},
		{"cgroup driver", "runtime/worker-a", func(h *vmHost) {
			h.run["worker-a sudo -n containerd config dump"] = strings.Replace(containerdConfig, "SystemdCgroup = true", "SystemdCgroup = false", 1)
		}},
		{"cgroup elsewhere", "runtime/cp", func(h *vmHost) {
			h.run["cp sudo -n containerd config dump"] = strings.Replace(containerdConfig, "      SystemdCgroup = true\n", "", 1) + "[other]\n  SystemdCgroup = true\n"
		}},
		{"address", "addresses/ua-2", func(h *vmHost) {
			h.run["ua-2 ip -j addr show media0"] = strings.Replace(h.run["ua-2 ip -j addr show media0"], "10.77.0.25", "10.77.0.26", 1)
		}},
		{"extra address", "addresses/cp", func(h *vmHost) {
			h.run["cp ip -j addr show mgmt0"] = strings.Replace(h.run["cp ip -j addr show mgmt0"], `{"family":"inet6"`, `{"family":"inet","local":"10.78.0.99","prefixlen":24},{"family":"inet6"`, 1)
		}},
		{"blackhole", "addresses/ua-1", func(h *vmHost) { h.run["ua-1 ip -j route show type blackhole"] = "[]" }},
		{"kubelet forbidden", "kubelet/worker-a", func(h *vmHost) {
			h.vmFail["cp "+configzCmd("worker-a")] = &lab.ExitError{Code: 1, Stderr: "Error from server (Forbidden): nodes \"worker-a\" is forbidden"}
		}},
		{"kubelet verbosity", "kubelet/cp", func(h *vmHost) {
			h.run["cp "+configzCmd("cp")] = strings.Replace(h.run["cp "+configzCmd("cp")], `"verbosity":4`, `"verbosity":2`, 1)
		}},
		{"kubelet cgroupfs", "kubelet/worker-b", func(h *vmHost) {
			h.run["cp "+configzCmd("worker-b")] = strings.Replace(h.run["cp "+configzCmd("worker-b")], "systemd", "cgroupfs", 1)
		}},
		{"kubelet --v flag", "kubelet/cp", func(h *vmHost) { h.run["cp cat /proc/4242/cmdline"] += "--v=2\x00" }},
		{"kubelet -v flag", "kubelet/worker-a", func(h *vmHost) { h.run["worker-a cat /proc/4242/cmdline"] += "-v\x002\x00" }},
		{"disk mode", "files/worker-b", func(h *vmHost) { h.files[lab.DiskPath("worker-b")] = fakeFile{mode: 0o640, uid: 64055} }},
		{"seed owner", "files/ua-1", func(h *vmHost) { h.files[lab.SeedPath("ua-1")] = fakeFile{mode: 0o600, uid: 1000} }},
		{"operator reads", "files/cp", func(h *vmHost) { openable[lab.DiskPath("cp")] = true }},
		{"ip_forward", "forwarding/lab-host", func(h *vmHost) {
			hostRoot.(fstest.MapFS)["proc/sys/net/ipv4/ip_forward"] = &fstest.MapFile{Data: []byte("0\n")}
		}},
		{"deb layer", "packages/deb/worker-a", func(h *vmHost) { h.vmFail["worker-a apt-cache show kubectl=1.37.3-1.1"] = &lab.ExitError{Code: 100} }},
	} {
		h := newVMHost(t)
		rec := h.builtLab()
		c.mod(h)
		err := Checks(t.Context(), h.checksEnv(), rec)
		if f := failed(rec.Checks); err == nil || len(f) != 1 || !strings.HasPrefix(f[0], c.check+": ") {
			t.Errorf("%s: err %v, failed %q; want only %s", c.name, err, f, c.check)
		}
	}
}

// openable are the files the fake operator can open.
var openable map[string]bool

func TestChecksBridge(t *testing.T) {
	for name, hs := range map[string][]lab.HostState{
		"no host state": nil,
		"flag set":      {{Bridge: bridgenf.State{Bridges: map[string]bridgenf.Flags{lab.MgmtBridge: {}, lab.MediaBridge: {IPTables: 1}}}}},
	} {
		h := newVMHost(t)
		rec := h.builtLab()
		rec.HostStates = hs
		err := Checks(t.Context(), h.checksEnv(), rec)
		if f := failed(rec.Checks); err == nil || len(f) != 1 || !strings.HasPrefix(f[0], "bridge/lab-host: ") {
			t.Errorf("%s: err %v, failed %q", name, err, f)
		}
	}
}

func TestChecksKeyExpiryWarns(t *testing.T) {
	h := newVMHost(t)
	rec := h.builtLab()
	soon := checksNow.Add(13 * 24 * time.Hour).Unix()
	for _, vm := range []string{"cp", "worker-a", "worker-b"} {
		h.run[vm+" cat /var/lib/dravoip/install-done"] = strings.Replace(installDone, "1798507224", strconv.FormatInt(soon, 10), 1)
	}
	if err := Checks(t.Context(), h.checksEnv(), rec); err != nil {
		t.Fatalf("Checks: %v", err)
	}
	if !slices.ContainsFunc(rec.Checks, func(c lab.Check) bool {
		return c.Name == "key/expiry" && c.OK && strings.HasPrefix(c.Detail, "warning: ")
	}) {
		t.Errorf("no warning in %+v", rec.Checks)
	}
	if rec.KeyExpiry.Unix() != soon {
		t.Errorf("key expiry %v", rec.KeyExpiry)
	}
}

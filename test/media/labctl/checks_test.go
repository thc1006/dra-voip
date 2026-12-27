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
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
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
	setHostRoot(h.t, "kvm-clock\n", vmFlags)
	for _, v := range lab.G0b().VMs {
		h.vmFail[v.Name+" "+timesyncdCmd] = &lab.ExitError{Code: 1}
		h.vmFail[v.Name+" systemctl is-active systemd-timesyncd"] = &lab.ExitError{Code: 4}
		h.run[v.Name+" systemctl is-active chrony"] = "active\n"
		h.run[v.Name+" readlink "+genIDDevice] = "../../../../devices/platform/QEMUVGID:00\n"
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
	count := 7
	counter := func() {
		h.out[sudoKey("nft", "-j", "list", "table", "bridge", "dravoip_lab")] = probeCounterJSON(count)
	}
	counter()
	h.hook["ua-1 sudo -n python3 -I -c "+probeFrame] = func() { count++; counter() }
	h.run["ua-1 sudo -n python3 -I -c "+probeFrame] = "60\n"
	h.run["ua-1 sudo -n chronyc ntpdata 10.78.0.1"] = ntpdataText
	h.out["chronyc -c sources"] = "^,*,192.0.2.123,2,6,377,12,0.000012,0.000012,0.000300\n"
	h.start = probeStarter(h.t, 0, "", 100_000)
	h.run["ua-1 chronyc -c tracking"] = tracking + "\n"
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
	rec := &lab.BuildRecord{BuildID: "b1", Forwarding: []lab.ForwardRead{{Phase: "before:prereq", Value: 1}}, HostStates: []lab.HostState{{Phase: "before:checks", Bridge: bridgenf.State{
		Bridges: map[string]bridgenf.Flags{lab.MgmtBridge: {}, lab.MediaBridge: {}}}}}, Versions: lab.DefaultVersions(), Boot: testBoot, KernelSHA256: kernelSum, InitrdSHA256: initrdSum,
		Grub: lab.GrubEntry{Kernel: "/boot/vmlinuz-" + bootVersion, Initrd: "/boot/initrd.img-" + bootVersion, Cmdline: testCmdline + " "}}
	return rec
}

func configzCmd(node string) string {
	return "sudo -n kubectl --kubeconfig /etc/kubernetes/admin.conf --request-timeout=1m get --raw /api/v1/nodes/" + node + "/proxy/configz"
}

// The flags of a VM's CPU and of a bare-metal one.
const (
	vmFlags    = "fpu constant_tsc hypervisor"
	metalFlags = "fpu constant_tsc"
)

// setHostRoot gives the host clocksource, CPU flags and ip_forward.
func setHostRoot(t *testing.T, clocksource, flags string) {
	old := hostRoot
	hostRoot = fstest.MapFS{clocksourcePath[1:]: {Data: []byte(clocksource)}, "proc/sys/net/ipv4/ip_forward": {Data: []byte("1\n")},
		"proc/cpuinfo": {Data: []byte("processor\t: 0\nflags\t\t: " + flags + "\nbugs\t\t:\n")}}
	t.Cleanup(func() { hostRoot = old })
}

func (h *vmHost) checksEnv() Env {
	e := h.env()
	e.Start = h.start
	now := checksNow
	e.Sleep = func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }
	e.Now = func() time.Time { return now }
	if err := os.MkdirAll(filepath.Join(e.StateDir, "builds", "b1"), 0o700); err != nil {
		h.t.Fatal(err)
	}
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

func TestChecksPassBareMetal(t *testing.T) {
	h := newVMHost(t)
	rec := h.builtLab()
	setHostRoot(t, "tsc\n", metalFlags)
	if err := Checks(t.Context(), h.checksEnv(), rec); err != nil {
		t.Errorf("Checks: %v; failed %q", err, failed(rec.Checks))
	}
}

func TestChecksFail(t *testing.T) {
	for _, c := range []struct {
		name, check string
		mod         func(h *vmHost)
	}{
		{"VM host on tsc", "clocksource/lab-host", func(h *vmHost) { setHostRoot(h.t, "tsc\n", vmFlags) }},
		{"bare-metal host on acpi_pm", "clocksource/lab-host", func(h *vmHost) { setHostRoot(h.t, "acpi_pm\n", metalFlags) }},
		{"host without cpuinfo", "clocksource/lab-host", func(h *vmHost) { delete(hostRoot.(fstest.MapFS), "proc/cpuinfo") }},
		{"host without CPU flags", "clocksource/lab-host", func(h *vmHost) {
			setHostRoot(h.t, "tsc\n", metalFlags)
			setFile(hostRoot.(fstest.MapFS), "proc/cpuinfo", "processor\t: 0\n")
		}},
		{"VM clocksource", "clocksource/worker-a", func(h *vmHost) { h.vmFiles["worker-a "+clocksourcePath] = "hpet\n" }},
		{"VM facts", "facts/ua-1", func(h *vmHost) { h.vmFail["ua-1 lsmod"] = &lab.ExitError{Code: 255} }},
		{"no genid", "genid/ua-2", func(h *vmHost) {
			d := h.domains[lab.DomainName("ua-2")]
			d.xml = strings.Replace(d.xml, "<genid></genid>", "", 1)
		}},
		{"no genid device", "genid/worker-a", func(h *vmHost) { h.vmFail["worker-a readlink "+genIDDevice] = &lab.ExitError{Code: 1} }},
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
			h.run["ua-2 ip -j addr show media0"] = strings.Replace(h.run["ua-2 ip -j addr show media0"], "10.77.0.24", "10.77.0.26", 1)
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
		{"counter still", "counter/ua-1", func(h *vmHost) { h.hook["ua-1 sudo -n python3 -I -c "+probeFrame] = nil }},
		{"frame not sent", "counter/ua-1", func(h *vmHost) { h.run["ua-1 sudo -n python3 -I -c "+probeFrame] = "0\n" }},
		{"not converged", "ntp/ua-1", func(h *vmHost) {
			h.run["ua-1 chronyc -c tracking"] = strings.Replace(tracking, "0A4E0001", "C0000201", 1) + "\n"
		}},
		{"stratum", "ntp/ua-1", func(h *vmHost) {
			h.run["ua-1 sudo -n chronyc ntpdata 10.78.0.1"] = strings.Replace(ntpdataText, "Stratum         : 10", "Stratum         : 3", 1)
		}},
		{"root delay", "ntp/ua-1", func(h *vmHost) {
			h.run["ua-1 sudo -n chronyc ntpdata 10.78.0.1"] = strings.Replace(ntpdataText, "Root delay      : 0.000000", "Root delay      : 0.000100", 1)
		}},
		{"host unsynced", "ntp/ua-1", func(h *vmHost) { h.out["chronyc -c sources"] = "^,+,192.0.2.123,2,6,377,12,0,0,0\n" }},
		{"epsilon", "epsilon/ua-1", func(h *vmHost) { h.start = probeStarter(h.t, 0, "", 21_000_000) }},
		{"probe fails", "epsilon/ua-1", func(h *vmHost) { h.start = probeStarter(h.t, 1, "probe: OUT: No space left on device", 100_000) }},
		{"counter jumps", "counter/ua-1", func(h *vmHost) {
			h.hook["ua-1 sudo -n python3 -I -c "+probeFrame] = func() {
				h.out[sudoKey("nft", "-j", "list", "table", "bridge", "dravoip_lab")] = probeCounterJSON(9)
			}
		}},
		{"deb layer", "packages/deb/worker-a", func(h *vmHost) { h.vmFail["worker-a apt-cache show kubectl=1.38.0-1.1"] = &lab.ExitError{Code: 100} }},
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

// tracking is chronyc -c tracking of a VM converged on the lab host.
const tracking = "0A4E0001,10.78.0.1,11,1796400000.000000000,-0.000040000,0.000050000,0.000045000,6.500,0.100,1.500,0.000300000,0.000090000,64.0,Normal"

// ntpdataText is chronyc ntpdata of the lab host as a VM sees it.
const ntpdataText = "Remote address  : 10.78.0.1 (0A4E0001)\nStratum         : 10\nRoot delay      : 0.000000 seconds\nRoot dispersion : 0.000000 seconds\nReference ID    : 7F7F0101 ()\n"

// probeCounterJSON is nft -j list table bridge dravoip_lab with the probe
// rule at count packets.
func probeCounterJSON(count int) string {
	return fmt.Sprintf(`{"nftables": [{"metainfo": {"version": "1.1.3", "json_schema_version": 1}}, {"table": {"family": "bridge", "name": "dravoip_lab", "handle": 7}}, `+
		`{"chain": {"family": "bridge", "table": "dravoip_lab", "name": "pre", "handle": 1, "type": "filter", "hook": "prerouting", "prio": 0, "policy": "accept"}}, `+
		`{"chain": {"family": "bridge", "table": "dravoip_lab", "name": "post", "handle": 2, "type": "filter", "hook": "postrouting", "prio": 0, "policy": "accept"}}, `+
		`{"rule": {"family": "bridge", "table": "dravoip_lab", "chain": "pre", "handle": 3, "comment": "dravoip:probe", "expr": [{"match": {"op": "==", "left": {"meta": {"key": "iifname"}}, "right": "lm-ua-1"}}, {"counter": {"packets": %d, "bytes": 0}}]}}]}`, count)
}

type probeProc struct {
	argv   []string
	code   int
	msg    string
	oneWay int64
	stderr io.Writer
}

func (p *probeProc) Interrupt() error { return nil }

// Wait writes a record of 100 probes 2 ms apart, theta 0 and oneWay ns
// each way, to the file probe was given and msg to stderr, and exits with
// code.
func (p *probeProc) Wait() (int, error) {
	var b strings.Builder
	b.WriteString("host 6b2f0c1e-3c55-4c1e-9a43-57c0de6a1f00 812 4410\n")
	for i := range int64(100) {
		t1 := 1_000_000_000 + i*2_000_000
		fmt.Fprintf(&b, "%d %d %d %d %d 0 2 1d3e5c7a-9b2f-4e61-8c0d-2a4b6c8e0f12 97 1530\n", i, t1, t1+p.oneWay, t1+p.oneWay+10_000, t1+2*p.oneWay+10_000)
	}
	b.WriteString("final-missing 0\n")
	_, _ = io.WriteString(p.stderr, p.msg)
	return p.code, os.WriteFile(p.argv[4], []byte(b.String()), 0o600)
}

// probeStarter starts a fake probe at ua-1's responder that exits with
// code after printing msg.
func probeStarter(t *testing.T, code int, msg string, oneWay int64) lab.Starter {
	return func(_ context.Context, argv []string, _, stderr io.Writer) (lab.Proc, error) {
		exe, _ := os.Executable()
		probe := filepath.Join(filepath.Dir(exe), "probe")
		if len(argv) != 5 || argv[0] != probe || !slices.Equal(argv[1:4], []string{"10.78.0.21", "9500", "2000"}) {
			t.Errorf("started %q, want %s 10.78.0.21 9500 2000 FILE", argv, probe)
		}
		return &probeProc{argv: argv, code: code, msg: msg, oneWay: oneWay, stderr: stderr}, nil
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

func TestUpChecksPhase(t *testing.T) {
	var names []string
	for _, p := range upPhases {
		names = append(names, p.name)
	}
	if want := lab.UpPhases(); !slices.Equal(names, want[1:len(want)-1]) {
		t.Fatalf("up phases %q, want %q but prereq and snapshot", names, want)
	}
	h := newVMHost(t)
	rec := h.builtLab()
	u := &upRun{e: h.checksEnv(), rec: *rec}
	if err := upPhases[len(upPhases)-1].run(t.Context(), u); err != nil {
		t.Fatalf("checks: %v; failed %q", err, failed(u.rec.Checks))
	}
	// A G0b run reads each VM's baseline from the build record.
	if len(u.rec.VMs) != 5 || u.rec.VMs[3].Boot.Release == "" || u.rec.VMs[3].Clocksource != "kvm-clock" {
		t.Errorf("VMs %+v", u.rec.VMs)
	}
	// A failed check fails the phase, so up does not make the build current.
	h = newVMHost(t)
	rec = h.builtLab()
	h.vmFiles["worker-a "+clocksourcePath] = "hpet\n"
	u = &upRun{e: h.checksEnv(), rec: *rec}
	if err := upPhases[len(upPhases)-1].run(t.Context(), u); err == nil {
		t.Error("checks with worker-a on hpet: no error")
	}
}

// checkedLab is h's lab of testBuild, current and with the build record
// rec, on a host whose state reads, and the env to check it.
func (h *vmHost) checkedLab(rec *lab.BuildRecord) Env {
	h.t.Helper()
	e := h.checksEnv()
	root, _ := newHostReads(h.t, h.fakeHost)
	setFile(root, clocksourcePath[1:], "kvm-clock\n")
	setFile(root, "proc/cpuinfo", "flags\t\t: "+vmFlags+"\n")
	setFile(root, "sys/class/net/lab-mgmt/type", "1\n")
	setFile(root, "sys/class/net/lab-media/type", "1\n")
	for _, br := range []string{lab.MgmtBridge, lab.MediaBridge} {
		h.out["ip -d -j link show "+br] = `[{"ifname":"` + br + `","linkinfo":{"info_kind":"bridge","info_data":{"nf_call_iptables":0,"nf_call_ip6tables":0,"nf_call_arptables":0}}}]`
	}
	for _, vm := range lab.G0b().Names() {
		h.out[virshKey("snapshot-list", lab.DomainName(vm), "--name")] = lab.SnapshotName + "\n\n"
	}
	forUp(h.t)
	rec.BuildID, rec.Commit, rec.ObjectFormat, rec.HostRole = testBuild, testCommit, "sha256", lab.HostRole
	a, err := NewAttempt(e.StateDir, testBuild, prereqRaw())
	if err == nil {
		err = lab.WriteRecord(filepath.Join(a.dir(), "build.json"), rec)
	}
	if err == nil {
		err = a.Publish()
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return e
}

func TestCheckLab(t *testing.T) {
	h := newVMHost(t)
	rec := h.builtLab()
	e := h.checkedLab(rec)
	before, _ := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "build.json"))
	var out bytes.Buffer
	if err := CheckLab(t.Context(), e, &out); err != nil {
		t.Fatalf("CheckLab: %v\n%s", err, out.String())
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) < 10 || !slices.Contains(lines, "ok epsilon/ua-1") || !slices.Contains(lines, "ok bridge/"+lab.HostRole) {
		t.Errorf("printed %q; want an ok line for every check, epsilon and bridge among them", lines)
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "ok ") {
			t.Errorf("line %q; want ok", l)
		}
	}
	if after, _ := os.ReadFile(filepath.Join(e.StateDir, "builds", testBuild, "build.json")); !bytes.Equal(after, before) {
		t.Error("build.json changed; want it kept")
	}

	// The host bridges now pass frames to the IP layer's hooks.
	h.out["ip -d -j link show "+lab.MediaBridge] = `[{"ifname":"` + lab.MediaBridge + `","linkinfo":{"info_kind":"bridge","info_data":{"nf_call_iptables":1,"nf_call_ip6tables":0,"nf_call_arptables":0}}}]`
	out.Reset()
	err := CheckLab(t.Context(), e, &out)
	if err == nil || !strings.Contains(out.String(), "FAIL bridge/"+lab.HostRole+": ") {
		t.Errorf("%v, printed %s; want the bridge check failed", err, out.String())
	}
	if files, _ := filepath.Glob(filepath.Join(e.StateDir, "builds", testBuild, "checks-probe-*.txt")); len(files) != 2 {
		t.Errorf("probe records %q; want one of each run", files)
	}
}

// A worker snapshot a run left behind fails labctl check.
func TestCheckLabSnapshotLeft(t *testing.T) {
	h := newVMHost(t)
	e := h.checkedLab(h.builtLab())
	h.out[virshKey("snapshot-list", lab.DomainName("worker-a"), "--name")] = lab.SnapshotName + "\nd14\n\n"
	var out bytes.Buffer
	err := CheckLab(t.Context(), e, &out)
	if err == nil || !strings.Contains(out.String(), `FAIL snapshots/worker-a: snapshots ["d14"] are left`) || !strings.Contains(out.String(), "ok snapshots/worker-b\n") {
		t.Errorf("%v, printed %s; want snapshots/worker-a failed for d14", err, out.String())
	}
}

func TestCheckLabNoBuild(t *testing.T) {
	h := newVMHost(t)
	var out bytes.Buffer
	if err := CheckLab(t.Context(), h.checksEnv(), &out); err == nil || !strings.Contains(err.Error(), "no current lab build") || out.Len() != 0 {
		t.Errorf("%v, printed %q; want no current lab build and nothing printed", err, out.String())
	}
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changed the host: %q; want no change", c)
	}
}

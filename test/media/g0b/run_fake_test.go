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

package g0b

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const testRelease = "6.12.48+deb13-amd64"

// testBuild is the record of a healthy lab build.
func testBuild() lab.BuildRecord {
	r := lab.BuildRecord{Schema: 1, BuildID: "lab-20261207T100000Z-a1b2",
		HostStates: []lab.HostState{{Phase: "after:checks", Libvirt: "11.3.0", QEMU: "10.0.13",
			Kernel: lab.KernelState{Release: testRelease, BootID: "host-boot"}}},
		Forwarding: []lab.ForwardRead{{Phase: "before:prereq", Value: 1}}}
	for _, vm := range lab.G0b().Names() {
		r.VMs = append(r.VMs, lab.VMRecord{Name: vm, Boot: lab.BootRecord{VM: vm,
			Boot:         lab.Boot{Kernel: testKernel, Initrd: lab.ImageDir + "/boot/initrd.img-" + testRelease, Cmdline: testCmdline},
			KernelSHA256: strings.Repeat("a", 64), InitrdSHA256: strings.Repeat("a", 64), Release: testRelease, ProcCmdline: testCmdline}})
	}
	return r
}

const (
	testKernel   = lab.ImageDir + "/boot/vmlinuz-" + testRelease
	testCmdline  = "root=PARTUUID=p ro console=ttyS0"
	testTracking = "0A4E0001,10.78.0.1,11,1765108800.0,0.0000001,0.0000001,0.0000002,1.0,0.0,0.01,0.0001,0.00001,16.0,Normal"
)

// vmFiles are the files of a healthy lab VM that a run reads.
var vmFiles = map[string]string{
	"/proc/sys/kernel/tainted": "0\n", "/proc/sys/kernel/osrelease": testRelease + "\n",
	"/proc/sys/kernel/random/boot_id":                                  "vm-boot\n",
	"/sys/devices/system/clocksource/clocksource0/current_clocksource": "kvm-clock\n",
}

// hostFiles is the / of a healthy lab host.
func hostFiles() fstest.MapFS {
	f := fstest.MapFS{}
	for name, v := range map[string]string{
		"proc/sys/kernel/tainted": "0", "proc/sys/kernel/osrelease": testRelease,
		"proc/sys/kernel/random/boot_id": "host-boot", "proc/sys/net/ipv4/ip_forward": "1",
		"proc/meminfo": "MemTotal: 49000000 kB\nMemAvailable: 40000000 kB\n",
		"proc/stat":    "cpu  1 2 3 4 5 6 7 8 0 0\ncpu0 1 2 3 4 5 6 7 8 0 0",
		"proc/cpuinfo": "flags\t\t: fpu constant_tsc",
		"sys/devices/system/clocksource/clocksource0/current_clocksource": "tsc",
		"sys/kernel/mm/transparent_hugepage/defrag":                       "always [defer] defer+madvise madvise never",
	} {
		f[name] = &fstest.MapFile{Data: []byte(v + "\n")}
	}
	return f
}

// useHost makes f the lab host's / for the test.
func useHost(t *testing.T, f fstest.MapFS) {
	old := hostRoot
	hostRoot = f
	t.Cleanup(func() { hostRoot = old })
}

// labFake runs a G0b run's commands: on the lab host, where is "", or
// over ssh on the VM it names. answer may take a command; the healthy lab
// answers the rest.
type labFake struct {
	t       *testing.T
	mu      sync.Mutex
	calls   []string
	counter uint64
	answer  func(where string, argv []string) (out string, err error, ok bool)
	fs      *fsVMs          // when set, unknown VM commands and scp run on it
	units   map[string]bool // whether each unit, <vm>/<name>, is active
	// outputs, with fs, holds each UA's recorded out files, which a
	// command that names the UA's empty out directory on its VM finds there.
	outputs string
}

func newLabFake(t *testing.T) *labFake { return &labFake{t: t} }

func (f *labFake) exec(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
	if argv[0] == "scp" && f.fs != nil {
		return f.fs.exec(ctx, argv, stdin)
	}
	where, orig := "", argv
	if argv[0] == "ssh" {
		_, addr, _ := strings.Cut(argv[len(argv)-3], "@")
		for _, v := range append(lab.G0b().VMs, lab.WorkerC()) {
			if v.Mgmt.String() == addr {
				where = v.Name
			}
		}
		argv = unquote(f.t, argv[len(argv)-1])
		f.replay(addr, argv)
	}
	f.mu.Lock()
	f.calls = append(f.calls, where+": "+strings.Join(argv, " "))
	f.mu.Unlock()
	if f.answer != nil {
		if out, err, ok := f.answer(where, argv); ok {
			return []byte(out), nil, err
		}
	}
	if out, ok := f.unitCommand(where, argv); ok {
		return []byte(out), nil, nil
	}
	out, err := f.healthy(where, argv)
	if errors.Is(err, errNoAnswer) && where != "" && f.fs != nil {
		return f.fs.exec(ctx, orig, stdin)
	}
	return []byte(out), nil, err
}

var errNoAnswer = errors.New("the fake lab has no answer")

// replay copies the recorded out files of a UA into its out directory on
// the VM at addr when argv names that directory and it is empty.
func (f *labFake) replay(addr string, argv []string) {
	if f.outputs == "" || f.fs == nil {
		return
	}
	for _, a := range argv {
		rel, ok := strings.CutPrefix(a, RunsDir+"/")
		if !ok || path.Base(rel) != "out" {
			continue
		}
		dir := f.fs.local(addr, a)
		if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
			continue
		}
		if err := os.CopyFS(dir, os.DirFS(filepath.Join(f.outputs, path.Base(path.Dir(rel)), "out"))); err != nil {
			f.t.Fatal(err)
		}
	}
}

// unitCommand runs monitor units' systemd commands: a unit is active
// until stopped; with fs it writes two samples to each of its files.
func (f *labFake) unitCommand(where string, argv []string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.units == nil {
		f.units = map[string]bool{}
	}
	switch {
	case where != "" && argv[0] == "test" && f.fs == nil:
		return "", true
	case where == "" || len(argv) < 4:
		return "", false
	case argv[2] == "systemd-run":
		f.units[where+"/"+argv[4]] = true
		if f.fs != nil {
			v, _ := lab.G0b().VM(where)
			dir := f.fs.local(v.Mgmt.String(), argv[len(argv)-1])
			if err := os.MkdirAll(dir, 0o755); err != nil {
				f.t.Fatal(err)
			}
			for _, name := range unitFiles[argv[4][strings.LastIndexByte(argv[4], '-')+1:]] {
				line := "1765108800000000000 cpu 1 2 3 4 5 6 7 8 0 0\n1765108801000000000 cpu 1 2 3 4 5 6 7 9 0 0\n"
				if err := os.WriteFile(filepath.Join(dir, name), []byte(line), 0o644); err != nil {
					f.t.Fatal(err)
				}
			}
		}
		return "", true
	case argv[0] == "sh" && argv[2] == `systemctl is-active "$1" || true`:
		if f.units[where+"/"+argv[4]] {
			return "active\n", true
		}
		return "inactive\n", true
	case argv[2] == "systemctl" && argv[3] == "stop":
		f.units[where+"/"+argv[4]] = false
		return "", true
	}
	return "", false
}

// unitFiles are the files each kind of monitor unit writes.
var unitFiles = map[string][]string{"steal": {"steal.txt"},
	"chrony": {"chrony-tracking.txt", "chrony-sources.txt", "chrony-sourcestats.txt"}}

// called returns the calls that contain s.
func (f *labFake) called(s string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var c []string
	for _, x := range f.calls {
		if strings.Contains(x, s) {
			c = append(c, x)
		}
	}
	return c
}

func (f *labFake) healthy(where string, argv []string) (string, error) {
	cmd := strings.Join(argv, " ")
	switch {
	case where == "ua-1" && strings.HasPrefix(cmd, "sudo -n python3 -I -c "):
		f.mu.Lock()
		f.counter++
		f.mu.Unlock()
		return "60\n", nil
	case where != "" && (strings.Contains(cmd, "get pods -n dravoip-g0b") || strings.HasPrefix(cmd, "sudo -n podman ps -a") ||
		strings.HasPrefix(cmd, "systemctl list-units") || cmd == "ls -1A -- "+RunsDir):
		return "", nil
	case where == "cp" && cmd == "sudo -n ls -1A -- /etc/kubernetes/manifests":
		return "etcd.yaml\nkube-apiserver.yaml\n", nil
	case where != "" && len(argv) == 5 && argv[0] == "sh" && argv[3] == "sh" && !strings.HasPrefix(argv[4], "/var/lib/dravoip/"):
		if v, ok := vmFiles[argv[4]]; ok {
			return v, nil
		}
		return "", &lab.ExitError{Code: 3}
	case where != "" && cmd == "uname -r":
		return testRelease + "\n", nil
	case where != "" && cmd == "cat /proc/cmdline":
		return testCmdline + "\n", nil
	case where != "" && cmd == "sha256sum /var/lib/dravoip/install-done":
		return strings.Repeat("d", 64) + "  /var/lib/dravoip/install-done\n", nil
	case where != "" && cmd == "lsmod":
		return "Module Size Used by\noverlay 1 0\n", nil
	case where != "" && cmd == "chronyc -c tracking":
		return testTracking + "\n", nil
	case where != "":
	case strings.HasPrefix(cmd, "env LC_ALL=C virsh -c qemu:///system dumpxml dravoip-lab-"):
		return "<domain><os><kernel>" + testKernel + "</kernel><initrd>" + lab.ImageDir + "/boot/initrd.img-" + testRelease +
			"</initrd><cmdline>" + testCmdline + "</cmdline></os></domain>", nil
	case strings.HasPrefix(cmd, "sudo -n -- sha256sum -- "+lab.ImageDir+"/boot/"):
		return strings.Repeat("a", 64) + "  " + argv[len(argv)-1] + "\n", nil
	case cmd == "chronyc -c tracking":
		return testTracking + "\n", nil
	case cmd == "lsmod":
		return "Module Size Used by\noverlay 1 0\n", nil
	case strings.HasPrefix(cmd, "ip -d -j link show "):
		return fmt.Sprintf(`[{"ifname":%q,"linkinfo":{"info_kind":"bridge","info_data":{"nf_call_iptables":0,"nf_call_ip6tables":0,"nf_call_arptables":0}}}]`, argv[len(argv)-1]), nil
	case cmd == "sudo -n -- nft -j list ruleset":
		return `{"nftables":[]}`, nil
	case cmd == "sudo -n -- nft list tables":
		return "table inet host_firewall\ntable bridge dravoip_lab\ntable ip libvirt_network\ntable ip6 libvirt_network\n", nil
	case cmd == "sudo -n -- nft -j list table bridge dravoip_lab":
		f.mu.Lock()
		defer f.mu.Unlock()
		return counterJSON(f.counter), nil
	case cmd == "sudo -n -- nft -s list table bridge dravoip_lab":
		return fakeLabListing, nil
	case cmd == "sudo -n -- nft -s list table ip libvirt_network":
		return libvirtTable, nil
	case cmd == "ip rule":
		return "0:\tfrom all lookup local\n5270:\tfrom all lookup 52\n", nil
	case cmd == "ip -j -4 addr show dev lab-media":
		return "[{}]\n", nil
	case cmd == "ip -j route show table 52":
		return `[{"dst":"100.64.0.1","dev":"tailscale0"}]`, nil
	case strings.HasPrefix(cmd, "ip -j route get 10.78.0."):
		return fmt.Sprintf(`[{"dst":%q,"dev":"lab-mgmt","prefsrc":"10.78.0.1","flags":[],"uid":1000,"cache":[]}]`, argv[4]), nil
	case cmd == "env LC_ALL=C virsh -c qemu:///system version":
		return "Compiled against library: libvirt 11.3.0\nUsing library: libvirt 11.3.0\nUsing API: QEMU 11.3.0\nRunning hypervisor: QEMU 10.0.13\n", nil
	}
	return "", fmt.Errorf("%w to %s on %q", errNoAnswer, cmd, where)
}

// libvirtTable is table ip libvirt_network with the lab's NAT.
const libvirtTable = `table ip libvirt_network {
	chain guest_nat {
		ip saddr 10.78.0.0/24 ip daddr != 10.78.0.0/24 counter masquerade
		ip saddr 192.168.122.0/24 counter masquerade
	}
}
`

// fakeLabListing is the lab table as the fake lists it without counters.
const fakeLabListing = "table bridge dravoip_lab {\n}\n"

// counterJSON is nft -j list table bridge dravoip_lab with the probe
// counter at n.
func counterJSON(n uint64) string {
	return fmt.Sprintf(`{"nftables":[
{"chain":{"family":"bridge","table":"dravoip_lab","name":"pre","type":"filter","hook":"prerouting"}},
{"chain":{"family":"bridge","table":"dravoip_lab","name":"post","type":"filter","hook":"postrouting"}},
{"rule":{"family":"bridge","table":"dravoip_lab","chain":"pre","comment":"dravoip:probe","expr":[{"counter":{"packets":%d,"bytes":0}}]}}]}`, n)
}

// testDeps runs on f with a healthy build and a clock that moves only
// when slept.
// builtDeps is testDeps with the build current and its lab table loaded.
func builtDeps(t *testing.T, f *labFake) Deps {
	d := testDeps(t, f)
	newBuild(t, d, true)
	return d
}

func testDeps(t *testing.T, f *labFake) Deps {
	var mu sync.Mutex
	mono := time.Duration(0)
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	return Deps{Exec: f.exec, SSH: testSSH(t), Lab: lab.G0b(), Topology: topology.G0b(), StateDir: t.TempDir(), Build: testBuild(),
		Now:  func() time.Time { mu.Lock(); defer mu.Unlock(); return t0.Add(mono) },
		Mono: func() time.Duration { mu.Lock(); defer mu.Unlock(); return mono },
		Sleep: func(ctx context.Context, d time.Duration) error {
			time.Sleep(100 * time.Microsecond) //nolint:forbidigo // samplers in goroutines must not spin
			mu.Lock()
			mono += d
			mu.Unlock()
			return ctx.Err()
		}}
}

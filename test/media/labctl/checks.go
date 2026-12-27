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
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// hostRoot is the lab host's root for reads that need no command; tests
// replace it.
var hostRoot fs.FS = os.DirFS("/")

// keyWarning is how close to its expiry the pkgs.k8s.io key gets a
// warning in the build checks.
const keyWarning = 14 * 24 * time.Hour

// Checks reads the facts of every lab VM into rec and checks the built
// lab against what it was built from, adding one lab.Check per item to
// rec.Checks. It runs every check and fails if any did.
func Checks(ctx context.Context, e Env, rec *lab.BuildRecord) error {
	rec.VMs = nil
	add := func(cs ...lab.Check) { rec.Checks = append(rec.Checks, cs...) }
	for _, v := range e.Lab.VMs {
		r, err := VMFacts(ctx, e, v)
		if err != nil {
			add(lab.Check{Name: "facts/" + v.Name, Detail: err.Error()})
		}
		if v.Role != lab.RoleUA {
			var cs []lab.Check
			r.Packages, cs = PackageFacts(ctx, e, v, rec.Versions)
			add(cs...)
			add(NodeProvenance(ctx, e, v, rec.Versions, &r.Packages)...)
		}
		rec.VMs = append(rec.VMs, r)
	}
	for _, check := range []func(context.Context, Env, *lab.BuildRecord) []lab.Check{
		checkClocksource, checkBoot, checkGenID, checkRuntime, checkAddresses, checkBridge, checkTimesync, checkKey, checkKubelet, checkFiles, checkForwarding, checkCounter, checkNTP, checkEpsilon,
	} {
		add(check(ctx, e, rec)...)
	}
	var bad []string
	for _, c := range rec.Checks {
		if !c.OK {
			bad = append(bad, c.Name)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("build checks failed: %s", strings.Join(bad, ", "))
	}
	return nil
}

// CheckLab runs the build checks again on the lab of the current build,
// with the host state read now, and prints one line per check to w. It
// writes nothing but the probe record.
func CheckLab(ctx context.Context, e Env, w io.Writer) error {
	s, err := LoadState(e.StateDir)
	if err != nil {
		return err
	}
	if s.Current == nil {
		return errors.New("no current lab build")
	}
	var rec lab.BuildRecord
	if err := readJSON(filepath.Join(buildDir(e.StateDir, s.Current.StateFile.BuildID), "build.json"), &rec); err != nil {
		return err
	}
	hs, _, err := ReadHostState(ctx, e, "before:check")
	if err != nil {
		return err
	}
	rec.HostStates, rec.Checks = append(rec.HostStates, hs), nil
	err = Checks(ctx, e, &rec)
	snaps := checkSnapshots(ctx, e)
	for _, c := range snaps {
		if !c.OK {
			err = errors.Join(err, fmt.Errorf("snapshot check failed: %s", c.Name))
		}
	}
	for _, c := range append(rec.Checks, snaps...) {
		line := "ok " + c.Name
		if !c.OK {
			line = "FAIL " + c.Name + ": " + c.Detail
		}
		_, _ = fmt.Fprintln(w, line)
	}
	return err
}

// checkSnapshots wants no lab domain to hold a snapshot besides the base
// one, such as a worker snapshot a run did not delete.
func checkSnapshots(ctx context.Context, e Env) []lab.Check {
	var cs []lab.Check
	for _, vm := range e.Lab.Names() {
		names, err := e.virshList(ctx, "snapshot-list", lab.DomainName(vm), "--name")
		if extra := slices.DeleteFunc(names, func(n string) bool { return n == lab.SnapshotName }); err == nil && len(extra) > 0 {
			err = fmt.Errorf("snapshots %q are left besides %s", extra, lab.SnapshotName)
		}
		cs = append(cs, result("snapshots/"+vm, err))
	}
	return cs
}

func result(name string, err error) lab.Check {
	if err != nil {
		return lab.Check{Name: name, Detail: err.Error()}
	}
	return lab.Check{Name: name, OK: true}
}

// hostClocksource returns the clocksource the lab host should use:
// kvm-clock in a VM, whose CPU has the hypervisor flag, else tsc.
func hostClocksource() (string, error) {
	b, err := fs.ReadFile(hostRoot, "proc/cpuinfo")
	if err != nil {
		return "", err
	}
	for l := range strings.Lines(string(b)) {
		k, v, _ := strings.Cut(l, ":")
		if strings.TrimSpace(k) != "flags" {
			continue
		}
		if slices.Contains(strings.Fields(v), "hypervisor") {
			return "kvm-clock", nil
		}
		return "tsc", nil
	}
	return "", errors.New("/proc/cpuinfo has no flags")
}

// checkClocksource wants hostClocksource on the host and kvm-clock in
// every VM.
func checkClocksource(_ context.Context, _ Env, rec *lab.BuildRecord) []lab.Check {
	is := func(cs, want string) error {
		if cs != want {
			return fmt.Errorf("clocksource %s, want %s", cs, want)
		}
		return nil
	}
	want, err := hostClocksource()
	got, gotErr := clock.Clocksource(hostRoot)
	if err = errors.Join(err, gotErr); err == nil {
		err = is(got, want)
	}
	cs := []lab.Check{result("clocksource/"+lab.HostRole, err)}
	for _, v := range rec.VMs {
		if v.Clocksource != "" {
			cs = append(cs, result("clocksource/"+v.Name, is(v.Clocksource, "kvm-clock")))
		}
	}
	return cs
}

// checkBoot wants each VM to run the kernel and command line taken from
// the base image, both command lines normalized alike.
func checkBoot(_ context.Context, _ Env, rec *lab.BuildRecord) []lab.Check {
	release, _ := strings.CutPrefix(rec.Grub.Kernel[strings.LastIndexByte(rec.Grub.Kernel, '/')+1:], "vmlinuz-")
	var cs []lab.Check
	for _, v := range rec.VMs {
		if v.Boot.Release == "" {
			continue // VMFacts failed
		}
		base := lab.BootRecord{VM: v.Name, Boot: rec.Boot, KernelSHA256: rec.KernelSHA256, InitrdSHA256: rec.InitrdSHA256,
			Release: release, ProcCmdline: lab.NormalizeCmdline(rec.Grub.Cmdline)}
		base.Cmdline = lab.NormalizeCmdline(base.Cmdline)
		got := v.Boot
		got.Cmdline, got.ProcCmdline = lab.NormalizeCmdline(got.Cmdline), lab.NormalizeCmdline(got.ProcCmdline)
		var err error
		if d := lab.CheckBoot(base, got); len(d) > 0 {
			err = errors.New(strings.Join(d, "; "))
		}
		cs = append(cs, result("boot/"+v.Name, err))
	}
	return cs
}

// genIDDevice is where the guest's vmgenid driver links QEMU's device.
const genIDDevice = "/sys/bus/platform/drivers/vmgenid/QEMUVGID:00"

// checkGenID wants each VM's domain to have a VM generation ID device, and
// the guest's vmgenid driver to have bound it.
func checkGenID(ctx context.Context, e Env, rec *lab.BuildRecord) []lab.Check {
	var cs []lab.Check
	for _, r := range rec.VMs {
		v, err := e.Lab.VM(r.Name)
		if err != nil || r.Boot.Kernel == "" {
			continue // VMFacts failed
		}
		if !r.GenID {
			err = errors.New("the domain has no <genid>")
		} else if _, err = e.onVM(ctx, v, "readlink", genIDDevice); err != nil {
			err = fmt.Errorf("the guest's vmgenid driver has no device: %w", err)
		}
		cs = append(cs, result("genid/"+r.Name, err))
	}
	return cs
}

// checkQEMUGenID fails unless libvirt says that a domain like the lab's,
// KVM on q35, can have a <genid>; up cannot define the lab otherwise.
func checkQEMUGenID(ctx context.Context, e Env) error {
	out, err := e.virsh(ctx, "domcapabilities", "--virttype", "kvm", "--arch", "x86_64", "--machine", "q35")
	if err != nil {
		return err
	}
	var caps struct {
		GenID struct {
			Supported string `xml:"supported,attr"`
		} `xml:"features>genid"`
	}
	if err := xml.Unmarshal(out, &caps); err != nil {
		return fmt.Errorf("virsh domcapabilities: %w", err)
	}
	if caps.GenID.Supported != "yes" {
		return errors.New("the host's QEMU cannot give a domain a <genid>")
	}
	return nil
}

// checkTimesync wants chronyd alone to set the clock of each VM:
// systemd-timesyncd neither installed nor active, chrony active. A query
// that fails otherwise than as documented is unknown, so a failure.
func checkTimesync(ctx context.Context, e Env, _ *lab.BuildRecord) []lab.Check {
	var cs []lab.Check
	for _, v := range e.Lab.VMs {
		out, err := e.onVM(ctx, v, "dpkg-query", "-W", "-f=${db:Status-Abbrev}", "systemd-timesyncd")
		exit, isExit := errors.AsType[*lab.ExitError](err)
		switch {
		case err == nil && len(out) >= 2 && out[1] == 'i':
			err = fmt.Errorf("systemd-timesyncd is installed (%q)", out)
		case err == nil && len(out) >= 2:
		case isExit && exit.Code == 1 && len(out) == 0:
			err = nil // dpkg has no record of it
		case err == nil:
			err = fmt.Errorf("dpkg-query printed %q", out)
		}
		if err == nil {
			_, err = e.onVM(ctx, v, "systemctl", "is-active", "systemd-timesyncd")
			if exit, ok := errors.AsType[*lab.ExitError](err); ok && exit.Code != 255 {
				err = nil
			} else if err == nil {
				err = errors.New("systemd-timesyncd is active")
			}
		}
		if err == nil {
			_, err = e.onVM(ctx, v, "systemctl", "is-active", "chrony")
		}
		cs = append(cs, result("timesync/"+v.Name, err))
	}
	return cs
}

// checkKey wants the pinned key fingerprint in each node's install-done
// and records the key's hash and earliest expiry; one closer than
// keyWarning is a warning, not a failure.
func checkKey(ctx context.Context, e Env, rec *lab.BuildRecord) []lab.Check {
	var cs []lab.Check
	for _, v := range e.Lab.VMs {
		if v.Role == lab.RoleUA {
			continue
		}
		out, err := e.onVM(ctx, v, "cat", "/var/lib/dravoip/install-done")
		var fpr, sum string
		expires := int64(-1)
		for l := range strings.Lines(string(out)) {
			for _, f := range strings.Fields(l) {
				k, val, _ := strings.Cut(f, "=")
				switch k {
				case "DRAVOIP_K8S_KEY_FINGERPRINT":
					fpr = val
				case "k8s_key_sha256":
					sum = val
				case "k8s_key_expires":
					expires, _ = strconv.ParseInt(val, 10, 64)
				}
			}
		}
		if err == nil && (fpr != rec.Versions.K8sKeyFingerprint || expires <= 0 || sum == "") {
			err = fmt.Errorf("install-done has key %q, SHA-256 %q, expiry %d; want %s", fpr, sum, expires, rec.Versions.K8sKeyFingerprint)
		}
		if err == nil && (rec.KeyExpiry.IsZero() || time.Unix(expires, 0).Before(rec.KeyExpiry)) {
			rec.KeyExpiry, rec.KeySHA256 = time.Unix(expires, 0).UTC(), sum
		}
		cs = append(cs, result("key/"+v.Name, err))
	}
	if left := rec.KeyExpiry.Sub(e.Now()); !rec.KeyExpiry.IsZero() && left < keyWarning {
		cs = append(cs, lab.Check{Name: "key/expiry", OK: true, Detail: fmt.Sprintf("warning: the pkgs.k8s.io key expires on %s", rec.KeyExpiry.Format(time.RFC3339))})
	}
	return cs
}

// checkRuntime wants each node to have loaded br_netfilter, overlay and
// vxlan (flannel's, so after the cluster phase), a CRI that reports the
// runtime and network ready, and runc under the systemd cgroup driver.
func checkRuntime(ctx context.Context, e Env, rec *lab.BuildRecord) []lab.Check {
	var cs []lab.Check
	for _, r := range rec.VMs {
		v, err := e.Lab.VM(r.Name)
		if err != nil || v.Role == lab.RoleUA {
			continue
		}
		var why []string
		for _, m := range []string{"br_netfilter", "overlay", "vxlan"} {
			if !slices.Contains(r.Modules, m) {
				why = append(why, m+" is not loaded")
			}
		}
		var info struct {
			Status struct{ Conditions []criCondition }
		}
		out, err := e.onVM(ctx, v, "sudo", "-n", "crictl", "info")
		if err == nil {
			err = json.Unmarshal(out, &info)
		}
		if err != nil {
			why = append(why, err.Error())
		}
		for _, cond := range []string{"RuntimeReady", "NetworkReady"} {
			if !slices.Contains(info.Status.Conditions, criCondition{cond, true}) {
				why = append(why, cond+" is not true")
			}
		}
		out, err = e.onVM(ctx, v, "sudo", "-n", "containerd", "config", "dump")
		if err != nil {
			why = append(why, err.Error())
		} else if !systemdCgroup(string(out)) {
			why = append(why, "SystemdCgroup is not true in the runc options")
		}
		cs = append(cs, result("runtime/"+v.Name, joinWhy(why)))
	}
	return cs
}

// criCondition is a condition crictl info reports.
type criCondition struct {
	Type   string
	Status bool
}

// systemdCgroup reports whether a containerd config dump sets
// SystemdCgroup = true in the table of the runc runtime's options.
func systemdCgroup(toml string) bool {
	in := false
	for l := range strings.Lines(toml) {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "[") {
			in = strings.HasSuffix(l, ".containerd.runtimes.runc.options]")
		} else if in && strings.Join(strings.Fields(l), " ") == "SystemdCgroup = true" {
			return true
		}
	}
	return false
}

func joinWhy(why []string) error {
	if len(why) == 0 {
		return nil
	}
	return errors.New(strings.Join(why, "; "))
}

// checkAddresses wants the IPv4 addresses of mgmt0 and media0 in each VM to
// be the inventory's, and the blackhole route for 192.0.2.0/24 in each ua
// VM.
func checkAddresses(ctx context.Context, e Env, _ *lab.BuildRecord) []lab.Check {
	var cs []lab.Check
	for _, v := range e.Lab.VMs {
		var why []string
		for _, ifc := range []struct {
			name string
			want []netip.Addr
		}{{"mgmt0", []netip.Addr{v.Mgmt}}, {"media0", v.Media}} {
			got, err := e.inetAddrs(ctx, v, ifc.name)
			if err != nil {
				why = append(why, err.Error())
			} else if !slices.Equal(got, ifc.want) {
				why = append(why, fmt.Sprintf("%s has %v, want %v", ifc.name, got, ifc.want))
			}
		}
		if v.Role == lab.RoleUA {
			var routes []struct{ Dst string }
			out, err := e.onVM(ctx, v, "ip", "-j", "route", "show", "type", "blackhole")
			if err == nil {
				err = json.Unmarshal(out, &routes)
			}
			if err != nil {
				why = append(why, err.Error())
			} else if !slices.ContainsFunc(routes, func(r struct{ Dst string }) bool { return r.Dst == "192.0.2.0/24" }) {
				why = append(why, "no blackhole route for 192.0.2.0/24")
			}
		}
		cs = append(cs, result("addresses/"+v.Name, joinWhy(why)))
	}
	return cs
}

// inetAddrs returns the IPv4 addresses of ifc in VM v, all /24, in order.
func (e Env) inetAddrs(ctx context.Context, v lab.VM, ifc string) ([]netip.Addr, error) {
	out, err := e.onVM(ctx, v, "ip", "-j", "addr", "show", ifc)
	var links []struct {
		AddrInfo []struct {
			Family, Local string
			Prefixlen     int
		} `json:"addr_info"`
	}
	if err == nil {
		err = json.Unmarshal(out, &links)
	}
	if err == nil && len(links) != 1 {
		err = fmt.Errorf("%s: ip addr show %s lists %d links", v.Name, ifc, len(links))
	}
	if err != nil {
		return nil, err
	}
	var as []netip.Addr
	for _, a := range links[0].AddrInfo {
		if a.Family != "inet" {
			continue
		}
		ip, err := netip.ParseAddr(a.Local)
		if err != nil || a.Prefixlen != 24 {
			return nil, fmt.Errorf("%s: %s has %s/%d", v.Name, ifc, a.Local, a.Prefixlen)
		}
		as = append(as, ip)
	}
	return as, nil
}

// checkBridge wants bridged frames on the lab bridges to skip the IP
// layer's hooks, judged on the newest host state up has read.
func checkBridge(_ context.Context, _ Env, rec *lab.BuildRecord) []lab.Check {
	if len(rec.HostStates) == 0 {
		return []lab.Check{result("bridge/"+lab.HostRole, errors.New("missing: no host state read"))}
	}
	_, why := rec.HostStates[len(rec.HostStates)-1].Bridge.LabOK([]string{lab.MgmtBridge, lab.MediaBridge})
	return []lab.Check{result("bridge/"+lab.HostRole, joinWhy(why))}
}

// checkKubelet reads from the API server the configuration each node's
// kubelet runs with, which must log at verbosity 4 with the systemd cgroup
// driver, and wants no -v flag on its command line: a flag overrides the
// file, and the file's hash would not show it. A refusal, an unreachable
// kubelet and wrong values are told apart.
func checkKubelet(ctx context.Context, e Env, _ *lab.BuildRecord) []lab.Check {
	cp, err := e.Lab.VM("cp")
	if err != nil {
		return []lab.Check{result("kubelet/cp", err)}
	}
	var cs []lab.Check
	for _, v := range e.Lab.VMs {
		if v.Role == lab.RoleUA {
			continue
		}
		var why []string
		out, err := e.onVM(ctx, cp, "sudo", "-n", "kubectl", "--kubeconfig", "/etc/kubernetes/admin.conf", "--request-timeout=1m", "get", "--raw", "/api/v1/nodes/"+v.Name+"/proxy/configz")
		var z struct {
			Kubeletconfig struct {
				CgroupDriver string
				Logging      struct{ Verbosity *int }
			}
		}
		switch {
		case err != nil && strings.Contains(err.Error(), "(Forbidden)"):
			why = append(why, "forbidden: "+err.Error())
		case err != nil:
			why = append(why, "unreachable: "+err.Error())
		case json.Unmarshal(out, &z) != nil:
			why = append(why, fmt.Sprintf("unreadable: configz %q", out))
		case z.Kubeletconfig.Logging.Verbosity == nil || *z.Kubeletconfig.Logging.Verbosity != 4 || z.Kubeletconfig.CgroupDriver != "systemd":
			why = append(why, fmt.Sprintf("differs: configz %s, want verbosity 4 and cgroupDriver systemd", out))
		}
		pid, err := e.onVM(ctx, v, "systemctl", "show", "-p", "MainPID", "--value", "kubelet")
		if err == nil {
			out, err = e.onVM(ctx, v, "cat", "/proc/"+strings.TrimSpace(string(pid))+"/cmdline")
		}
		if err != nil {
			why = append(why, err.Error())
		}
		for a := range strings.SplitSeq(string(out), "\x00") {
			if a == "--v" || strings.HasPrefix(a, "--v=") || strings.HasPrefix(a, "-v") {
				why = append(why, fmt.Sprintf("kubelet runs with %q", a))
			}
		}
		cs = append(cs, result("kubelet/"+v.Name, joinWhy(why)))
	}
	return cs
}

// Tests replace these: qemuUID is the user QEMU runs as, and openFile
// opens a file as the operator.
var (
	qemuUID = func() (uint32, error) {
		u, err := user.Lookup("libvirt-qemu")
		if err != nil {
			return 0, err
		}
		id, err := strconv.ParseUint(u.Uid, 10, 32)
		return uint32(id), err
	}
	openFile = func(p string) error {
		f, err := os.Open(p)
		if err == nil {
			_ = f.Close() // read-only
		}
		return err
	}
)

// checkFiles wants each VM's disk and seed, which hold keys and tokens,
// at mode 0600, owned by root or QEMU, and closed to the operator, who
// stands for any local account that is not QEMU. It records each file's
// owner.
func checkFiles(_ context.Context, e Env, rec *lab.BuildRecord) []lab.Check {
	quid, qerr := qemuUID()
	var cs []lab.Check
	for i, r := range rec.VMs {
		var why []string
		if qerr != nil {
			why = append(why, "QEMU user: "+qerr.Error())
		}
		for _, p := range []string{lab.DiskPath(r.Name), lab.SeedPath(r.Name)} {
			fi, err := lstat(p)
			if err != nil {
				why = append(why, err.Error())
				continue
			}
			st, _ := fi.Sys().(*syscall.Stat_t)
			if st == nil {
				why = append(why, p+": no owner")
				continue
			}
			rec.VMs[i].Secrets = append(rec.VMs[i].Secrets, lab.SecretFile{Name: path.Base(p), Mode: uint32(fi.Mode()), UID: st.Uid, GID: st.Gid, When: "checks"})
			if fi.Mode() != 0o600 {
				why = append(why, fmt.Sprintf("%s has mode %v, want 0600", p, fi.Mode()))
			}
			if st.Uid != 0 && (qerr != nil || st.Uid != quid) {
				why = append(why, fmt.Sprintf("%s is owned by uid %d, not root or QEMU", p, st.Uid))
			}
			if err := openFile(p); !errors.Is(err, fs.ErrPermission) {
				why = append(why, fmt.Sprintf("%s: the operator's open gave %v, want permission denied", p, err))
			}
		}
		cs = append(cs, result("files/"+r.Name, joinWhy(why)))
	}
	return cs
}

// checkForwarding wants net.ipv4.ip_forward on the host still 1 and equal
// to the first read of the build, and records the read.
func checkForwarding(_ context.Context, _ Env, rec *lab.BuildRecord) []lab.Check {
	b, err := fs.ReadFile(hostRoot, "proc/sys/net/ipv4/ip_forward")
	v, perr := strconv.Atoi(strings.TrimSpace(string(b)))
	switch {
	case err != nil:
	case perr != nil:
		err = fmt.Errorf("ip_forward reads %q", b)
	case len(rec.Forwarding) == 0:
		err = errors.New("missing: no ip_forward read before the build")
	case v != 1 || v != rec.Forwarding[0].Value:
		err = fmt.Errorf("ip_forward is %d, was %d at %s; want 1", v, rec.Forwarding[0].Value, rec.Forwarding[0].Phase)
	}
	if perr == nil {
		rec.Forwarding = append(rec.Forwarding, lab.ForwardRead{Phase: "after:checks", Value: v})
	}
	return []lab.Check{result("forwarding/"+lab.HostRole, err)}
}

// probeFrame sends one broadcast frame of EtherType 0x88b5 from media0
// with the interface's own source address, which the bridge accepts, and
// prints the bytes sent. The lab table counts it on the probe tap.
const probeFrame = `import socket
s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW)
s.bind(("media0", 0))
src = s.getsockname()[4]
print(s.send(b"\xff" * 6 + src + b"\x88\xb5" + bytes(46)))`

// SendProbeFrame reads the lab table's probe counter before and after
// ua-1 sends one probe frame.
func SendProbeFrame(ctx context.Context, e Env) (before, after uint64, err error) {
	read := func() (uint64, error) {
		out, err := e.sudo(ctx, "nft", "-j", "list", "table", "bridge", "dravoip_lab")
		if err != nil {
			return 0, err
		}
		return lab.ProbeCounter(out)
	}
	ua1, err := e.Lab.VM("ua-1")
	if err == nil {
		before, err = read()
	}
	var sent []byte
	if err == nil {
		sent, err = e.onVM(ctx, ua1, "sudo", "-n", "python3", "-I", "-c", probeFrame)
	}
	if err == nil && strings.TrimSpace(string(sent)) != "60" {
		err = fmt.Errorf("the probe frame script printed %q, want 60 bytes sent", sent)
	}
	if err == nil {
		after, err = read()
	}
	return before, after, err
}

// checkCounter wants the probe counter of the lab table to count the one
// frame ua-1 sends.
func checkCounter(ctx context.Context, e Env, _ *lab.BuildRecord) []lab.Check {
	before, after, err := SendProbeFrame(ctx, e)
	if err == nil && after != before+1 {
		err = fmt.Errorf("the probe counter went from %d to %d, want one more", before, after)
	}
	return []lab.Check{result("counter/ua-1", err)}
}

// ReadTracking reads chronyc -c tracking in v.
func ReadTracking(ctx context.Context, e Env, v lab.VM) (clock.Tracking, error) {
	out, err := e.onVM(ctx, v, "chronyc", "-c", "tracking")
	if err != nil {
		return clock.Tracking{}, err
	}
	return clock.ParseTracking(strings.TrimSpace(string(out)))
}

// waitConverged waits, as a run does, for chrony in v to converge on the
// lab host.
func waitConverged(ctx context.Context, e Env, v lab.VM) error {
	read := func(ctx context.Context) (clock.Tracking, error) { return ReadTracking(ctx, e, v) }
	p := clock.DefaultConvergeParams()
	c, err := clock.WaitConverged(ctx, read, p, e.Now, e.Sleep)
	if err == nil && !c.Converged {
		err = fmt.Errorf("chrony in %s did not converge in %v; last tracking %q", v.Name, p.MaxWait, c.Last.Line)
	}
	return err
}

// checkNTP wants ua-1, once its chrony has converged, to see the lab
// host as a stratum 10 server with no root delay or dispersion, and the
// host itself synced to a source.
func checkNTP(ctx context.Context, e Env, _ *lab.BuildRecord) []lab.Check {
	ua1, err := e.Lab.VM("ua-1")
	if err == nil {
		err = waitConverged(ctx, e, ua1)
	}
	var out []byte
	if err == nil {
		out, err = e.onVM(ctx, ua1, "sudo", "-n", "chronyc", "ntpdata", e.Lab.MgmtGateway.String())
	}
	var d lab.NTPData
	if err == nil {
		d, err = lab.ParseNTPData(string(out))
	}
	if err == nil && (d.Stratum != 10 || d.RootDelay != 0 || d.RootDispersion != 0) {
		err = fmt.Errorf("the lab host serves stratum %d, root delay %g s, root dispersion %g s; want 10, 0 and 0", d.Stratum, d.RootDelay, d.RootDispersion)
	}
	if err == nil {
		out, _, err = e.Exec(ctx, []string{"chronyc", "-c", "sources"}, nil)
	}
	if _, ok := lab.SelectedSource(string(out)); err == nil && !ok {
		err = errors.New("the lab host has no selected chrony source")
	}
	return []lab.Check{result("ntp/ua-1", err)}
}

// recordEpsilon returns the largest ε_rel of a probe record at rate bound
// lab.BuildRateBound. The window starts 50 ms after the first answered
// probe, so that each reading has probes on both sides.
func recordEpsilon(r clock.Record) (time.Duration, error) {
	first, last := int64(-1), int64(-1)
	for _, p := range r.Probes {
		if p.Lost {
			continue
		}
		if first < 0 {
			first = p.T1
		}
		last = p.T1
	}
	if first < 0 {
		return 0, errors.New("no probe was answered")
	}
	eps, err := clock.PreRun(r.Probes, first+50_000_000, last, lab.BuildRateBound)
	return time.Duration(eps), err
}

// checkEpsilon probes ua-1's responder from the host for 10 s and wants
// ε_rel within lab.BuildEpsilonMax.
func checkEpsilon(ctx context.Context, e Env, rec *lab.BuildRecord) []lab.Check {
	// labctl check runs it again; each run keeps its own record.
	file := filepath.Join(e.StateDir, "builds", rec.BuildID, "checks-probe-"+e.Now().UTC().Format("20060102T150405Z")+".txt")
	ua1, err := e.Lab.VM("ua-1")
	var p lab.Proc
	var stderr bytes.Buffer
	var probe string
	if err == nil {
		probe, err = besideLabctl("probe")
	}
	if err == nil {
		p, err = e.Start(ctx, []string{probe, ua1.Mgmt.String(), "9500", "2000", file}, io.Discard, &stderr)
	}
	if err == nil {
		serr := e.Sleep(ctx, 10*time.Second)
		ierr := p.Interrupt()
		code, werr := p.Wait()
		if err = errors.Join(serr, ierr, werr); err == nil && code != 0 {
			// Its record may hold only the probes before the failure.
			err = fmt.Errorf("probe exited %d: %q", code, bytes.TrimSpace(stderr.Bytes()))
		}
	}
	var r clock.Record
	if err == nil {
		var f *os.File
		if f, err = os.Open(file); err == nil {
			r, err = clock.ParseProbes(f)
			_ = f.Close() // read-only
		}
	}
	var eps time.Duration
	if err == nil {
		eps, err = recordEpsilon(r)
	}
	if err == nil && eps > lab.BuildEpsilonMax {
		err = fmt.Errorf("ε_rel reached %v, over %v", eps, lab.BuildEpsilonMax)
	}
	return []lab.Check{result("epsilon/ua-1", err)}
}

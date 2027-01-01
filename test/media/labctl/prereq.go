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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	labfiles "github.com/thc1006/dra-voip/hack/lab"
	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// mountOf returns the file system of p, its nearest existing ancestor if
// p is not there yet: device, free KiB for the operator and free inodes.
// Tests replace it.
var mountOf = func(p string) (dev uint64, availKiB, inodes int64, err error) {
	for {
		var st syscall.Stat_t
		if err = syscall.Stat(p, &st); err == nil {
			var fsst syscall.Statfs_t
			if err = syscall.Statfs(p, &fsst); err != nil {
				return 0, 0, 0, err
			}
			return uint64(st.Dev), int64(fsst.Bavail) * int64(fsst.Bsize) / 1024, int64(fsst.Ffree), nil
		}
		if !errors.Is(err, fs.ErrNotExist) || p == filepath.Dir(p) {
			return 0, 0, 0, err
		}
		p = filepath.Dir(p)
	}
}

func hexSHA256(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// readHostInt reads one integer file under hostRoot, such as
// proc/sys/net/ipv4/ip_forward.
func readHostInt(name string) (int64, error) {
	b, err := fs.ReadFile(hostRoot, name)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
}

// ReadHostState reads the lab host without writing anything. HostState
// keeps only hashes and a count of outputs that name other people's
// tables, rules and routes; HostRaw has them whole, for host/. The read
// of before:prereq also lists /etc as the baseline of the residue check.
func ReadHostState(ctx context.Context, e Env, phase string) (lab.HostState, HostRaw, error) {
	s := lab.HostState{At: e.Now().UTC(), Phase: phase}
	raw := HostRaw{Phase: phase}
	var err error
	run := func(argv ...string) []byte {
		if err != nil {
			return nil
		}
		var out []byte
		out, _, err = e.Exec(ctx, argv, nil)
		if err != nil {
			err = fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
		}
		return out
	}
	sudo := func(argv ...string) []byte {
		if err != nil {
			return nil
		}
		var out []byte
		out, err = e.sudo(ctx, argv...)
		return out
	}
	raw.Ruleset = sudo("nft", "-s", "list", "ruleset")
	raw.Tables = sudo("nft", "list", "tables")
	raw.IPRule = run("ip", "rule")
	raw.Table52 = run("ip", "-j", "route", "show", "table", "52")
	// Table 52 is Tailscale's and may be gone.
	if lab.NoRouteTable(raw.Table52, err) {
		err = nil
	}
	lsmod := run("lsmod")
	nftJSON := sudo("nft", "-j", "list", "ruleset")
	version := run("env", "LC_ALL=C", "virsh", "-c", e.URI, "version")
	holds := run("apt-mark", "showhold")
	if err != nil {
		return s, raw, err
	}
	tables, err := tableLines(raw.Tables)
	if err != nil {
		return s, raw, err
	}
	s.TableCount = len(tables)
	s.TablesSHA256, s.RulesetSHA256 = hexSHA256(raw.Tables), hexSHA256(raw.Ruleset)
	s.IPRuleSHA256, s.Table52SHA256 = hexSHA256(raw.IPRule), hexSHA256(raw.Table52)
	if s.Bridge, err = readBridge(ctx, e, string(lsmod), nftJSON); err != nil {
		return s, raw, err
	}
	if s.Kernel, err = lab.ReadKernelState(hostRoot); err != nil {
		return s, raw, err
	}
	if s.Libvirt, s.QEMU, err = parseVirshVersion(string(version)); err != nil {
		return s, raw, err
	}
	s.AptHolds = strings.Fields(string(holds))
	fwd, err := readHostInt("proc/sys/net/ipv4/ip_forward")
	if err != nil {
		return s, raw, err
	}
	s.IPv4Forward = int(fwd)
	if s.MemAvailableKiB, err = memAvailable(); err != nil {
		return s, raw, err
	}
	if s.Free, err = freeSpace(e); err != nil {
		return s, raw, err
	}
	if phase == prereqPhase {
		in, err := gatherEtc(ctx, e, Baseline{})
		if err != nil {
			return s, raw, err
		}
		raw.EtcBaseline, err = json.MarshalIndent(etcBaseline{AppArmor: in.AppArmorFiles, Qemu: in.QemuFiles}, "", "  ")
		if err != nil {
			return s, raw, err
		}
	}
	return s, raw, nil
}

// readBridge reads the bridge netfilter state: the modules, the global
// settings, those of each lab bridge that exists, and conntrack in the
// bridge family.
func readBridge(ctx context.Context, e Env, lsmod string, nftJSON []byte) (bridgenf.State, error) {
	var s bridgenf.State
	var err error
	s.BrNetfilterLoaded, s.NFConntrackBridgeLoaded = bridgenf.ParseLsmod(lsmod)
	if s.Global, err = bridgenf.ReadGlobal(func(name string) ([]byte, error) {
		return fs.ReadFile(hostRoot, "proc/sys/net/bridge/"+name)
	}); err != nil {
		return s, err
	}
	for _, br := range []string{lab.MgmtBridge, lab.MediaBridge} {
		if _, err := fs.Stat(hostRoot, "sys/class/net/"+br); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		out, _, err := e.Exec(ctx, []string{"ip", "-d", "-j", "link", "show", br}, nil)
		if err != nil {
			return s, fmt.Errorf("ip link show %s: %w", br, err)
		}
		name, flags, err := bridgenf.ParseLink(out)
		if err != nil {
			return s, err
		}
		if s.Bridges == nil {
			s.Bridges = map[string]bridgenf.Flags{}
		}
		s.Bridges[name] = flags
	}
	s.BridgeCtRules, err = bridgenf.BridgeCtRules(nftJSON)
	return s, err
}

// parseVirshVersion returns the libvirt and QEMU versions virsh version
// prints in the C locale.
func parseVirshVersion(out string) (libvirt, qemu string, err error) {
	for l := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "Using library: libvirt "); ok {
			libvirt = v
		}
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "Running hypervisor: QEMU "); ok {
			qemu = v
		}
	}
	if libvirt == "" || qemu == "" {
		return "", "", fmt.Errorf("virsh version printed no libvirt and QEMU version: %q", out)
	}
	return libvirt, qemu, nil
}

func memAvailable() (int64, error) {
	b, err := fs.ReadFile(hostRoot, "proc/meminfo")
	if err != nil {
		return 0, err
	}
	for l := range strings.Lines(string(b)) {
		if f := strings.Fields(l); len(f) == 3 && f[0] == "MemAvailable:" && f[2] == "kB" {
			return strconv.ParseInt(f[1], 10, 64)
		}
	}
	return 0, errors.New("/proc/meminfo has no MemAvailable in kB")
}

// freeSpace groups the image, state and evidence directories by file
// system.
func freeSpace(e Env) ([]lab.MountFree, error) {
	var free []lab.MountFree
	var devs []uint64
	for _, r := range []struct{ role, path string }{{"image", lab.ImageDir}, {"state", e.StateDir}, {"evidence", e.EvidenceDir}} {
		dev, avail, inodes, err := mountOf(r.path)
		if err != nil {
			return nil, fmt.Errorf("free space of the %s directory: %w", r.role, err)
		}
		if i := slices.Index(devs, dev); i >= 0 {
			free[i].Roles = append(free[i].Roles, r.role)
			continue
		}
		devs = append(devs, dev)
		free = append(free, lab.MountFree{Roles: []string{r.role}, AvailKiB: avail, InodesFree: inodes})
	}
	return free, nil
}

// Versions of libvirt and QEMU the lab was designed and measured on.
const (
	wantLibvirt = "11.3.0"
	wantQEMU    = "10.0.13"
	// localRefID is the Reference ID chronyc tracking prints on the lab
	// host, 127.127.1.1.
	localRefID = "7F7F0101"
	// libvirtIdleWait bounds the wait for libvirtd to exit idle.
	libvirtIdleWait = 10 * time.Minute
)

// prereq decides, reading only, whether a lab may be built: no build in
// StateDir, no lab resource on the host, and a host as the lab needs it.
// It returns the host state as read before the build.
func prereq(ctx context.Context, e Env) (lab.HostState, HostRaw, error) {
	s, err := LoadState(e.StateDir)
	if err != nil {
		return lab.HostState{}, HostRaw{}, err
	}
	for _, a := range []*Attempt{s.Current, s.Pending} {
		if a != nil {
			return lab.HostState{}, HostRaw{}, fmt.Errorf("precondition/not-clean: %s holds lab build %s (%s); run labctl down first",
				e.StateDir, a.StateFile.BuildID, a.StateFile.State)
		}
	}
	if err := waitLibvirtTables(ctx, e); err != nil {
		return lab.HostState{}, HostRaw{}, err
	}
	f, err := Discover(ctx, e)
	if err != nil {
		return lab.HostState{}, HostRaw{}, fmt.Errorf("precondition/not-clean: %w", err)
	}
	v, err := Classify(ctx, e, f, s)
	if err != nil {
		return lab.HostState{}, HostRaw{}, fmt.Errorf("precondition/not-clean: %w", err)
	}
	var why []string
	if n := len(f.Domains) + len(f.Networks) + len(f.Files); n > 0 || f.Table.Present {
		why = append(why, fmt.Sprintf("precondition/not-clean: the host holds lab resources (%d, table %t)", n, f.Table.Present))
	}
	for _, u := range slices.Concat(v.Unknown, v.Foreign, v.Consumers) {
		why = append(why, "precondition/not-clean: "+u)
	}
	if len(why) > 0 {
		return lab.HostState{}, HostRaw{}, errors.New(strings.Join(why, "\n"))
	}
	hs, raw, err := ReadHostState(ctx, e, prereqPhase)
	if err != nil {
		return hs, raw, err
	}
	if why = append(checkHost(ctx, e, hs, raw), checkSpace(hs, e.Lab)...); len(why) > 0 {
		return hs, raw, errors.New(strings.Join(why, "\n"))
	}
	return hs, raw, nil
}

// waitLibvirtTables waits, before any virsh call, until libvirtd exits
// idle if either libvirt_network table is missing: a new libvirtd makes
// both, and a build must not start with half of them.
func waitLibvirtTables(ctx context.Context, e Env) error {
	out, err := e.sudo(ctx, "nft", "list", "tables")
	if err != nil {
		return err
	}
	tables, err := tableLines(out)
	if err != nil {
		return err
	}
	if slices.Contains(tables, "table ip libvirt_network") && slices.Contains(tables, "table ip6 libvirt_network") {
		return nil
	}
	deadline := e.Now().Add(libvirtIdleWait)
	for {
		// systemctl is-active exits 3 for inactive.
		out, _, err := e.Exec(ctx, []string{"systemctl", "is-active", "libvirtd"}, nil)
		if _, exited := errors.AsType[*lab.ExitError](err); err != nil && !exited {
			return err
		}
		if strings.TrimSpace(string(out)) == "inactive" {
			return nil
		}
		if !e.Now().Before(deadline) {
			return fmt.Errorf("precondition/libvirt-tables: a libvirt_network table is missing and libvirtd did not exit idle in %v", libvirtIdleWait)
		}
		if err := e.Sleep(ctx, 5*time.Second); err != nil {
			return err
		}
	}
}

// checkHost returns every reason the host read in hs and raw is unfit,
// except too little space, some of which a running lab holds.
func checkHost(ctx context.Context, e Env, hs lab.HostState, raw HostRaw) []string {
	var why []string
	bad := func(item, format string, a ...any) {
		why = append(why, "precondition/"+item+": "+fmt.Sprintf(format, a...))
	}
	if hs.Libvirt != wantLibvirt || hs.QEMU != wantQEMU {
		bad("libvirt", "libvirt %s and QEMU %s, want %s and %s", hs.Libvirt, hs.QEMU, wantLibvirt, wantQEMU)
	}
	if conf, err := fs.ReadFile(hostRoot, "etc/libvirt/network.conf"); err != nil || !nftBackend(string(conf)) {
		bad("firewall-backend", "/etc/libvirt/network.conf does not set firewall_backend = \"nftables\" (%v)", err)
	}
	// The lab bridges come with the networks; here only the global
	// settings and conntrack count.
	_, reasons := hs.Bridge.LabOK(nil)
	if reasons = slices.DeleteFunc(reasons, func(r string) bool { return r == "no bridge to check" }); len(reasons) > 0 {
		bad("bridge-netfilter", "%s", strings.Join(reasons, "; "))
	}
	if hs.Kernel.Tainted != 0 {
		bad("taint", "kernel taint mask is %d", hs.Kernel.Tainted)
	}
	if hs.IPv4Forward != 1 {
		bad("ip-forward", "net.ipv4.ip_forward is %d; libvirt sets it to 1 when it starts lab-mgmt, a host-wide change the operator must decide on, and labctl does not make it", hs.IPv4Forward)
	}
	// With any other value a VM's page fault can wait for memory compaction.
	defrag, err := fs.ReadFile(hostRoot, "sys/kernel/mm/transparent_hugepage/defrag")
	if v := strings.TrimSpace(string(defrag)); !strings.Contains(v, "[defer]") && !strings.Contains(v, "[never]") {
		bad("thp-defrag", "/sys/kernel/mm/transparent_hugepage/defrag is %q, want [defer] or [never] (%v)", v, err)
	}
	if src, _, err := e.Exec(ctx, []string{"chronyc", "-c", "sources"}, nil); err != nil {
		bad("chrony", "chronyc sources: %v", err)
	} else if _, ok := lab.SelectedSource(string(src)); !ok {
		bad("chrony", "chrony has no selected source")
	}
	if tr, _, err := e.Exec(ctx, []string{"chronyc", "-c", "tracking"}, nil); err != nil {
		bad("chrony", "chronyc tracking: %v", err)
	} else if id, _, _ := strings.Cut(string(tr), ","); id != localRefID {
		bad("chrony", "chrony tracks reference %q, not %s", id, localRefID)
	}
	if over, err := Table52Overlap(raw.Table52, e.Lab); err != nil || len(over) > 0 {
		bad("table52", "routing table 52 overlaps the lab networks: %v %v", over, err)
	}
	return append(why, checkLibvirtTables(ctx, e, raw.Tables)...)
}

// nftBackend reports whether network.conf sets firewall_backend to
// "nftables". libvirt takes the first uncommented line of a key.
func nftBackend(conf string) bool {
	for l := range strings.Lines(conf) {
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if ok && strings.TrimSpace(k) == "firewall_backend" {
			return strings.TrimSpace(v) == `"nftables"`
		}
	}
	return false
}

// Table52Overlap returns the routes of ip -j route show table 52 that
// overlap a lab network; default is 0.0.0.0/0.
func Table52Overlap(js []byte, l lab.Lab) ([]string, error) {
	var routes []struct {
		Dst string `json:"dst"`
	}
	if err := json.Unmarshal(js, &routes); err != nil {
		return nil, fmt.Errorf("table 52: %w", err)
	}
	var over []string
	for _, r := range routes {
		dst := r.Dst
		if dst == "default" {
			dst = "0.0.0.0/0"
		} else if !strings.Contains(dst, "/") {
			dst += "/32"
		}
		p, err := netip.ParsePrefix(dst)
		if err != nil {
			return nil, fmt.Errorf("table 52 route %q: %w", r.Dst, err)
		}
		if p.Overlaps(l.MgmtPrefix) || p.Overlaps(l.MediaPrefix) {
			over = append(over, r.Dst)
		}
	}
	return over, nil
}

// checkLibvirtTables refuses a libvirt_network table that is not the
// empty template while no libvirt network is active: the build uses both.
func checkLibvirtTables(ctx context.Context, e Env, tablesOut []byte) []string {
	active, err := e.virshList(ctx, "net-list", "--name")
	if err != nil {
		return []string{"precondition/libvirt-tables: " + err.Error()}
	}
	if len(active) > 0 {
		return nil
	}
	tmpl, err := labfiles.EmptyLibvirtTable()
	if err != nil {
		return []string{"precondition/libvirt-tables: " + err.Error()}
	}
	text := string(tmpl)
	for strings.HasPrefix(text, "#") {
		_, text, _ = strings.Cut(text, "\n")
	}
	var why []string
	for _, fam := range []string{"ip", "ip6"} {
		// A missing table was waited for: the next libvirtd makes it.
		if !strings.Contains(string(tablesOut), "table "+fam+" libvirt_network\n") {
			continue
		}
		got, err := e.sudo(ctx, "nft", "-s", "list", "table", fam, "libvirt_network")
		if want := strings.Replace(text, "table ip ", "table "+fam+" ", 1); err != nil || string(got) != want {
			why = append(why, fmt.Sprintf("precondition/libvirt-tables: table %s libvirt_network is not the empty template while no libvirt network is active (%v)", fam, err))
		}
	}
	return why
}

// The memory a build needs besides the VMs' own: per VM, what QEMU holds
// outside guest memory (75 to 140 MiB measured), and for the host labctl,
// which holds about 0.93 GiB while it loads the image archives, and the
// libvirt daemons. Both are about twice the measured use.
const (
	vmOverheadMiB   = 256
	hostOverheadMiB = 2048
	// minFreeInodes is per file system, a starting value.
	minFreeInodes = 100_000
)

// memNeedKiB is the MemAvailable a build of l needs: the VMs may touch
// all of their memory, and nothing returns it to the host.
func memNeedKiB(l lab.Lab) int64 {
	mib := int64(hostOverheadMiB)
	for _, v := range l.VMs {
		mib += int64(v.MemoryMiB) + vmOverheadMiB
	}
	return mib << 10
}

// minFreeKiB is what each lab directory needs on its file system: twice
// the use measured on the lab host, rounded up to a whole GiB. Paths on
// one file system add up.
var minFreeKiB = map[string]int64{
	"image":    27 << 20, // 13.4 GiB: the image directory two days after a build
	"state":    5 << 20,  // 2.4 GiB: copies of the base, archives and records
	"evidence": 3 << 20,  // 1.1 GiB: the 78 runs of a G0b baseline suite
}

// checkSpace returns why memory, space or inodes are short for l.
func checkSpace(hs lab.HostState, l lab.Lab) []string {
	var why []string
	if need := memNeedKiB(l); hs.MemAvailableKiB < need {
		why = append(why, fmt.Sprintf("precondition/memory: MemAvailable is %d KiB, a build needs %d", hs.MemAvailableKiB, need))
	}
	return append(why, checkMounts(hs.Free)...)
}

// checkMounts returns why space or inodes are short on each file system.
func checkMounts(free []lab.MountFree) []string {
	var why []string
	for _, m := range free {
		var need int64
		for _, r := range m.Roles {
			need += minFreeKiB[r]
		}
		if m.AvailKiB < need {
			why = append(why, fmt.Sprintf("precondition/disk-space: the file system of the %s directories has %d KiB free, a build needs %d",
				strings.Join(m.Roles, " and "), m.AvailKiB, need))
		}
		if m.InodesFree < minFreeInodes {
			why = append(why, fmt.Sprintf("precondition/inodes: the file system of the %s directories has %d free inodes, a build needs %d",
				strings.Join(m.Roles, " and "), m.InodesFree, minFreeInodes))
		}
	}
	return why
}

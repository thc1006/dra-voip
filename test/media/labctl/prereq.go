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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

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

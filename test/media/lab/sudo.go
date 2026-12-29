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

// The root allowlist only keeps the lab tools from writing a wrong command
// as root. It is no security boundary: the check runs in the same process
// as the caller, the lab host's sudoers allows more, and the libvirt group
// can already define a domain that mounts any path.

package lab

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/thc1006/dra-voip/test/media/nat"
)

// SudoCall is a command to run as root on the lab host.
type SudoCall struct {
	Argv  []string
	Stdin []byte
}

// fixedRoot are the root commands that take no arguments of their own.
var fixedRoot = [][]string{
	{"nft", "-j", "list", "table", "bridge", "dravoip_lab"},
	{"nft", "-s", "list", "table", "bridge", "dravoip_lab"},
	{"nft", "delete", "table", "bridge", "dravoip_lab"},
	{"nft", "list", "tables"},
	{"nft", "-s", "list", "table", "ip", "libvirt_network"},
	{"nft", "-s", "list", "table", "ip6", "libvirt_network"},
	{"nft", "-s", "list", "ruleset"},
	{"nft", "-j", "list", "ruleset"},
	{"iptables-save"},
	{"ip6tables-save"},
	{"cat", "--", "/sys/kernel/security/apparmor/profiles"},
	{"tcpdump", "--version"},
}

var (
	bootVersion = regexp.MustCompile(`^[A-Za-z0-9.+-]{1,64}$`)
	qemuName    = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	cursor      = regexp.MustCompile(`^[a-z0-9=;]{1,256}$`)
)

// under returns p's path below dir, compared by path parts, not by string
// prefix. p must be absolute and equal to its filepath.Clean form.
func under(dir, p string) ([]string, bool) {
	if !filepath.IsAbs(p) || p != filepath.Clean(p) || p == "/" {
		return nil, false
	}
	d, parts := strings.Split(dir, "/"), strings.Split(p, "/")
	if len(parts) <= len(d) || !slices.Equal(parts[:len(d)], d) {
		return nil, false
	}
	return parts[len(d):], true
}

// labFile returns the class of p, a file of a lab VM in ImageDir: disk,
// seed, serial (with rotated logs, one digit), or boot under ImageDir/boot.
func labFile(p string) string {
	rel, ok := under(ImageDir, p)
	switch {
	case !ok:
		return ""
	case len(rel) == 2 && rel[0] == "boot":
		for _, prefix := range []string{"vmlinuz-", "initrd.img-"} {
			if v, ok := strings.CutPrefix(rel[1], prefix); ok && bootVersion.MatchString(v) {
				return "boot"
			}
		}
		return ""
	case len(rel) != 1:
		return ""
	}
	for _, vm := range VMNames() {
		switch name := rel[0]; {
		case name == vm+".qcow2":
			return "disk"
		case name == vm+"-seed.iso":
			return "seed"
		case name == vm+"-serial.log", len(name) == len(vm)+13 && strings.HasPrefix(name, vm+"-serial.log.") && name[len(name)-1] >= '0' && name[len(name)-1] <= '9':
			return "serial"
		}
	}
	return ""
}

// appArmorFiles reports whether p is the list of files that libvirt keeps
// beside a lab VM's AppArmor profile.
func appArmorFiles(p string) bool {
	return slices.ContainsFunc(VMNames(), func(vm string) bool {
		u, err := VMUUID(vm)
		return err == nil && p == "/etc/apparmor.d/libvirt/libvirt-"+u+".files"
	})
}

// labDir reports whether p is ImageDir or ImageDir/boot.
func labDir(p string) bool {
	return p == ImageDir || p == ImageDir+"/boot"
}

// captureIfaces are the interfaces tcpdump may capture on: the two lab
// bridges, the two taps of each VM and the injection point's tap.
func captureIfaces() []string {
	ifs := []string{MediaBridge, MgmtBridge, InjectorTap}
	for _, vm := range VMNames() {
		ifs = append(ifs, MgmtTap(vm), MediaTap(vm))
	}
	return ifs
}

// Sudo returns c as sudo -n -- argv if argv is on the root allowlist, with
// Stdin unchanged.
func Sudo(c SudoCall, stateDir string) (SudoCall, error) {
	if err := allowed(c, stateDir); err != nil {
		return SudoCall{}, fmt.Errorf("not on the root allowlist: %q: %w", c.Argv, err)
	}
	return SudoCall{Argv: append([]string{"sudo", "-n", "--"}, c.Argv...), Stdin: c.Stdin}, nil
}

func allowed(c SudoCall, stateDir string) error {
	a := c.Argv
	if slices.ContainsFunc(fixedRoot, func(f []string) bool { return slices.Equal(f, a) }) {
		return nil
	}
	n := len(a)
	switch {
	case n == 0:
		return fmt.Errorf("empty command")
	case slices.Equal(a, []string{"nft", "-f", "-"}):
		if len(c.Stdin) == 0 {
			return fmt.Errorf("nft -f - without input")
		}
		return LintTable(string(c.Stdin), labTaps())
	case n == 5 && a[0] == "install" && a[1] == "-d" && a[2] == "-m" && a[3] == "0711" && labDir(a[4]):
		return nil
	case n == 9 && a[0] == "install" && a[1] == "-m" && slices.Equal(a[3:7], []string{"-o", "root", "-g", "root"}):
		return installFile(a[2], a[7], a[8], stateDir)
	case n == 4 && slices.Equal(a[:3], []string{"ls", "-1A", "--"}) && labDir(a[3]):
		return nil
	case n == 4 && slices.Equal(a[:3], []string{"rm", "-f", "--"}) && (labFile(a[3]) != "" || appArmorFiles(a[3])):
		return nil
	case n == 3 && slices.Equal(a[:2], []string{"rmdir", "--"}) && labDir(a[2]):
		return nil
	case n == 3 && slices.Equal(a[:2], []string{"sha256sum", "--"}):
		if labFile(a[2]) != "" {
			return nil
		}
		if rel, ok := under("/etc/libvirt/qemu", a[2]); ok && !slices.ContainsFunc(rel, func(s string) bool { return !qemuName.MatchString(s) }) {
			return nil
		}
	case n == 3 && slices.Equal(a[:2], []string{"cat", "--"}) && labFile(a[2]) == "serial":
		return nil
	case n == 2 && a[1] == "-netlink":
		// It loads each rule it reads, which the caller checks with
		// LintInjection.
		if bin, err := Tool("nftclock"); err != nil || a[0] != bin {
			return fmt.Errorf("nftclock %s is not the one beside this tool: %v", a[0], err)
		}
		return nil
	case n == 11 && a[0] == "tcpdump" && a[1] == "-i" && slices.Equal(a[3:], []string{"--immediate-mode", "-B", "16384", "-s", "0", "-U", "-w", "-"}):
		if slices.Contains(captureIfaces(), a[2]) {
			return nil
		}
	case n >= 6 && a[0] == "journalctl" && journal(a):
		return nil
	case n >= 6 && a[0] == "tc" && netemCall(a):
		return nil
	case slices.ContainsFunc(slices.Concat(G0b().InjectorUp(), InjectorDown()), func(c []string) bool { return slices.Equal(c, a) }):
		return nil
	case n > 4 && slices.Equal(a[:4], InjectorExec()):
		// The injector checks its own arguments.
		if bin, err := Tool("injector"); err != nil || a[4] != bin {
			return fmt.Errorf("injector %s is not the one beside this tool: %v", a[4], err)
		}
		return nil
	}
	return fmt.Errorf("no rule matches")
}

// netemCall reports whether a is a command of NetemAdd, NetemReads or
// NetemDel on the media tap of a ua VM, with addresses of the media
// network or any source, the UAs' RTP port and a netem that Check passes,
// or NetemFilter's for one source and the ports a NAT rewrites to, or for
// any source and SecondRTPPort.
func netemCall(a []string) bool {
	i := slices.Index(a, "dev")
	if i < 0 || i+1 == len(a) {
		return false
	}
	tap := a[i+1]
	vm, err := G0b().VM(strings.TrimPrefix(tap, "lm-"))
	if err != nil || vm.Role != RoleUA || tap != MediaTap(vm.Name) {
		return false
	}
	var src, dst netip.Prefix
	media := G0b().MediaPrefix
	switch len(a) {
	case 32:
		src, _ = netip.ParsePrefix(a[15])
		dst, _ = netip.ParsePrefix(a[19])
		if src.Bits() != 32 || !media.Contains(src.Addr()) {
			return false
		}
	case 28:
		// A filter of any source.
		dst, _ = netip.ParsePrefix(a[15])
	}
	if (len(a) == 32 || len(a) == 28) && (dst.Bits() != 32 || !media.Contains(dst.Addr())) {
		return false
	}
	n := DefaultNetem
	if len(a) == 15 {
		// A value Sscanf reads loosely fails the comparison below.
		if _, err := fmt.Sscanf(a[13]+" "+a[14], "%dms %dms", &n.DelayMs, &n.JitterMs); err != nil || n.Check() != nil {
			return false
		}
	}
	cmds := slices.Concat(NetemAdd(tap, src.Addr(), dst.Addr(), uaRTPPort, n), NetemReads(tap), [][]string{NetemDel(tap)})
	if src.IsValid() {
		cmds = append(cmds, NetemFilter(tap, src.Addr(), dst.Addr(), nat.RewriteMin, NATMask))
	} else {
		cmds = append(cmds, NetemFilter(tap, netip.Addr{}, dst.Addr(), SecondRTPPort, RTPMask))
	}
	return slices.ContainsFunc(cmds, func(c []string) bool { return slices.Equal(c, a) })
}

// uaRTPPort is the RTP port of every UA of topology.G0b.
const uaRTPPort = 4000

// SecondRTPPort is a UA's RTP port in its second call of a run.
const SecondRTPPort = 4100

// executable is os.Executable; tests replace it.
var executable = os.Executable

// Tool is lab tool name, which lab.sh pushed beside the running one.
func Tool(name string) (string, error) {
	exe, err := executable()
	return filepath.Join(filepath.Dir(exe), name), err
}

// labTaps are the taps the lab table may name: lm-<vm> of each VM.
func labTaps() []string {
	var taps []string
	for _, vm := range VMNames() {
		taps = append(taps, MediaTap(vm))
	}
	return taps
}

// fileUID returns the owner of a file; tests replace it.
var fileUID = func(fi os.FileInfo) uint32 { return fi.Sys().(*syscall.Stat_t).Uid }

// installFile allows install -m MODE -o root -g root SRC DST. The mode is
// fixed by the class of DST: 0644 for the Debian boot files, 0600 for disks
// and seeds, which hold cluster certificates and host keys. SRC must be a
// regular file of the caller's under stateDir, reached without symlinks;
// otherwise a -state of / would let it copy a file only root can read.
func installFile(mode, src, dst, stateDir string) error {
	switch class := labFile(dst); {
	case class == "boot" && mode == "0644", (class == "disk" || class == "seed") && mode == "0600":
	default:
		return fmt.Errorf("install mode %s does not fit %s", mode, dst)
	}
	if _, ok := under(stateDir, src); !ok || !filepath.IsAbs(stateDir) || stateDir != filepath.Clean(stateDir) {
		return fmt.Errorf("install source %s is not under %s", src, stateDir)
	}
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("install source %s is not a regular file", src)
	}
	if real, err := filepath.EvalSymlinks(src); err != nil || real != src {
		return fmt.Errorf("install source %s is reached through a symlink", src)
	}
	if uid := fileUID(fi); uid != uint32(os.Getuid()) {
		return fmt.Errorf("install source %s belongs to uid %d, not %d", src, uid, os.Getuid())
	}
	return nil
}

// journal reports whether a is one of the four journalctl shapes: the
// starting cursor, the identity and time of each entry from it, and the
// messages of the kernel and of chrony after it. None prints host names,
// and none filters by a clock that may have jumped.
func journal(a []string) bool {
	tail := func(i int, fields string) bool {
		return slices.Equal(a[i:], []string{"-o", "json", "--output-fields=" + fields})
	}
	switch len(a) {
	case 6:
		return slices.Equal(a[1:3], []string{"-n", "1"}) && tail(3, "_BOOT_ID") ||
			a[1] == "--cursor" && cursor.MatchString(a[2]) && tail(3, "_BOOT_ID")
	case 7:
		return a[1] == "_TRANSPORT=kernel" && a[2] == "--after-cursor" && cursor.MatchString(a[3]) && tail(4, "MESSAGE")
	case 8:
		return slices.Equal(a[1:4], []string{"-u", "chrony", "--after-cursor"}) && cursor.MatchString(a[4]) && tail(5, "MESSAGE")
	}
	return false
}

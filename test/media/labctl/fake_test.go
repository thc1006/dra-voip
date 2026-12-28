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
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

const testCommit = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// fakeHost is a lab host for tests. virsh and the root commands act on its
// domains, networks and tables, and every argv is recorded. fail makes an
// argv, joined by spaces, fail before it acts; out gives it a fixed
// output.
type fakeHost struct {
	t        *testing.T
	mu       sync.Mutex
	domains  map[string]*fakeDomain
	networks map[string]*fakeNetwork
	// tables are the lines of nft list tables but the lab table, which is
	// loaded while labTable, its nft -s listing, is set.
	tables   []string
	labTable string
	// libvirt is nft -s list table <family> libvirt_network by family;
	// iptables is what iptables-save and ip6tables-save print.
	libvirt  map[string]string
	iptables string
	// appArmor maps the files of /etc/apparmor.d/libvirt to their text;
	// qemu maps paths under /etc/libvirt/qemu to f and the text, d or l.
	appArmor, qemu map[string]string
	// runNetwork are the entries of /run/libvirt/network.
	runNetwork []string
	profiles   string
	// files are lab.ImageDir and what is under it; lstatErr fails Lstat.
	files    map[string]fakeFile
	lstatErr map[string]error
	fail     map[string]error
	out      map[string]string
	// before runs just before the argv it is keyed by, as if the host
	// changed in between; noop makes an argv answer 0 and do nothing.
	before map[string]func()
	noop   map[string]bool
	calls  [][]string
}

type fakeDomain struct {
	uuid, state      string
	persistent       bool
	xml, inactiveXML string
}

type fakeNetwork struct {
	uuid, bridge, build string
	active              bool
}

// fakeFile is a file of the fake host; blocks are the 512-byte blocks it
// takes.
type fakeFile struct {
	mode     fs.FileMode
	uid, gid uint32
	blocks   int64
}

// newFakeHost also makes lstat read the fake files until the test ends.
func newFakeHost(t *testing.T) *fakeHost {
	h := &fakeHost{t: t, domains: map[string]*fakeDomain{}, networks: map[string]*fakeNetwork{},
		libvirt: map[string]string{}, appArmor: map[string]string{}, qemu: map[string]string{}, files: map[string]fakeFile{}, lstatErr: map[string]error{}, fail: map[string]error{}, out: map[string]string{},
		before: map[string]func(){}, noop: map[string]bool{}}
	old := lstat
	lstat = h.lstat
	t.Cleanup(func() { lstat = old })
	return h
}

const bootVersion = "6.12.118+deb13-cloud-amd64"

// labFiles adds the image directory of a lab whose VMs have all started:
// root owns the directories and boot files, QEMU the disks and seeds.
func (h *fakeHost) labFiles() {
	h.files[lab.ImageDir] = fakeFile{mode: fs.ModeDir | 0o711}
	h.files[lab.ImageDir+"/boot"] = fakeFile{mode: fs.ModeDir | 0o711}
	h.files[lab.ImageDir+"/boot/vmlinuz-"+bootVersion] = fakeFile{mode: 0o644}
	h.files[lab.ImageDir+"/boot/initrd.img-"+bootVersion] = fakeFile{mode: 0o644}
	for _, vm := range lab.G0b().Names() {
		h.files[lab.DiskPath(vm)] = fakeFile{mode: 0o600, uid: 64055, gid: 992}
		h.files[lab.SeedPath(vm)] = fakeFile{mode: 0o600, uid: 64055, gid: 992}
		h.files[lab.SerialPath(vm)] = fakeFile{mode: 0o600}
	}
}

type fakeInfo struct {
	name string
	f    fakeFile
}

func (i fakeInfo) Name() string       { return i.name }
func (i fakeInfo) Size() int64        { return 0 }
func (i fakeInfo) Mode() fs.FileMode  { return i.f.mode }
func (i fakeInfo) ModTime() time.Time { return time.Time{} }
func (i fakeInfo) IsDir() bool        { return i.f.mode.IsDir() }
func (i fakeInfo) Sys() any           { return &syscall.Stat_t{Uid: i.f.uid, Gid: i.f.gid, Blocks: i.f.blocks} }

func (h *fakeHost) lstat(p string) (fs.FileInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.lstatErr[p]; err != nil {
		return nil, &fs.PathError{Op: "lstat", Path: p, Err: err}
	}
	// labctl runs as a user that owns no directory of the host.
	if d, ok := h.files[filepath.Dir(p)]; ok && d.mode.IsDir() && d.mode&0o001 == 0 {
		return nil, &fs.PathError{Op: "lstat", Path: p, Err: syscall.EACCES}
	}
	f, ok := h.files[p]
	if _, profile := h.appArmor[filepath.Base(p)]; !ok && profile && filepath.Dir(p) == appArmorDir {
		f, ok = fakeFile{mode: 0o644}, true
	}
	if !ok {
		return nil, &fs.PathError{Op: "lstat", Path: p, Err: syscall.ENOENT}
	}
	return fakeInfo{filepath.Base(p), f}, nil
}

// env is h's Env; its state directory is private, as Main wants.
func (h *fakeHost) env() Env {
	state := h.t.TempDir()
	if err := os.Chmod(state, 0o700); err != nil {
		h.t.Fatal(err)
	}
	return Env{Exec: h.exec, Lab: lab.G0b(), URI: SystemURI, StateDir: state, EvidenceDir: h.t.TempDir()}
}

// labDomains adds the five lab domains of build, running and persistent.
func (h *fakeHost) labDomains(build string) {
	for _, vm := range lab.G0b().Names() {
		u, err := lab.VMUUID(vm)
		if err != nil {
			h.t.Fatal(err)
		}
		h.domains[lab.DomainName(vm)] = &fakeDomain{uuid: u, state: "running", persistent: true, xml: domainXML(vm, build, "")}
	}
}

// domainXML is dumpxml output of lab VM vm marked with build; build "" has
// no metadata. devices goes into <devices>.
func domainXML(vm, build, devices string) string {
	meta := ""
	if build != "" {
		meta = fmt.Sprintf(`<metadata><lab:lab xmlns:lab="%s"><lab:vm>%s</lab:vm><lab:build>%s</lab:build><lab:commit>%s</lab:commit></lab:lab></metadata>`,
			lab.MetadataNS, vm, build, testCommit)
	}
	return fmt.Sprintf("<domain type='kvm'>\n  <name>%s</name>\n  %s\n  <devices>%s</devices>\n</domain>\n", lab.DomainName(vm), meta, devices)
}

const (
	mgmtUUID  = "6a1f0c52-3d1e-4f6b-9c1a-0b2c3d4e5f60"
	mediaUUID = "7b2e1d63-4e2f-4a7c-8d2b-1c3d4e5f6071"
)

// labNetworks adds lab-mgmt and lab-media of build, active.
func (h *fakeHost) labNetworks(build string) {
	h.networks[lab.MgmtNetwork] = &fakeNetwork{uuid: mgmtUUID, bridge: lab.MgmtBridge, build: build, active: true}
	h.networks[lab.MediaNetwork] = &fakeNetwork{uuid: mediaUUID, bridge: lab.MediaBridge, build: build, active: true}
}

func (n *fakeNetwork) xml(name string) string {
	meta := ""
	if n.build != "" {
		meta = fmt.Sprintf(`<metadata><lab xmlns="%s"><build>%s</build><commit>%s</commit></lab></metadata>`, lab.MetadataNS, n.build, testCommit)
	}
	return fmt.Sprintf("<network>\n  <name>%s</name>\n  <uuid>%s</uuid>\n  %s\n  <bridge name='%s' stp='off' delay='0'/>\n</network>\n",
		name, n.uuid, meta, n.bridge)
}

// labListing is a listing of the lab table without counters.
const labListing = `table bridge dravoip_lab {
	chain pre {
		type filter hook prerouting priority 0; policy accept;
		iifname "lm-ua-1" ether type 0x88b5 counter comment "dravoip:probe"
	}

	chain post {
		type filter hook postrouting priority 0; policy accept;
	}
}
`

func (h *fakeHost) exec(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, slices.Clone(argv))
	key := strings.Join(argv, " ")
	if b := h.before[key]; b != nil {
		b()
	}
	if h.noop[key] {
		return nil, nil, nil
	}
	if err := h.fail[key]; err != nil {
		return nil, []byte(err.Error()), err
	}
	if out, ok := h.out[key]; ok {
		return []byte(out), nil, nil
	}
	if cmd, ok := strings.CutPrefix(key, "sudo -n -- "); ok {
		return h.sudo(cmd)
	}
	if out, ok := h.etc(key); ok {
		return []byte(out), nil, nil
	}
	if virsh, ok := strings.CutPrefix(key, "env LC_ALL=C virsh -c qemu:///system "); ok {
		return h.virsh(strings.Fields(virsh))
	}
	h.t.Errorf("fake host cannot run %q", argv)
	return nil, nil, &lab.ExitError{Code: 127}
}

// etc answers what the operator reads under /etc without root.
func (h *fakeHost) etc(key string) (string, bool) {
	switch key {
	case "ls -1A -- /run/libvirt/network":
		var b strings.Builder
		for _, n := range h.runNetwork {
			b.WriteString(n + "\n")
		}
		return b.String(), true
	case "ls -1A -- /etc/apparmor.d/libvirt":
		var b strings.Builder
		for _, n := range slices.Sorted(maps.Keys(h.appArmor)) {
			b.WriteString(n + "\n")
		}
		return b.String(), true
	case `find /etc/libvirt/qemu -mindepth 1 -printf %y %P\n`:
		var b strings.Builder
		for _, p := range slices.Sorted(maps.Keys(h.qemu)) {
			_, _ = fmt.Fprintf(&b, "%s %s\n", h.qemu[p][:1], p)
		}
		return b.String(), true
	}
	if p, ok := strings.CutPrefix(key, "sha256sum -- /etc/apparmor.d/libvirt/"); ok {
		if text, ok := h.appArmor[p]; ok {
			return sha256Hex(text) + "  /etc/apparmor.d/libvirt/" + p + "\n", true
		}
	}
	return "", false
}

func (h *fakeHost) sudo(cmd string) ([]byte, []byte, error) {
	switch cmd {
	case "nft list tables":
		t := slices.Clone(h.tables)
		if h.labTable != "" {
			t = append(t, "table bridge dravoip_lab")
		}
		return []byte(strings.Join(t, "\n") + "\n"), nil, nil
	case "nft -s list table ip libvirt_network", "nft -s list table ip6 libvirt_network":
		text, ok := h.libvirt[strings.Fields(cmd)[4]]
		if !ok {
			return nil, nil, &lab.ExitError{Code: 1, Stderr: "Error: No such file or directory"}
		}
		return []byte(text), nil, nil
	case "iptables-save", "ip6tables-save":
		return []byte(h.iptables), nil, nil
	case "cat -- /sys/kernel/security/apparmor/profiles":
		return []byte(h.profiles), nil, nil
	case "nft delete table bridge dravoip_lab":
		h.labTable = ""
		return nil, nil, nil
	case "nft -f -":
		h.labTable = labListing
		return nil, nil, nil
	case "nft -s list table bridge dravoip_lab":
		if h.labTable == "" {
			return nil, nil, &lab.ExitError{Code: 1, Stderr: "Error: No such file or directory"}
		}
		return []byte(h.labTable), nil, nil
	}
	if p, ok := strings.CutPrefix(cmd, "sha256sum -- /etc/libvirt/qemu/"); ok && strings.HasPrefix(h.qemu[p], "f ") {
		return []byte(sha256Hex(h.qemu[p][2:]) + "  /etc/libvirt/qemu/" + p + "\n"), nil, nil
	}
	if p, ok := strings.CutPrefix(cmd, "cat -- "+lab.ImageDir+"/"); ok {
		return []byte("serial of " + p + "\n"), nil, nil
	}
	if p, ok := strings.CutPrefix(cmd, "rm -f -- "+appArmorDir+"/"); ok {
		delete(h.appArmor, p)
		return nil, nil, nil
	}
	if p, ok := strings.CutPrefix(cmd, "rm -f -- "); ok {
		if h.files[p].mode.IsDir() {
			return nil, nil, &lab.ExitError{Code: 1, Stderr: "rm: cannot remove: Is a directory"}
		}
		delete(h.files, p)
		return nil, nil, nil
	}
	switch cmd {
	case "install -d -m 0755 /run/netns":
		h.files["/run/netns"] = fakeFile{mode: fs.ModeDir | 0o755}
		return nil, nil, nil
	case "ip netns add " + lab.InjectorNetns:
		// ip makes /run/netns with labctl's umask, 077.
		if _, ok := h.files["/run/netns"]; !ok {
			h.files["/run/netns"] = fakeFile{mode: fs.ModeDir | 0o700}
		}
		h.files[injectorPaths[1]] = fakeFile{}
		return nil, nil, nil
	}
	if up := lab.G0b().InjectorUp(); slices.ContainsFunc(up, func(c []string) bool { return strings.Join(c, " ") == cmd }) {
		if strings.HasPrefix(cmd, "ip link add ") {
			h.files[injectorPaths[0]] = fakeFile{}
		}
		return nil, nil, nil
	}
	for i, c := range lab.InjectorDown() {
		if cmd == strings.Join(c, " ") {
			delete(h.files, injectorPaths[i])
			return nil, nil, nil
		}
	}
	if p, ok := strings.CutPrefix(cmd, "rmdir -- "); ok {
		for q := range h.files {
			if filepath.Dir(q) == p {
				return nil, nil, &lab.ExitError{Code: 1, Stderr: "rmdir: failed to remove: Directory not empty"}
			}
		}
		delete(h.files, p)
		return nil, nil, nil
	}
	if dir, ok := strings.CutPrefix(cmd, "ls -1A -- "); ok {
		if !h.files[dir].mode.IsDir() {
			msg := fmt.Sprintf("ls: cannot access '%s': No such file or directory\n", dir)
			return nil, []byte(msg), &lab.ExitError{Code: 2, Stderr: msg}
		}
		var b strings.Builder
		for _, p := range slices.Sorted(maps.Keys(h.files)) {
			if filepath.Dir(p) == dir {
				b.WriteString(filepath.Base(p) + "\n")
			}
		}
		return []byte(b.String()), nil, nil
	}
	h.t.Errorf("fake sudo cannot run %q", cmd)
	return nil, nil, &lab.ExitError{Code: 1}
}

func (h *fakeHost) virsh(a []string) ([]byte, []byte, error) {
	lines := func(keep func(*fakeDomain) bool) ([]byte, []byte, error) {
		var b strings.Builder
		for _, n := range slices.Sorted(maps.Keys(h.domains)) {
			if keep(h.domains[n]) {
				b.WriteString(n + "\n")
			}
		}
		return []byte(b.String() + "\n"), nil, nil
	}
	switch strings.Join(a, " ") {
	case "list --all --name":
		return lines(func(*fakeDomain) bool { return true })
	case "list --name":
		return lines(func(d *fakeDomain) bool { return d.state != "shut off" })
	case "list --all --transient --name":
		return lines(func(d *fakeDomain) bool { return !d.persistent })
	case "net-list --all --name", "net-list --name":
		var b strings.Builder
		for _, n := range slices.Sorted(maps.Keys(h.networks)) {
			if a[1] == "--all" || h.networks[n].active {
				b.WriteString(n + "\n")
			}
		}
		return []byte(b.String() + "\n"), nil, nil
	}
	if strings.HasPrefix(a[0], "net-") {
		// A network is named by its name or its UUID.
		for name, n := range h.networks {
			if n.uuid == a[1] {
				a[1] = name
			}
		}
		n, ok := h.networks[a[1]]
		if !ok {
			msg := fmt.Sprintf("error: failed to get network '%s'\n", a[1])
			return nil, []byte(msg), &lab.ExitError{Code: 1, Stderr: msg}
		}
		switch a[0] {
		case "net-dumpxml":
			return []byte(n.xml(a[1])), nil, nil
		case "net-destroy":
			n.active = false
			if n.bridge == lab.MgmtBridge {
				h.libvirt["ip"] = strings.Replace(h.libvirt["ip"], mgmtNAT, "", 1)
			}
			return nil, nil, nil
		case "net-undefine":
			if n.active {
				h.t.Errorf("undefined active network %s", a[1])
			}
			delete(h.networks, a[1])
			return nil, nil, nil
		}
	}
	// A domain is named by its name or its UUID.
	name := a[len(a)-1]
	for n, d := range h.domains {
		if d.uuid == name {
			name = n
		}
	}
	d, ok := h.domains[name]
	if !ok {
		msg := fmt.Sprintf("error: failed to get domain '%s'\n", name)
		return nil, []byte(msg), &lab.ExitError{Code: 1, Stderr: msg}
	}
	switch strings.Join(a[:len(a)-1], " ") {
	case "domuuid":
		return []byte(d.uuid + "\n\n"), nil, nil
	case "domstate":
		return []byte(d.state + "\n\n"), nil, nil
	case "dumpxml":
		return []byte(d.xml), nil, nil
	case "dumpxml --inactive":
		return []byte(cmp.Or(d.inactiveXML, d.xml)), nil, nil
	case "destroy":
		if d.state == "shut off" {
			msg := "error: Requested operation is not valid: domain is not running\n"
			return nil, []byte(msg), &lab.ExitError{Code: 1, Stderr: msg}
		}
		if d.state = "shut off"; !d.persistent {
			delete(h.domains, name)
		}
		return nil, nil, nil
	case "undefine --snapshots-metadata":
		// libvirt keeps an active domain running, then transient.
		if d.persistent = false; d.state == "shut off" {
			delete(h.domains, name)
		}
		return nil, nil, nil
	}
	h.t.Errorf("fake virsh cannot run %q", a)
	return nil, nil, &lab.ExitError{Code: 1}
}

// sudoKey is the key of a root argv in fail and out.
func sudoKey(argv ...string) string { return "sudo -n -- " + strings.Join(argv, " ") }

// virshKey is the key of a virsh argv in fail and out.
func virshKey(args ...string) string {
	return "env LC_ALL=C virsh -c qemu:///system " + strings.Join(args, " ")
}

// changing returns the recorded argvs that are not read-only.
func (h *fakeHost) changing() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, c := range h.calls {
		k := strings.Join(c, " ")
		if !slices.ContainsFunc(readOnly, func(p string) bool { return strings.HasPrefix(k, p) }) {
			out = append(out, k)
		}
	}
	return out
}

var readOnly = []string{
	virshKey("list "), virshKey("domuuid "), virshKey("domstate "), virshKey("dumpxml "), virshKey("domcapabilities "),
	virshKey("net-list "), virshKey("net-dumpxml "), sudoKey("nft list tables"), sudoKey("nft -s list "),
	sudoKey("ls -1A -- "), sudoKey("iptables-save"), sudoKey("ip6tables-save"), sudoKey("sha256sum -- "), sudoKey("cat -- "),
	"ls -1A -- /etc/", "ls -1A -- /run/libvirt/network", "sha256sum -- /etc/", "find /etc/libvirt/qemu ",
}

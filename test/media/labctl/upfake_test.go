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
	"archive/tar"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	labfiles "github.com/thc1006/dra-voip/hack/lab"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/lab"
)

const (
	gib = int64(1) << 20 // in KiB

	emptyRuleset = `{"nftables": [{"metainfo": {"version": "1.1.3", "json_schema_version": 1}}]}`
	bridgeCtJSON = `{"nftables": [{"metainfo": {"version": "1.1.3", "json_schema_version": 1}},` +
		`{"rule": {"family": "bridge", "table": "filter", "chain": "forward", "handle": 4, "expr": [` +
		`{"match": {"op": "in", "left": {"ct": {"key": "state"}}, "right": "established"}}, {"accept": null}]}}]}`
	virshVersion = "Compiled against library: libvirt 11.3.0\nUsing library: libvirt 11.3.0\n" +
		"Using API: QEMU 11.3.0\nRunning hypervisor: QEMU 10.0.13\n"
)

// errExit is a command that ran and failed.
var errExit = &lab.ExitError{Code: 1, Stderr: "failed"}

// fakeMount is one file system of the fake host.
type fakeMount struct {
	dev           uint64
	avail, inodes int64
}

// heldCmd reads the versions of the held packages named after it.
const heldCmd = "dpkg-query -W -f " + dpkgFormat

// newHostReads makes h a lab host fit for a build: every read of
// ReadHostState and the prereq checks answers, from h.out and a fake root
// file system, and all three lab directories are on one roomy mount.
// Tests change single entries.
func newHostReads(t *testing.T, h *fakeHost) (fstest.MapFS, map[string]fakeMount) {
	root := fstest.MapFS{
		"proc/sys/net/ipv4/ip_forward":                 {Data: []byte("1\n")},
		"proc/meminfo":                                 {Data: []byte("MemTotal:       49283072 kB\nMemAvailable:   41943040 kB\n")},
		"proc/loadavg":                                 {Data: []byte("1.50 1.00 0.50 3/900 4242\n")},
		"proc/sys/kernel/tainted":                      {Data: []byte("0\n")},
		"proc/sys/kernel/osrelease":                    {Data: []byte("6.12.88+deb13-amd64\n")},
		"proc/sys/kernel/random/boot_id":               {Data: []byte("4f7c0a52-8e0e-4d5b-9a51-0e1f2a3b4c5d\n")},
		"proc/sys/net/bridge/bridge-nf-call-iptables":  {Data: []byte("0\n")},
		"proc/sys/net/bridge/bridge-nf-call-ip6tables": {Data: []byte("0\n")},
		"proc/sys/net/bridge/bridge-nf-call-arptables": {Data: []byte("0\n")},
		"sys/kernel/mm/transparent_hugepage/defrag":    {Data: []byte("always [defer] defer+madvise madvise never\n")},
		"etc/libvirt/network.conf":                     {Data: []byte("# firewall_backend = \"iptables\"\nfirewall_backend = \"nftables\"\n")},
	}
	oldRoot, oldMount := hostRoot, mountOf
	hostRoot = root
	mounts := map[string]fakeMount{}
	mountOf = func(p string) (uint64, int64, int64, error) {
		if m, ok := mounts[p]; ok {
			return m.dev, m.avail, m.inodes, nil
		}
		return 1, 200 * gib, 16_000_000, nil
	}
	t.Cleanup(func() { hostRoot, mountOf = oldRoot, oldMount })
	h.tables = []string{"table inet host_firewall", "table ip libvirt_network", "table ip6 libvirt_network"}
	h.out[sudoKey("nft", "-s", "list", "ruleset")] = "table inet host_firewall {\n}\n"
	h.out[sudoKey("nft", "-j", "list", "ruleset")] = emptyRuleset
	h.out["ip rule"] = "0:\tfrom all lookup local\n5270:\tfrom all lookup 52\n32766:\tfrom all lookup main\n"
	h.out["ip -j route show table 52"] = `[{"dst":"100.64.0.0/10","dev":"tailscale0","flags":[]}]`
	h.out["lsmod"] = "Module                  Size  Used by\nbr_netfilter           36864  0\n"
	h.out[virshKey("version")] = virshVersion
	h.out["apt-mark showhold"] = "kubeadm\nkubectl\nkubelet\n"
	h.out[heldCmd+" kubeadm kubectl kubelet"] = "hi \tkubeadm\t1.38.0-1.1\tamd64\nhi \tkubectl\t1.38.0-1.1\tamd64\nhi \tkubelet\t1.38.0-1.1\tamd64\n"
	h.iptables = "*filter\n:INPUT ACCEPT [0:0]\nCOMMIT\n"
	h.appArmor["TEMPLATE.qemu"] = "profile template\n"
	h.qemu["networks/default.xml"] = "f <network/>"
	h.out["chronyc -c sources"] = "^,-,192.0.2.7,2,10,377,220,0.00001,0.00004,0.03\n^,*,198.51.100.4,2,10,377,220,0.00001,0.00004,0.03\n"
	h.out["chronyc -c tracking"] = "7F7F0101,,10,1765097000.0,0.0,0.0,0.0,0.0,0.0,0.0,0.0,0.0,0.0,0.0,Normal\n"
	h.out["systemctl is-active libvirtd"] = "inactive\n"
	tmpl, err := labfiles.EmptyLibvirtTable()
	if err != nil {
		t.Fatal(err)
	}
	for _, fam := range []string{"ip", "ip6"} {
		h.libvirt[fam] = emptyLibvirt(string(tmpl), fam)
	}
	return root, mounts
}

// setFile replaces one file of the fake root.
func setFile(root fstest.MapFS, name, data string) { root[name] = &fstest.MapFile{Data: []byte(data)} }

// The host reads of up change nothing.
func init() {
	readOnly = append(readOnly, "ip rule", "ip -j route ", "ip -d -j link show ", "lsmod", sudoKey("nft -j list ruleset"),
		virshKey("version"), "apt-mark showhold", heldCmd, "chronyc -c ", "systemctl is-active ")
}

const sfdiskJSON = `{"partitiontable": {"label": "gpt", "device": "base.raw", "unit": "sectors", "lastlba": 6291422, "sectorsize": 512,
 "partitions": [{"node": "base.raw1", "start": 262144, "size": 6027231, "type": "x"}]}}`

// tools is the fake host with the local tools and the root commands of
// up acting on real files under the state directory and on h's files.
// Every argv is recorded in h, and h.fail and h.out apply to it.
type tools struct {
	h *fakeHost
	// sums are the SHA-256 of files installed into lab.ImageDir.
	sums map[string]string
	// skip names an output a tool leaves out while exiting 0.
	skip string
	// mode, if set, is the mode root install gives a file.
	mode map[string]fs.FileMode
	// nfCall is nf_call_iptables of a bridge.
	nfCall map[string]int
	// stdin is what nft -f - read.
	stdin string
	// noSerial keeps libvirt from making a VM's serial log; afterStart
	// gives a file a mode when its VM starts.
	noSerial   map[string]bool
	afterStart map[string]fs.FileMode
	// lost makes an argv act and then fail, as if its answer were lost.
	lost map[string]bool
	// vm answers a command on a VM, by VM name and the command joined by
	// spaces; nil answers with vmRun.
	vm func(vm, cmd string) ([]byte, error)
	// vmFS are the files of each VM.
	vmFS map[string]map[string]string
	// loaded are the archives loaded on each VM; ids the image ID of
	// each reference.
	loaded map[string][]string
	ids    map[string]string
	// registry maps a pinned reference to its config digest and repo
	// digest; content is containerd's content store by digest.
	registry map[string][2]string
	content  map[string]string
}

func newTools(h *fakeHost) *tools {
	t := &tools{h: h, sums: map[string]string{}, lost: map[string]bool{}, vmFS: map[string]map[string]string{},
		loaded: map[string][]string{}, ids: map[string]string{
			"localhost/dra-voip/rtpengine:mr26.0.1.30": "sha256:" + strings.Repeat("1a", 32),
			"localhost/dra-voip/pjsua:2.18":            "sha256:" + strings.Repeat("2b", 32),
		}}
	t.registry, t.content = registryImagesOf(lab.DefaultVersions())
	return t
}

// handles reports whether argv is a tool of t rather than of h.
func handles(argv []string) bool {
	if argv[0] == "ssh" || argv[0] == "scp" {
		return true
	}
	if k := strings.Join(argv, " "); strings.HasPrefix(k, virshKey("net-define ")) || strings.HasPrefix(k, virshKey("net-start ")) ||
		strings.HasPrefix(k, virshKey("define ")) || strings.HasPrefix(k, virshKey("start ")) ||
		strings.HasPrefix(k, virshKey("undefine ")) || strings.HasPrefix(k, virshKey("net-undefine ")) ||
		strings.HasPrefix(k, "ip -d -j link show ") || k == sudoKey("nft", "-f", "-") {
		return true
	}
	if len(argv) > 3 && argv[0] == "sudo" {
		a := argv[3:]
		return a[0] == "install" || a[0] == "sha256sum" && strings.HasPrefix(a[2], lab.ImageDir+"/")
	}
	return slices.Contains([]string{"qemu-img", "/usr/sbin/sfdisk", "dd", "/usr/sbin/debugfs", "curl", "ssh-keygen", "cloud-localds"}, argv[0])
}

func (t *tools) exec(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
	act := t.act
	if !handles(argv) {
		act = t.h.exec
	}
	out, stderr, err := act(ctx, argv, stdin)
	if err == nil && len(t.lost) != 0 && t.lost[stableKey(strings.Join(argv, " "))] {
		return nil, nil, &lab.ExitError{Code: 255, Stderr: "connection lost"}
	}
	return out, stderr, err
}

func (t *tools) act(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
	h := t.h
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, slices.Clone(argv))
	key := strings.Join(argv, " ")
	stable := stableKey(key)
	if b := h.before[stable]; b != nil {
		b()
	}
	if err := h.fail[stable]; err != nil {
		return nil, []byte(err.Error()), err
	}
	if out, ok := h.out[key]; ok {
		return []byte(out), nil, nil
	}
	write := func(p, data string) ([]byte, []byte, error) {
		if filepath.Base(p) == t.skip {
			return nil, nil, nil
		}
		return nil, nil, os.WriteFile(p, []byte(data), 0o600)
	}
	if k := strings.TrimPrefix(key, virshKey()); k != key {
		return t.virsh(strings.Fields(k))
	}
	switch a := argv; a[0] {
	case "ssh":
		vm, cmd := vmOf(a[len(a)-3]), strings.Join(unquote(t.h.t, a[len(a)-1]), " ")
		if t.vm != nil {
			if out, err := t.vm(vm, cmd); out != nil || err != nil {
				return out, nil, err
			}
		}
		return t.vmRun(vm, unquote(t.h.t, a[len(a)-1]))
	case "scp":
		_, dst, _ := strings.Cut(a[len(a)-1], ":")
		b, err := os.ReadFile(a[len(a)-2])
		if err != nil {
			return nil, nil, err
		}
		vm := vmOf(strings.Split(a[len(a)-1], ":")[0])
		if t.vmFS[vm] == nil {
			t.vmFS[vm] = map[string]string{}
		}
		t.vmFS[vm][dst] = string(b)
		return nil, nil, nil
	case "ip":
		for _, n := range h.networks {
			if n.bridge == a[5] && n.active {
				return fmt.Appendf(nil, `[{"ifname":%q,"linkinfo":{"info_kind":"bridge","info_data":{"nf_call_iptables":%d,"nf_call_ip6tables":0,"nf_call_arptables":0}}}]`,
					a[5], t.nfCall[a[5]]), nil, nil
			}
		}
		return nil, nil, &lab.ExitError{Code: 1, Stderr: "Device does not exist"}
	case "qemu-img":
		if a[1] == "resize" {
			return nil, nil, nil
		}
		return write(a[len(a)-1], "image of "+a[len(a)-2])
	case "/usr/sbin/sfdisk":
		return []byte(sfdiskJSON), nil, nil
	case "dd":
		return write(strings.TrimPrefix(a[2], "of="), "partition")
	case "/usr/sbin/debugfs":
		if a[2] == "cat /boot/grub/grub.cfg" {
			if t.skip == "grub.cfg" {
				return nil, nil, nil
			}
			return []byte(testGrubCfg), nil, nil
		}
		f := strings.Fields(a[2])
		return write(f[2], "file "+f[1])
	case "curl":
		out := a[slices.Index(a, "-o")+1]
		if a[len(a)-1] == versions().FlannelManifestURL {
			return write(out, testFlannel)
		}
		return write(out, "base image")
	case "ssh-keygen":
		h.mu.Unlock()
		defer h.mu.Lock()
		return keygen(ctx, a)
	case "cloud-localds":
		return write(a[3], "seed of "+a[4])
	}
	a := argv[3:]
	switch {
	case a[0] == "nft":
		t.stdin, h.labTable = string(stdin), labListing
	case a[0] == "install" && a[1] == "-d":
		h.files[a[4]] = fakeFile{mode: fs.ModeDir | 0o711}
	case a[0] == "install":
		b, err := os.ReadFile(a[7])
		if err != nil {
			return nil, nil, err
		}
		mode, _ := strconv.ParseUint(a[2], 8, 32)
		h.files[a[8]] = fakeFile{mode: fs.FileMode(mode)}
		if m, ok := t.mode[a[8]]; ok {
			h.files[a[8]] = fakeFile{mode: m}
		}
		t.sums[a[8]] = sha256Hex(string(b))
	case a[0] == "sha256sum":
		return []byte(t.sums[a[2]] + "  " + a[2] + "\n"), nil, nil
	}
	return nil, nil, nil
}

// keyPairs are the key pairs keygen made, by comment.
var keyPairs = struct {
	sync.Mutex
	m map[string][2][]byte
}{m: map[string][2][]byte{}}

// keygen runs the real ssh-keygen once for each comment, which names the
// build or the VM, and copies that key pair for later calls: a build runs
// it six times, at several milliseconds each. A build's own key still
// differs between builds with different IDs. As ssh-keygen with no answer
// on stdin, it exits 1 rather than overwrite a private key.
func keygen(ctx context.Context, argv []string) ([]byte, []byte, error) {
	comment, p := argv[slices.Index(argv, "-C")+1], argv[len(argv)-1]
	keyPairs.Lock()
	defer keyPairs.Unlock()
	if k, ok := keyPairs.m[comment]; ok {
		err := CreateFile(p, k[0])
		if errors.Is(err, fs.ErrExist) {
			return []byte(p + " already exists.\nOverwrite (y/n)? "), nil, &lab.ExitError{Code: 1}
		}
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, os.WriteFile(p+".pub", k[1], 0o644)
	}
	if _, _, err := lab.LocalExec()(ctx, argv, nil); err != nil {
		return nil, nil, err
	}
	priv, err := os.ReadFile(p)
	if err != nil {
		return nil, nil, err
	}
	pub, err := os.ReadFile(p + ".pub")
	if err != nil {
		return nil, nil, err
	}
	keyPairs.m[comment] = [2][]byte{priv, pub}
	return nil, nil, nil
}

// testGrubCfg is the default entry of the image's grub.cfg.
const testGrubCfg = `set default="0"
menuentry 'Debian GNU/Linux' --class debian {
	linux	/boot/vmlinuz-6.12.118+deb13-cloud-amd64 root=PARTUUID=1593293c-a732-44cd-acdb-651f97532215 ro console=tty0 console=ttyS0,115200 
	initrd	/boot/initrd.img-6.12.118+deb13-cloud-amd64
}
`

// baseImage writes a base image and pins its SHA-512 until the test ends.
func baseImage(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), lab.BaseImageName)
	if err := os.WriteFile(p, []byte("base image"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, err := lab.FileSHA512(p)
	if err != nil {
		t.Fatal(err)
	}
	old := baseImageSHA512
	baseImageSHA512 = sum
	t.Cleanup(func() { baseImageSHA512 = old })
	return p
}

// readJSONLoose decodes the JSON file at p into v, ignoring other keys.
func readJSONLoose(p string, v any) error {
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// virsh defines and starts domains and networks from the XML up wrote,
// with libvirt's files under /etc/libvirt/qemu; h answers the rest.
func (t *tools) virsh(a []string) ([]byte, []byte, error) {
	h := t.h
	switch a[0] {
	case "undefine", "net-undefine":
		name := a[len(a)-1]
		for n, d := range h.domains {
			if d.uuid == name {
				name = n
			}
		}
		for n, nw := range h.networks {
			if nw.uuid == name {
				name = "networks/" + n
			}
		}
		delete(h.qemu, name+".xml")
		return h.virsh(a)
	case "net-define":
		b, err := os.ReadFile(a[1])
		if err != nil {
			return nil, nil, err
		}
		var x networkXML
		if err := xml.Unmarshal(b, &x); err != nil {
			return nil, nil, err
		}
		m, err := lab.ParseLabMetadata(b)
		if err != nil {
			return nil, nil, err
		}
		uuid := mgmtUUID
		if x.Name == lab.MediaNetwork {
			uuid = mediaUUID
		}
		h.networks[x.Name] = &fakeNetwork{uuid: uuid, bridge: x.Bridge.Name, build: m.Build}
		h.qemu["networks/"+x.Name+".xml"] = "f " + string(b)
	case "define":
		b, err := os.ReadFile(a[1])
		if err != nil {
			return nil, nil, err
		}
		var x struct {
			Name string `xml:"name"`
			UUID string `xml:"uuid"`
		}
		if err := xml.Unmarshal(b, &x); err != nil {
			return nil, nil, err
		}
		h.domains[x.Name] = &fakeDomain{uuid: x.UUID, state: "shut off", persistent: true, xml: string(b)}
		h.qemu[x.Name+".xml"] = "f " + string(b)
	case "start":
		d, ok := h.domains[a[1]]
		if !ok || d.state != "shut off" {
			return nil, nil, &lab.ExitError{Code: 1, Stderr: "error: failed to start domain"}
		}
		d.state = "running"
		vm := strings.TrimPrefix(a[1], lab.DomainPrefix)
		if !t.noSerial[vm] {
			h.files[lab.SerialPath(vm)] = fakeFile{mode: 0o600}
		}
		for _, p := range []string{lab.DiskPath(vm), lab.SeedPath(vm)} {
			if f, ok := h.files[p]; ok {
				h.files[p] = fakeFile{mode: f.mode, uid: 64055, gid: 64055}
			}
			if m, ok := t.afterStart[p]; ok {
				h.files[p] = fakeFile{mode: m, uid: 64055, gid: 64055}
			}
		}
		h.appArmor["libvirt-"+d.uuid] = "profile of " + d.uuid + "\n"
	case "net-start":
		n, ok := h.networks[a[1]]
		if !ok || n.active {
			return nil, nil, &lab.ExitError{Code: 1, Stderr: "error: failed to start network"}
		}
		n.active = true
		if a[1] == lab.MgmtNetwork {
			h.libvirt["ip"] += mgmtNAT
		}
	}
	return nil, nil, nil
}

// mgmtNAT is the rule libvirt adds for lab-mgmt when it starts.
const mgmtNAT = "\t\tip saddr 10.78.0.0/24 ip daddr != 10.78.0.0/24 masquerade\n"

// vmOf returns the lab VM of user@<management address>.
func vmOf(userHost string) string {
	_, host, _ := strings.Cut(userHost, "@")
	for _, v := range append(lab.G0b().VMs, lab.WorkerC()) {
		if v.Mgmt.String() == host {
			return v.Name
		}
	}
	return "unknown " + host
}

// isDir marks a directory in a fake VM file system.
const isDir = "\x00dir"

// vmRun is a lab VM after a good first boot, with a file system that
// lab.PushFiles and the root installs act on.
func (t *tools) vmRun(vm string, a []string) ([]byte, []byte, error) {
	fsys := t.vmFS[vm]
	if fsys == nil {
		fsys = map[string]string{}
		t.vmFS[vm] = fsys
	}
	exit := func(code int) ([]byte, []byte, error) { return nil, nil, &lab.ExitError{Code: code} }
	under := func(dir string) []string {
		var ps []string
		for p := range fsys {
			if strings.HasPrefix(p, dir+"/") {
				ps = append(ps, p)
			}
		}
		slices.Sort(ps)
		return ps
	}
	switch cmd := strings.Join(a, " "); {
	case cmd == "true", cmd == "test -f "+installDoneFile:
		return nil, nil, nil
	case cmd == "cloud-init status --wait --long":
		return []byte("status: done\nextended_status: done\n"), nil, nil
	case cmd == "sudo tar -cf - -C / etc/netplan run/systemd/network":
		return networkTar(t.h.t, tar.TypeReg, "etc/netplan/50-cloud-init.yaml", "run/systemd/network/10-netplan-mgmt.network"), nil, nil
	case cmd == "uname -r":
		return []byte(bootVersion + "\n"), nil, nil
	case cmd == "cat /proc/cmdline":
		return []byte(testCmdline + "\n"), nil, nil
	case cmd == "sha256sum "+installDoneFile:
		return []byte(doneSum + "  " + installDoneFile + "\n"), nil, nil
	case cmd == "lsmod":
		return []byte("Module Size Used by\noverlay 1 0\n"), nil, nil
	case a[0] == "sh" && a[len(a)-1] == clocksourcePath:
		return []byte("kvm-clock\n"), nil, nil
	case cmd == "sudo kubectl --kubeconfig /etc/kubernetes/admin.conf get daemonset kube-flannel-ds -n kube-flannel -o json":
		return []byte(flannelDS(versions().FlannelImage, versions().FlannelCNIImage)), nil, nil
	case len(a) == 7 && strings.Join(a[:6], " ") == "sudo ctr -n k8s.io images import", len(a) == 5 && strings.Join(a[:4], " ") == "sudo podman load -i":
		if _, ok := fsys[a[len(a)-1]]; !ok {
			return exit(1)
		}
		t.loaded[vm] = append(t.loaded[vm], path.Base(a[len(a)-1]))
	case cmd == "sudo crictl pull "+a[len(a)-1]:
		t.loaded[vm] = append(t.loaded[vm], a[len(a)-1])
	case len(a) == 7 && strings.Join(a[:6], " ") == "sudo ctr -n k8s.io content get":
		c, ok := t.content[a[6]]
		if !ok {
			return exit(1)
		}
		return []byte(c), nil, nil
	case len(a) == 6 && strings.Join(a[:5], " ") == "sudo crictl inspecti -o json" && strings.Contains(a[5], "@sha256:"):
		ref := a[5]
		r, ok := t.registry[ref]
		if !ok || strings.Contains(ref, "kamailio") && !slices.Contains(t.loaded[vm], ref) {
			return exit(1)
		}
		return fmt.Appendf(nil, `{"status": {"id": %q, "repoDigests": [%q]}}`, r[0], r[1]), nil, nil
	case len(a) == 6 && strings.Join(a[:5], " ") == "sudo crictl inspecti -o json", len(a) == 7 && a[2] == "image":
		ref := a[len(a)-1]
		id, ok := t.ids[ref]
		if !ok || !slices.ContainsFunc(t.loaded[vm], func(tar string) bool { return strings.Contains(ref, "/"+strings.TrimSuffix(tar, ".tar")+":") }) {
			return exit(1)
		}
		if a[1] == "podman" {
			return []byte(strings.TrimPrefix(id, "sha256:") + "\n"), nil, nil
		}
		return fmt.Appendf(nil, `{"status": {"id": %q, "repoDigests": []}}`, id), nil, nil
	case cmd == "sudo crictl info":
		return []byte(criInfoJSON(true, true)), nil, nil
	case cmd == "sudo cat -- /etc/kubernetes/pki/ca.crt":
		return testCA, nil, nil
	case a[0] == "sh" && strings.Contains(a[2], `mkdir -- "$1"`):
		if _, ok := fsys[a[5]]; ok {
			return exit(3)
		}
		fsys[a[4]] = isDir
	case a[0] == "sh" && strings.Contains(a[2], "mv -T"):
		if _, ok := fsys[a[5]]; ok {
			return exit(3)
		}
		for _, p := range append(under(a[4]), a[4]) {
			fsys[a[5]+strings.TrimPrefix(p, a[4])] = fsys[p]
			delete(fsys, p)
		}
	case a[0] == "sh" && strings.Contains(a[2], "find . -mindepth 1"):
		if fsys[a[4]] != isDir {
			return exit(3)
		}
		var list, sums strings.Builder
		for _, p := range under(a[4]) {
			rel := strings.TrimPrefix(p, a[4]+"/")
			if fsys[p] == isDir {
				fmt.Fprintf(&list, "d 4096 %s\n", rel)
				continue
			}
			fmt.Fprintf(&list, "f %d %s\n", len(fsys[p]), rel)
			fmt.Fprintf(&sums, "%s  ./%s\n", sha256Hex(fsys[p]), rel)
		}
		return []byte(list.String() + sums.String()), nil, nil
	case a[0] == "mkdir":
		for _, d := range a[2:] {
			fsys[d] = isDir
		}
	case a[0] == "rm":
		for _, d := range a[3:] {
			for _, p := range append(under(d), d) {
				delete(fsys, p)
			}
		}
	case a[0] == "sha256sum":
		data, ok := fsys[a[2]]
		if !ok {
			return exit(1)
		}
		return []byte(sha256Hex(data) + "  " + a[2] + "\n"), nil, nil
	case a[0] == "sudo" && a[1] == "install":
		data, ok := fsys[a[len(a)-2]]
		if !ok {
			return exit(1)
		}
		fsys[a[len(a)-1]] = data
	default:
		return []byte(vm + ": " + cmd + "\n"), nil, nil
	}
	return nil, nil, nil
}

// networkTar is a tar of a directory and of entries of kind with names,
// each file holding its name.
func networkTar(t *testing.T, kind byte, names ...string) []byte {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	err := w.WriteHeader(&tar.Header{Name: "etc/netplan/", Typeflag: tar.TypeDir, Mode: 0o755})
	for _, n := range names {
		h := &tar.Header{Name: n, Typeflag: kind, Mode: 0o600}
		if kind == tar.TypeReg {
			h.Size = int64(len(n))
		}
		if err = errors.Join(err, w.WriteHeader(h)); kind == tar.TypeReg {
			_, werr := w.Write([]byte(n))
			err = errors.Join(err, werr)
		}
	}
	if err = errors.Join(err, w.Close()); err != nil {
		t.Error(err)
	}
	return b.Bytes()
}

// criInfo is crictl info of a node before its CNI is up.
func criInfoJSON(runtimeReady, systemd bool) string {
	return fmt.Sprintf(`{"status": {"conditions": [{"type": "RuntimeReady", "status": %t}, {"type": "NetworkReady", "status": false}]},`+
		`"config": {"containerd": {"runtimes": {"runc": {"options": {"SystemdCgroup": %t}}}}}}`, runtimeReady, systemd)
}

// testCA is the cluster CA of the fake cp.
var testCA = func() []byte {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kubernetes"},
		NotBefore: testNow, NotAfter: testNow.Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}()

// testFlannel is a flannel manifest in the layout of the release's.
const testFlannel = `kind: DaemonSet
metadata:
  name: kube-flannel-ds
spec:
  template:
    spec:
      initContainers:
      - name: install-cni-plugin
        image: ghcr.io/flannel-io/flannel-cni-plugin:v1.10.0-flannel1
      - name: install-cni
        image: ghcr.io/flannel-io/flannel:v0.28.11
      containers:
      - name: kube-flannel
        image: ghcr.io/flannel-io/flannel:v0.28.11
        args:
        - --ip-masq
        - --kube-subnet-mgr
---
kind: ConfigMap
data:
  net-conf.json: |
    {
      "Network": "10.244.0.0/16",
      "Backend": {"Type": "vxlan"}
    }
`

// flannelDS is the flannel DaemonSet as kubectl returns it.
func flannelDS(image, cni string) string {
	return fmt.Sprintf(`{"spec": {"template": {"spec": {"initContainers": [{"name": "install-cni-plugin", "image": %q},`+
		`{"name": "install-cni", "image": %q}], "containers": [{"name": "kube-flannel", "image": %q,`+
		`"args": ["--ip-masq", "--kube-subnet-mgr", "--iface=mgmt0"]}]}}}}`, cni, image, image)
}

// pinFlannel pins testFlannel instead of the release manifest until the
// test ends, and points HOME at a new directory for its cache.
func pinFlannel(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := versions
	versions = func() lab.Versions {
		v := old()
		v.FlannelManifestSHA256 = sha256Hex(testFlannel)
		return v
	}
	t.Cleanup(func() { versions = old })
}

// registryImagesOf is a content store with the pinned Kamailio and flannel
// images: Kamailio and the CNI plugin as an index over an amd64 and an
// arm64 manifest, flannel as a single manifest.
func registryImagesOf(v lab.Versions) (map[string][2]string, map[string]string) {
	reg, content := map[string][2]string{}, map[string]string{}
	for i, ref := range []string{kamailiocfg.Image, v.FlannelImage, v.FlannelCNIImage} {
		repo, digest, _ := strings.Cut(ref, "@")
		repo = repo[:strings.LastIndex(repo, ":")]
		config := "sha256:" + strings.Repeat(fmt.Sprintf("c%d", i), 32)
		manifest := `{"mediaType": "application/vnd.oci.image.manifest.v1+json", "config": {"digest": "` + config + `"}}`
		reg[ref] = [2]string{config, repo + "@" + digest}
		if i == 1 {
			content[digest] = manifest
			continue
		}
		amd := "sha256:" + strings.Repeat(fmt.Sprintf("a%d", i), 32)
		content[digest] = `{"mediaType": "application/vnd.oci.image.index.v1+json", "manifests": [` +
			`{"digest": "sha256:` + strings.Repeat("ee", 32) + `", "platform": {"os": "linux", "architecture": "arm64"}},` +
			`{"digest": "` + amd + `", "platform": {"os": "linux", "architecture": "amd64"}}]}`
		content[amd] = manifest
	}
	return reg, content
}

// randomName is the random part of a transfer directory, hex, or of a
// staging directory that os.MkdirTemp made under push/, decimal. A VM's
// image-<name> directory is not random and is kept.
var randomName = regexp.MustCompile(`(\.partial-|\.push-)[0-9a-f]+|(/push/image-)[0-9]+`)

// stableKey is an argv joined by spaces with the random part of transfer
// and staging directory names left out, the same in every run.
func stableKey(key string) string {
	// The regexp is slow on long scripts; most keys have no such name.
	if !strings.Contains(key, ".partial-") && !strings.Contains(key, ".push-") && !strings.Contains(key, "/push/image-") {
		return key
	}
	return randomName.ReplaceAllString(key, "${1}${2}X")
}

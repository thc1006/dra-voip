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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	labfiles "github.com/thc1006/dra-voip/hack/lab"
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

// newHostReads makes h a lab host fit for a build: every read of
// ReadHostState and the prereq checks answers, from h.out and a fake root
// file system, and all three lab directories are on one roomy mount.
// Tests change single entries.
func newHostReads(t *testing.T, h *fakeHost) (fstest.MapFS, map[string]fakeMount) {
	root := fstest.MapFS{
		"proc/sys/net/ipv4/ip_forward":                 {Data: []byte("1\n")},
		"proc/meminfo":                                 {Data: []byte("MemTotal:       49283072 kB\nMemAvailable:   41943040 kB\n")},
		"proc/sys/kernel/tainted":                      {Data: []byte("0\n")},
		"proc/sys/kernel/osrelease":                    {Data: []byte("6.12.88+deb13-amd64\n")},
		"proc/sys/kernel/random/boot_id":               {Data: []byte("4f7c0a52-8e0e-4d5b-9a51-0e1f2a3b4c5d\n")},
		"proc/sys/net/bridge/bridge-nf-call-iptables":  {Data: []byte("0\n")},
		"proc/sys/net/bridge/bridge-nf-call-ip6tables": {Data: []byte("0\n")},
		"proc/sys/net/bridge/bridge-nf-call-arptables": {Data: []byte("0\n")},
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
		virshKey("version"), "apt-mark showhold", "chronyc -c ", "systemctl is-active ")
}

// tools is the fake host with the local tools of up acting on real files
// under the state directory. Every argv is recorded in h, and h.fail and
// h.out apply to it.
type tools struct {
	h *fakeHost
}

func newTools(h *fakeHost) *tools { return &tools{h: h} }

// handles reports whether argv is a tool of t rather than of h.
func handles(argv []string) bool { return argv[0] == "curl" }

func (t *tools) exec(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
	if !handles(argv) {
		return t.h.exec(ctx, argv, stdin)
	}
	h := t.h
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, slices.Clone(argv))
	key := strings.Join(argv, " ")
	if err := h.fail[key]; err != nil {
		return nil, []byte(err.Error()), err
	}
	return nil, nil, os.WriteFile(argv[6], []byte("base image"), 0o600)
}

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

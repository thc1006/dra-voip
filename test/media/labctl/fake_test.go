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
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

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
	fail     map[string]error
	out      map[string]string
	calls    [][]string
}

type fakeDomain struct {
	uuid, state string
	persistent  bool
	xml         string
}

type fakeNetwork struct {
	uuid, bridge, build string
	active              bool
}

func newFakeHost(t *testing.T) *fakeHost {
	return &fakeHost{t: t, domains: map[string]*fakeDomain{}, networks: map[string]*fakeNetwork{},
		fail: map[string]error{}, out: map[string]string{}}
}

func (h *fakeHost) env() Env {
	return Env{Exec: h.exec, Lab: lab.G0b(), URI: SystemURI, StateDir: h.t.TempDir(), EvidenceDir: h.t.TempDir()}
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
	if err := h.fail[key]; err != nil {
		return nil, []byte(err.Error()), err
	}
	if out, ok := h.out[key]; ok {
		return []byte(out), nil, nil
	}
	if cmd, ok := strings.CutPrefix(key, "sudo -n -- "); ok {
		return h.sudo(cmd)
	}
	if virsh, ok := strings.CutPrefix(key, "env LC_ALL=C virsh -c qemu:///system "); ok {
		return h.virsh(strings.Fields(virsh))
	}
	h.t.Errorf("fake host cannot run %q", argv)
	return nil, nil, &lab.ExitError{Code: 127}
}

func (h *fakeHost) sudo(cmd string) ([]byte, []byte, error) {
	switch cmd {
	case "nft list tables":
		t := slices.Clone(h.tables)
		if h.labTable != "" {
			t = append(t, "table bridge dravoip_lab")
		}
		return []byte(strings.Join(t, "\n") + "\n"), nil, nil
	case "nft -s list table bridge dravoip_lab":
		if h.labTable == "" {
			return nil, nil, &lab.ExitError{Code: 1, Stderr: "Error: No such file or directory"}
		}
		return []byte(h.labTable), nil, nil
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
	if a[0] == "net-dumpxml" {
		n, ok := h.networks[a[1]]
		if !ok {
			msg := fmt.Sprintf("error: failed to get network '%s'\n", a[1])
			return nil, []byte(msg), &lab.ExitError{Code: 1, Stderr: msg}
		}
		return []byte(n.xml(a[1])), nil, nil
	}
	name := a[len(a)-1]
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
	virshKey("list "), virshKey("domuuid "), virshKey("domstate "), virshKey("dumpxml "),
	virshKey("net-list "), virshKey("net-dumpxml "), sudoKey("nft list tables"), sudoKey("nft -s list "),
}

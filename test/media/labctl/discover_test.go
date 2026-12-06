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
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestVirsh(t *testing.T) {
	h := newFakeHost(t)
	h.domains["other-vm"] = &fakeDomain{state: "running", persistent: true}
	e := h.env()
	names, err := e.virshList(t.Context(), "list", "--all", "--name")
	if err != nil || !slices.Equal(names, []string{"other-vm"}) {
		t.Errorf("list: %q %v", names, err)
	}
	if want := []string{"env", "LC_ALL=C", "virsh", "-c", "qemu:///system", "list", "--all", "--name"}; !slices.Equal(h.calls[0], want) {
		t.Errorf("argv %q, want %q", h.calls[0], want)
	}
	h.fail[virshKey("list", "--name")] = &lab.ExitError{Code: 1, Stderr: "error: failed to connect to the hypervisor"}
	if names, err := e.virshList(t.Context(), "list", "--name"); err == nil {
		t.Errorf("a failed virsh listed %q", names)
	}
	for _, uri := range []string{"", "qemu+ssh://lab/system", "qemu:///session"} {
		e.URI = uri
		if _, err := e.virsh(t.Context(), "list", "--all", "--name"); err == nil {
			t.Errorf("URI %q was taken", uri)
		}
	}
	if len(h.calls) != 2 {
		t.Errorf("%d calls, want 2: another URI must not reach virsh", len(h.calls))
	}
}

func discoverDomainsOf(t *testing.T, h *fakeHost) (Found, error) {
	t.Helper()
	var f Found
	err := discoverDomains(t.Context(), h.env(), &f)
	return f, err
}

func TestDiscoverDomains(t *testing.T) {
	h := newFakeHost(t)
	h.labDomains(testBuild)
	h.domains["other-vm"] = &fakeDomain{uuid: "11111111-2222-3333-4444-555555555555", state: "running", persistent: true}
	f, err := discoverDomainsOf(t, h)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range f.Domains {
		names = append(names, d.Name)
		vm := strings.TrimPrefix(d.Name, lab.DomainPrefix)
		want, _ := lab.VMUUID(vm)
		if d.UUID != want || d.State != "running" || !d.Active || !d.Persistent {
			t.Errorf("%s: %+v", d.Name, d)
		}
	}
	if want := []string{"dravoip-lab-cp", "dravoip-lab-worker-a", "dravoip-lab-worker-b", "dravoip-lab-ua-1", "dravoip-lab-ua-2"}; !slices.Equal(names, want) {
		t.Errorf("domains %q, want %q", names, want)
	}
	if len(f.Unknown) != 0 {
		t.Errorf("unknown %q", f.Unknown)
	}
}

func TestDiscoverDomainStates(t *testing.T) {
	for _, c := range []struct {
		state              string
		persistent, active bool
	}{
		{"running", true, true},
		{"paused", true, true},
		{"pmsuspended", true, true},
		{"in shutdown", true, true},
		{"crashed", true, true},
		{"shut off", true, false},
		{"running", false, true},
	} {
		h := newFakeHost(t)
		h.labDomains(testBuild)
		cp := h.domains["dravoip-lab-cp"]
		cp.state, cp.persistent = c.state, c.persistent
		f, err := discoverDomainsOf(t, h)
		if err != nil {
			t.Fatal(err)
		}
		if d := f.Domains[0]; d.State != c.state || d.Active != c.active || d.Persistent != c.persistent {
			t.Errorf("%s persistent %v: found %+v", c.state, c.persistent, d)
		}
	}
}

// A domain that came between the lists is in the active or the transient
// list only.
func TestDiscoverActiveNotListed(t *testing.T) {
	for _, args := range [][]string{{"list", "--name"}, {"list", "--all", "--transient", "--name"}} {
		h := newFakeHost(t)
		h.labDomains(testBuild)
		delete(h.domains, "dravoip-lab-ua-1")
		h.out[virshKey(args...)] = "dravoip-lab-ua-1\n\n"
		f, err := discoverDomainsOf(t, h)
		if err != nil {
			t.Fatal(err)
		}
		if len(f.Unknown) != 1 || !strings.Contains(f.Unknown[0], "dravoip-lab-ua-1") {
			t.Errorf("%q lists ua-1: unknown %q", args, f.Unknown)
		}
	}
}

func TestDiscoverRefusesPrefixWithForeignUUID(t *testing.T) {
	h := newFakeHost(t)
	h.labDomains(testBuild)
	h.domains["dravoip-lab-cp"].uuid = "11111111-2222-3333-4444-555555555555"
	_, err := discoverDomainsOf(t, h)
	if err == nil {
		t.Fatal("a lab name with another UUID was taken")
	}
	for _, s := range []string{"dravoip-lab-cp", "11111111-2222-3333-4444-555555555555", "d53e25a8-fc83-5525-bf5a-1a69f1c9fc22"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q does not name %s", err, s)
		}
	}
}

func TestDiscoverRefusesUnknownLabName(t *testing.T) {
	h := newFakeHost(t)
	h.labDomains(testBuild)
	h.domains["dravoip-lab-worker-c"] = &fakeDomain{uuid: "11111111-2222-3333-4444-555555555555", state: "running", persistent: true}
	if _, err := discoverDomainsOf(t, h); err == nil || !strings.Contains(err.Error(), "dravoip-lab-worker-c") {
		t.Errorf("worker-c, which is no lab VM, gave %v", err)
	}
}

func TestDiscoverIgnoresOtherTools(t *testing.T) {
	h := newFakeHost(t)
	h.labDomains(testBuild)
	others := []string{"dravoip-spike-vm1", "dravoip-other-vm2", "default"}
	for _, n := range others {
		h.domains[n] = &fakeDomain{uuid: "11111111-2222-3333-4444-555555555555", state: "shut off", persistent: true}
	}
	f, err := discoverDomainsOf(t, h)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Domains {
		if slices.Contains(others, d.Name) {
			t.Errorf("found %s", d.Name)
		}
	}
	if c := h.changing(); len(c) != 0 {
		t.Errorf("changing calls %q", c)
	}
	for _, c := range h.calls {
		if slices.Contains(others, c[len(c)-1]) {
			t.Errorf("queried %q", c)
		}
	}
}

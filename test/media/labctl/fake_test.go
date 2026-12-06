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

// fakeHost is a lab host for tests. virsh acts on its domains, and every
// argv is recorded. fail makes an argv, joined by spaces, fail before it
// acts.
type fakeHost struct {
	t       *testing.T
	mu      sync.Mutex
	domains map[string]*fakeDomain
	fail    map[string]error
	out     map[string]string
	calls   [][]string
}

type fakeDomain struct {
	uuid, state string
	persistent  bool
	xml         string
}

func newFakeHost(t *testing.T) *fakeHost {
	return &fakeHost{t: t, domains: map[string]*fakeDomain{}, fail: map[string]error{}, out: map[string]string{}}
}

func (h *fakeHost) env() Env {
	return Env{Exec: h.exec, Lab: lab.G0b(), URI: SystemURI, StateDir: h.t.TempDir(), EvidenceDir: h.t.TempDir()}
}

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
	if virsh, ok := strings.CutPrefix(key, "env LC_ALL=C virsh -c qemu:///system "); ok {
		return h.virsh(strings.Fields(virsh))
	}
	h.t.Errorf("fake host cannot run %q", argv)
	return nil, nil, &lab.ExitError{Code: 127}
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

// virshKey is the key of a virsh argv in fail and out.
func virshKey(args ...string) string {
	return "env LC_ALL=C virsh -c qemu:///system " + strings.Join(args, " ")
}

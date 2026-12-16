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
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// snapHost is a vmHost whose domains take snapshots: snaps maps a domain
// to its snapshots by name, current to its current one. stuck domains
// ignore shutdown; lost argvs act and then fail, as if the reply was lost.
type snapHost struct {
	*vmHost
	snaps   map[string]map[string]*fakeSnap
	current map[string]string
	stuck   map[string]bool
	lost    map[string]bool
}

type fakeSnap struct{ desc, state, parent string }

func newSnapHost(t *testing.T) *snapHost {
	h := &snapHost{vmHost: newVMHost(t), snaps: map[string]map[string]*fakeSnap{}, current: map[string]string{},
		stuck: map[string]bool{}, lost: map[string]bool{}}
	h.labDomains(testBuild)
	return h
}

func (h *snapHost) env() Env {
	e := h.vmHost.env()
	e.Exec = h.exec
	return e
}

func (h *snapHost) exec(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
	args, ok := strings.CutPrefix(strings.Join(argv, " "), "env LC_ALL=C virsh -c qemu:///system ")
	a := strings.Fields(args)
	if !ok || !slices.Contains([]string{"shutdown", "start", "snapshot-list", "snapshot-create-as", "snapshot-dumpxml", "snapshot-revert", "snapshot-current", "snapshot-delete"}, a[0]) {
		return h.vmHost.exec(ctx, argv, stdin)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, slices.Clone(argv))
	key := strings.Join(argv, " ")
	if b := h.before[key]; b != nil {
		b()
	}
	if err := h.fail[key]; err != nil {
		return nil, []byte(err.Error()), err
	}
	out, err := h.virshSnap(argv[5:])
	if err == nil && h.lost[key] {
		err = &lab.ExitError{Code: 1, Stderr: "error: reply lost"}
	}
	return out, nil, err
}

// virshSnap takes argv as labctl passes it, keeping a description whole.
func (h *snapHost) virshSnap(a []string) ([]byte, error) {
	d, name := h.domains[a[1]], a[1]
	if a[0] == "snapshot-create-as" {
		d, name = h.domains[a[2]], a[2]
	}
	if d == nil {
		return nil, &lab.ExitError{Code: 1, Stderr: "error: failed to get domain"}
	}
	snaps := h.snaps[name]
	switch a[0] {
	case "shutdown":
		if !h.stuck[name] {
			d.state = "shut off"
		}
	case "start":
		d.state = "running"
	case "snapshot-list":
		return []byte(strings.Join(slices.Sorted(maps.Keys(snaps)), "\n") + "\n\n"), nil
	case "snapshot-create-as":
		if snaps[a[4]] != nil {
			return nil, &lab.ExitError{Code: 1, Stderr: "error: snapshot exists"}
		}
		if h.snaps[name] == nil {
			h.snaps[name] = map[string]*fakeSnap{}
		}
		h.snaps[name][a[4]] = &fakeSnap{desc: a[6], state: strings.ReplaceAll(d.state, " ", ""), parent: h.current[name]}
		h.current[name] = a[4]
	case "snapshot-dumpxml":
		s := snaps[a[2]]
		if s == nil {
			return nil, &lab.ExitError{Code: 1, Stderr: "error: snapshot not found"}
		}
		return fmt.Appendf(nil, "<domainsnapshot>\n  <name>%s</name>\n  <description>%s</description>\n  <state>%s</state>\n  <domain type='kvm'>\n    <name>%s</name>\n    <uuid>%s</uuid>\n  </domain>\n</domainsnapshot>\n",
			a[2], s.desc, s.state, name, d.uuid), nil
	case "snapshot-revert":
		s := snaps[a[2]]
		if s == nil {
			return nil, &lab.ExitError{Code: 1, Stderr: "error: snapshot not found"}
		}
		d.state, h.current[name] = s.state, a[2]
		if s.state == "shutoff" {
			d.state = "shut off"
		}
	case "snapshot-delete":
		if snaps[a[2]] == nil {
			return nil, &lab.ExitError{Code: 1, Stderr: "error: snapshot not found"}
		}
		// libvirt makes the parent current when the current one goes.
		if h.current[name] == a[2] {
			h.current[name] = snaps[a[2]].parent
		}
		delete(snaps, a[2])
	case "snapshot-current":
		if h.current[name] == "" {
			return nil, &lab.ExitError{Code: 1, Stderr: "error: no current snapshot"}
		}
		return []byte(h.current[name] + "\n"), nil
	}
	return nil, nil
}

// snap gives every lab domain the base snapshot of generation gen.
func (h *snapHost) snap(gen string) {
	for _, vm := range lab.G0b().Names() {
		h.snaps[lab.DomainName(vm)] = map[string]*fakeSnap{lab.SnapshotName: {desc: gen, state: "shutoff"}}
		h.current[lab.DomainName(vm)] = lab.SnapshotName
	}
}

func init() {
	readOnly = append(readOnly, virshKey("snapshot-list "), virshKey("snapshot-dumpxml "), virshKey("snapshot-current "))
}

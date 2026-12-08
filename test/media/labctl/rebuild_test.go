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
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// wholeLab is a host with the whole lab of testBuild running, current and
// with its base snapshot, and the up fakes. build makes the lab of an
// attempt on it.
func wholeLab(t *testing.T) (h *snapHost, e Env, build func(*Attempt) error) {
	t.Helper()
	h = newSnapHost(t)
	h.bootable()
	newHostReads(t, h.fakeHost)
	e = h.env()
	fakeClock(&e)
	build = func(a *Attempt) error {
		h.labDomains(a.StateFile.BuildID)
		h.labNetworks(a.StateFile.BuildID)
		h.labTable = labListing
		h.labFiles()
		h.files[lab.DiskPath("cp")] = fakeFile{mode: 0o600, uid: 64055, gid: 992, blocks: 8}
		for _, r := range labResources(h.fakeHost) {
			if err := errors.Join(a.Intent(Resource{Kind: r.Kind, Name: r.Name}), a.Created(r)); err != nil {
				return err
			}
		}
		return nil
	}
	a, err := NewAttempt(e.StateDir, testBuild, prereqRaw())
	if err != nil {
		t.Fatal(err)
	}
	err = build(a)
	if err == nil {
		err = a.Publish()
	}
	if err != nil {
		t.Fatal(err)
	}
	h.snap(testGen)
	p := &SnapshotProgress{Schema: 1, BuildID: testBuild, Name: lab.SnapshotName, Op: OpCreate, Generation: testGen,
		State: ProgressComplete, VMs: allSteps(VMDone)}
	if err := writeProgress(e.StateDir, p); err != nil {
		t.Fatal(err)
	}
	return h, e, build
}

func TestStartingLab(t *testing.T) {
	_, e, _ := wholeLab(t)
	_, n, err := startingLab(t.Context(), e)
	if want := (InventoryCount{Domains: 5, ActiveDomains: 5, Networks: 2, Snapshots: 5, Table: true, ImageBytes: 8 * 512}); err != nil || n != want {
		t.Errorf("counted %+v, %v; want %+v", n, err, want)
	}
	for name, change := range map[string]func(*snapHost, Env){
		"no current": func(_ *snapHost, e Env) {
			if err := os.Remove(filepath.Join(e.StateDir, "current")); err != nil {
				t.Fatal(err)
			}
		},
		"a domain gone":      func(h *snapHost, _ Env) { delete(h.domains, lab.DomainName("ua-2")) },
		"a domain shut off":  func(h *snapHost, _ Env) { h.domains[lab.DomainName("worker-a")].state = "shut off" },
		"a network inactive": func(h *snapHost, _ Env) { h.networks[lab.MediaNetwork].active = false },
		"no table":           func(h *snapHost, _ Env) { h.labTable = "" },
		"no base snapshot":   func(h *snapHost, _ Env) { delete(h.snaps, lab.DomainName("cp")) },
		"no snapshot record": func(_ *snapHost, e Env) {
			if err := os.Remove(filepath.Join(e.StateDir, "builds", testBuild, "snapshot.json")); err != nil {
				t.Fatal(err)
			}
		},
		"base snapshots without a record": func(h *snapHost, e Env) {
			if err := os.Remove(filepath.Join(e.StateDir, "builds", testBuild, "snapshot.json")); err != nil {
				t.Fatal(err)
			}
			for _, snaps := range h.snaps {
				snaps[lab.SnapshotName].desc = ""
			}
		},
		"a revert in progress": func(_ *snapHost, e Env) {
			p := &SnapshotProgress{Schema: 1, BuildID: testBuild, Name: lab.SnapshotName, Op: OpRevert, Generation: testGen,
				State: ProgressInProgress, VMs: allSteps(VMPending)}
			if err := writeProgress(e.StateDir, p); err != nil {
				t.Fatal(err)
			}
		},
		"a lab domain of another build": func(h *snapHost, _ Env) {
			h.domains[lab.DomainName("cp")].xml = domainXML("cp", otherBuild, "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, e, _ := wholeLab(t)
			change(h, e)
			if _, _, err := startingLab(t.Context(), e); err == nil {
				t.Error("no error")
			}
			if c := h.changing(); len(c) != 0 {
				t.Errorf("changed the host: %q; want no change", c)
			}
		})
	}
}

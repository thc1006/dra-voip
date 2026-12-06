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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestDownZeroWritesBeforeOwnership(t *testing.T) {
	for name, spoil := range map[string]func(h *fakeHost, e Env){
		"domain of another build":  func(h *fakeHost, e Env) { h.domains["dravoip-lab-ua-2"].xml = domainXML("ua-2", otherBuild, "") },
		"network of another build": func(h *fakeHost, e Env) { h.networks[lab.MgmtNetwork].build = otherBuild },
		"unknown query":            func(h *fakeHost, e Env) { h.fail[virshKey("domstate", "dravoip-lab-cp")] = &lab.ExitError{Code: 1} },
		"another domain uses lab-media": func(h *fakeHost, e Env) {
			h.domains["other-vm"] = &fakeDomain{uuid: "11111111-2222-3333-4444-555555555555", state: "running", persistent: true,
				xml: "<domain><name>other-vm</name><devices><interface type='network'><source network='dravoip-lab-media'/></interface></devices></domain>"}
		},
		"stray file in the image directory": func(h *fakeHost, e Env) { h.files[lab.ImageDir+"/notes.txt"] = fakeFile{mode: 0o644} },
		"table listed other than loaded": func(h *fakeHost, e Env) {
			recordAgain(t, e, Resource{Kind: KindTable, Name: tableName, Step: StepCreated, Detail: map[string]string{"sha256": sha256Hex("x")}})
		},
		"table in no inventory": func(h *fakeHost, e Env) { unrecord(t, e, KindTable, tableName) },
		"domain recorded removed": func(h *fakeHost, e Env) {
			recordAgain(t, e, Resource{Kind: KindDomain, Name: "dravoip-lab-ua-2", Step: StepRemoved})
		},
		"pointers to two builds": func(h *fakeHost, e Env) {
			from, to := filepath.Join(e.StateDir, "builds", testBuild), filepath.Join(e.StateDir, "builds", otherBuild)
			if err := os.Mkdir(to, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"state.json", "resources.json"} {
				b, err := os.ReadFile(filepath.Join(from, name))
				if err == nil {
					err = os.WriteFile(filepath.Join(to, name), []byte(strings.ReplaceAll(string(b), testBuild, otherBuild)), 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(e.StateDir, "pending"), []byte(otherBuild+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"broken state file": func(h *fakeHost, e Env) {
			if err := os.WriteFile(filepath.Join(e.StateDir, "builds", testBuild, "state.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, e := labHost(t, true, nil)
			spoil(h, e)
			before, evBefore := tree(t, e.StateDir), tree(t, e.EvidenceDir)
			if _, err := prepareDown(t.Context(), e, DownOptions{}); err == nil {
				t.Fatal("teardown was not refused")
			}
			if c := h.changing(); len(c) != 0 {
				t.Errorf("changing calls %q", c)
			}
			if after := tree(t, e.StateDir); !maps.Equal(before, after) {
				t.Error("the state directory changed")
			}
			if after := tree(t, e.EvidenceDir); !maps.Equal(evBefore, after) {
				t.Error("the evidence directory changed")
			}
		})
	}
}

// unrecord drops the record of kind and name from e's current build.
func unrecord(t *testing.T, e Env, kind, name string) {
	t.Helper()
	a := load(t, e.StateDir).Current
	a.Inventory.Resources = slices.DeleteFunc(a.Inventory.Resources, func(r Resource) bool { return r.Kind == kind && r.Name == name })
	if err := a.writeJSON(resourceName, a.Inventory); err != nil {
		t.Fatal(err)
	}
}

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
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// labHost is a fake host with a whole lab of build testBuild, whose
// inventory records every resource as created, but those skip drops.
func labHost(t *testing.T, publish bool, skip func(Resource) bool) (*fakeHost, Env) {
	t.Helper()
	h := newFakeHost(t)
	h.labDomains(testBuild)
	h.labNetworks(testBuild)
	e := h.env()
	a, err := NewAttempt(e.StateDir, testBuild, prereqRaw())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range labResources(h) {
		if skip != nil && skip(r) {
			continue
		}
		if err := a.Intent(Resource{Kind: r.Kind, Name: r.Name}); err != nil {
			t.Fatal(err)
		}
		if err := a.Created(r); err != nil {
			t.Fatal(err)
		}
	}
	if publish {
		if err := a.Publish(); err != nil {
			t.Fatal(err)
		}
	}
	return h, e
}

// labResources are the inventory records of what h holds, as up makes
// them.
func labResources(h *fakeHost) []Resource {
	var r []Resource
	for _, n := range slices.Sorted(maps.Keys(h.domains)) {
		if strings.HasPrefix(n, lab.DomainPrefix) {
			r = append(r, Resource{Kind: KindDomain, Name: n, Detail: map[string]string{"uuid": h.domains[n].uuid}})
		}
	}
	for _, n := range slices.Sorted(maps.Keys(h.networks)) {
		r = append(r, Resource{Kind: KindNetwork, Name: n, Detail: map[string]string{"uuid": h.networks[n].uuid, "bridge": h.networks[n].bridge}})
	}
	if h.labTable != "" {
		r = append(r, Resource{Kind: KindTable, Name: tableName, Detail: map[string]string{"sha256": sha256Hex(h.labTable)}})
	}
	return r
}

func classifyOf(t *testing.T, h *fakeHost, e Env) Verdict {
	t.Helper()
	f, err := Discover(t.Context(), e)
	if err != nil {
		t.Fatal(err)
	}
	s, err := LoadState(e.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	v, err := Classify(t.Context(), e, f, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestClassifyOwned(t *testing.T) {
	h, e := labHost(t, true, nil)
	v := classifyOf(t, h, e)
	if len(v.Foreign)+len(v.Unknown)+len(v.Consumers) != 0 {
		t.Fatalf("foreign %q, unknown %q, consumers %q", v.Foreign, v.Unknown, v.Consumers)
	}
	// 5 domains and 2 networks.
	if len(v.Owned) != 7 {
		t.Errorf("%d owned, want 7", len(v.Owned))
	}
}

func TestClassifyPending(t *testing.T) {
	h, e := labHost(t, false, nil)
	v := classifyOf(t, h, e)
	if len(v.Owned) != 7 || len(v.Foreign)+len(v.Unknown) != 0 {
		t.Errorf("%d owned, foreign %q, unknown %q", len(v.Owned), v.Foreign, v.Unknown)
	}
}

func TestClassifyForeignBuild(t *testing.T) {
	h, e := labHost(t, true, func(r Resource) bool { return r.Name == "dravoip-lab-ua-1" || r.Kind == KindTable })
	h.labTable = labListing
	h.domains["dravoip-lab-cp"].xml = domainXML("cp", otherBuild, "")
	h.domains["dravoip-lab-worker-a"].xml = domainXML("worker-b", testBuild, "")
	h.networks[lab.MediaNetwork].uuid = "8c3f2e74-5f30-4b8d-9e3c-2d4e5f607182"
	v := classifyOf(t, h, e)
	// The table is loaded and in no inventory.
	for _, want := range []string{"dravoip-lab-cp", "dravoip-lab-worker-a", "dravoip-lab-ua-1", lab.MediaNetwork, tableName} {
		if !slices.ContainsFunc(v.Foreign, func(s string) bool { return strings.Contains(s, want+" ") }) {
			t.Errorf("%s is not foreign: %q", want, v.Foreign)
		}
	}
	if len(v.Foreign) != 5 {
		t.Errorf("foreign %q", v.Foreign)
	}
}

// recordAgain replaces the inventory records of e's current build that
// match with r's kind and name by r.
func recordAgain(t *testing.T, e Env, rs ...Resource) {
	t.Helper()
	a := load(t, e.StateDir).Current
	for _, r := range rs {
		i := a.find(r)
		if i < 0 {
			t.Fatalf("%s %s is not recorded", r.Kind, r.Name)
		}
		a.Inventory.Resources[i] = r
	}
	if err := a.writeJSON(resourceName, a.Inventory); err != nil {
		t.Fatal(err)
	}
}

func TestClassifyCreatedWithoutIdentity(t *testing.T) {
	_, e := labHost(t, true, nil)
	recordAgain(t, e,
		Resource{Kind: KindDomain, Name: "dravoip-lab-cp", Step: StepCreated},
		Resource{Kind: KindNetwork, Name: lab.MgmtNetwork, Step: StepCreated, Detail: map[string]string{"bridge": lab.MgmtBridge}},
		Resource{Kind: KindNetwork, Name: lab.MediaNetwork, Step: StepIntent})
	v := classifyOf(t, nil, e)
	if len(v.Foreign) != 2 || !strings.Contains(v.Foreign[0], "dravoip-lab-cp ") || !strings.Contains(v.Foreign[1], lab.MgmtNetwork+" ") {
		t.Errorf("foreign %q, want cp and lab-mgmt, recorded as created without a UUID", v.Foreign)
	}
}

func TestClassifyRemovedReappears(t *testing.T) {
	_, e := labHost(t, true, nil)
	gone := []Resource{{Kind: KindDomain, Name: "dravoip-lab-cp"}, {Kind: KindNetwork, Name: lab.MgmtNetwork}}
	for i := range gone {
		gone[i].Step = StepRemoved
	}
	recordAgain(t, e, gone...)
	v := classifyOf(t, nil, e)
	for _, r := range gone {
		if !slices.ContainsFunc(v.Foreign, func(s string) bool { return strings.Contains(s, r.Name+" ") }) {
			t.Errorf("%s %s, recorded removed, is not foreign: %q", r.Kind, r.Name, v.Foreign)
		}
	}
	if len(v.Foreign) != len(gone) {
		t.Errorf("foreign %q", v.Foreign)
	}
}

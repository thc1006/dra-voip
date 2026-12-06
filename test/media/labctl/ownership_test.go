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

// labHost is a fake host with a whole lab of build testBuild, whose
// inventory records every resource as created, but those skip drops.
func labHost(t *testing.T, publish bool, skip func(Resource) bool) (*fakeHost, Env) {
	t.Helper()
	h := newFakeHost(t)
	h.labDomains(testBuild)
	h.labNetworks(testBuild)
	h.labTable = labListing
	h.labFiles()
	h.files[lab.SerialPath("cp")+".0"] = fakeFile{mode: 0o600}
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
// them: rotated serial logs have none of their own.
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
	for _, p := range slices.Sorted(maps.Keys(h.files)) {
		switch class, rec := imageFile(lab.G0b(), p); {
		case h.files[p].mode.IsDir():
			r = append(r, Resource{Kind: KindDir, Name: p})
		case rec == p:
			r = append(r, Resource{Kind: KindFile, Name: p, Detail: map[string]string{"class": class}})
		}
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
	// 5 domains, 2 networks, the table, 2 directories, 2 boot files, 5
	// disks, 5 seeds, 5 serial logs and cp's rotated one.
	if len(v.Owned) != 28 {
		t.Errorf("%d owned, want 28", len(v.Owned))
	}

	// Without the records libvirt and install -d make for, the seven are
	// someone else's, and so is the rotated log.
	unrecorded := func(r Resource) bool { return r.Kind == KindDir || r.Detail["class"] == "serial-log" }
	h, e = labHost(t, true, unrecorded)
	v = classifyOf(t, h, e)
	if len(v.Foreign) != 8 {
		t.Errorf("foreign %q, want the 7 and cp-serial.log.0", v.Foreign)
	}
}

func TestClassifyPending(t *testing.T) {
	h, e := labHost(t, false, nil)
	v := classifyOf(t, h, e)
	if len(v.Owned) != 28 || len(v.Foreign)+len(v.Unknown) != 0 {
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
	gone := []Resource{{Kind: KindDomain, Name: "dravoip-lab-cp"}, {Kind: KindNetwork, Name: lab.MgmtNetwork},
		{Kind: KindFile, Name: lab.DiskPath("cp")}, {Kind: KindTable, Name: tableName}}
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

func TestClassifyForeignTable(t *testing.T) {
	_, e := labHost(t, true, nil)
	recordAgain(t, e, Resource{Kind: KindTable, Name: tableName, Step: StepCreated, Detail: map[string]string{"sha256": sha256Hex("table bridge dravoip_lab {\n}\n")}})
	if v := classifyOf(t, nil, e); len(v.Foreign) != 1 || !strings.Contains(v.Foreign[0], tableName) {
		t.Errorf("a table listing other than loaded: foreign %q", v.Foreign)
	}
}

func TestClassifyTableIntentOnly(t *testing.T) {
	intentOnly := func(t *testing.T, listing string, raw HostRaw) (*fakeHost, Env) {
		h, e := labHost(t, false, func(r Resource) bool { return r.Kind == KindTable })
		h.labTable = listing
		s, err := LoadState(e.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Pending.Intent(Resource{Kind: KindTable, Name: tableName}); err != nil {
			t.Fatal(err)
		}
		return h, e
	}
	for name, c := range map[string]struct {
		listing string
		before  string
		want    string
	}{
		"loaded by the build": {labListing, "", "owned"},
		"there before":        {labListing, "table bridge dravoip_lab\n", "foreign"},
		"extra chain":         {strings.Replace(labListing, "\tchain post {", "\tchain zzz {\n\t\ttype filter hook postrouting priority 0; policy accept;\n\t}\n\tchain post {", 1), "", "foreign"},
		"no post":             {labListing[:strings.Index(labListing, "\n\tchain post")] + "\n}\n", "", "foreign"},
		"no probe rule":       {strings.Replace(labListing, ` comment "dravoip:probe"`, "", 1), "", "foreign"},
		"other interface":     {strings.Replace(labListing, "lm-ua-1", "vnet0", 1), "", "foreign"},
		"baseline unreadable": {labListing, "-", "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			h, e := intentOnly(t, c.listing, prereqRaw())
			host := filepath.Join(e.StateDir, "builds", testBuild, "host", "tables-before-prereq.txt")
			var err error
			switch c.before {
			case "-":
				err = os.Remove(host)
			case "":
			default:
				err = os.WriteFile(host, []byte(c.before), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			v := classifyOf(t, h, e)
			got := "owned"
			if slices.ContainsFunc(v.Foreign, func(s string) bool { return strings.Contains(s, tableName) }) {
				got = "foreign"
			}
			if slices.ContainsFunc(v.Unknown, func(s string) bool { return strings.Contains(s, tableName) }) {
				got = "unknown"
			}
			if got != c.want {
				t.Errorf("table is %s, want %s: foreign %q, unknown %q", got, c.want, v.Foreign, v.Unknown)
			}
		})
	}
}

func TestTableListingLint(t *testing.T) {
	taps := labTaps(lab.G0b())
	pre := "\tchain pre {\n\t\ttype filter hook prerouting priority 0; policy accept;\n"
	post := "\tchain post {\n\t\ttype filter hook postrouting priority 0; policy accept;\n\t}\n"
	probe := "\t\tiifname \"lm-ua-1\" ether type 0x88b5 counter comment \"dravoip:probe\"\n"
	table := func(chains ...string) string {
		return "table bridge dravoip_lab {\n" + strings.Join(chains, "") + "}\n"
	}
	if err := checkTableListing(labListing, taps); err != nil {
		t.Errorf("the lab table: %v", err)
	}
	if err := checkTableListing(lab.LabTable(lab.TableConfig{ProbeTap: "lm-ua-1"}), taps); err != nil {
		t.Errorf("LabTable's script: %v", err)
	}
	for name, text := range map[string]string{
		"vnet0":                strings.Replace(labListing, "lm-ua-1", "vnet0", 1),
		"ct state":             strings.Replace(labListing, "ether type 0x88b5", "ct state new", 1),
		"empty":                "",
		"empty table":          table(),
		"extra chain":          table(pre+probe+"\t}\n", post, "\tchain zzz {\n\t\ttype filter hook prerouting priority 0; policy accept;\n\t}\n"),
		"other chain names":    strings.ReplaceAll(strings.ReplaceAll(labListing, "chain pre ", "chain in "), "chain post ", "chain out "),
		"post is prerouting":   table(pre+probe+"\t}\n", strings.Replace(post, "postrouting", "prerouting", 1)),
		"no probe rule":        table(pre+"\t}\n", post),
		"pre is postrouting":   table(strings.Replace(pre, "prerouting", "postrouting", 1)+probe+"\t}\n", post),
		"probe only in post":   table(pre+"\t}\n", strings.Replace(post, "\t}\n", strings.Replace(probe, "iifname", "oifname", 1)+"\t}\n", 1)),
		"probe in a comment":   table(pre+"\t\t# comment \"dravoip:probe\"\n\t}\n", post),
		"one-line extra chain": table(pre+probe+"\t}\n", post, "\tchain zzz { type filter hook prerouting priority 0; policy accept; }\n"),
	} {
		if err := checkTableListing(text, taps); err == nil {
			t.Errorf("%s passed", name)
		}
	}
}

func TestClassifyUnknown(t *testing.T) {
	h, e := labHost(t, true, nil)
	h.fail[virshKey("dumpxml", "dravoip-lab-ua-2")] = &lab.ExitError{Code: 1}
	v := classifyOf(t, h, e)
	if len(v.Unknown) != 1 || !strings.Contains(v.Unknown[0], "dravoip-lab-ua-2") {
		t.Errorf("unknown %q", v.Unknown)
	}
}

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

package oracle

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

// approve makes sums the only approved hashes for the rest of the test.
func approve(t *testing.T, sums ...string) {
	saved := Approved
	t.Cleanup(func() { Approved = saved })
	Approved = map[string]string{}
	for _, s := range sums {
		Approved[s] = "test"
	}
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestLoadApproved(t *testing.T) {
	b := readFixture(t)
	h := sum(b)
	copies := fstest.MapFS{"approved/" + h + ".json": {Data: b}}
	if _, _, err := loadApproved(copies, fixture); err == nil || !strings.Contains(err.Error(), h) {
		t.Errorf("unapproved: err %v, want it to name %s", err, h)
	}
	approve(t, h)
	if _, got, err := loadApproved(copies, fixture); err != nil || got != h {
		t.Errorf("approved: %s, %v", got, err)
	}
	if _, _, err := loadApproved(fstest.MapFS{}, fixture); err == nil {
		t.Error("approved without a copy: no error")
	}
	if _, _, err := LoadApproved(fixture); err == nil {
		t.Error("LoadApproved found an embedded copy of the fixture")
	}
}

// TestApprovedCopies checks that every approved hash has its copy and
// every copy is approved, in the tree and in made-up trees.
func TestApprovedCopies(t *testing.T) {
	if errs := checkCopies(approved); len(errs) > 0 {
		t.Error(errs)
	}
	b := readFixture(t)
	h := sum(b)
	approve(t, h)
	for name, c := range map[string]struct {
		fsys fstest.MapFS
		want int
	}{
		"copy":          {fstest.MapFS{"approved/" + h + ".json": {Data: b}, "approved/.gitkeep": {}}, 0},
		"no copy":       {fstest.MapFS{"approved/.gitkeep": {}}, 1},
		"other content": {fstest.MapFS{"approved/" + h + ".json": {Data: b[1:]}}, 1},
		"unapproved":    {fstest.MapFS{"approved/" + h + ".json": {Data: b}, "approved/" + strings.Repeat("0", 64) + ".json": {Data: b}}, 1},
		"not json":      {fstest.MapFS{"approved/" + h + ".json": {Data: b}, "approved/notes.txt": {}}, 1},
	} {
		if errs := checkCopies(c.fsys); len(errs) != c.want {
			t.Errorf("%s: %v, want %d problems", name, errs, c.want)
		}
	}
}

// TestApprovedLoad loads each approved copy as a baseline loads its file.
func TestApprovedLoad(t *testing.T) {
	for sha := range Approved {
		if _, got, err := LoadApproved(filepath.Join("approved", sha+".json")); err != nil || got != sha {
			t.Errorf("%s: got %s, %v", sha, got, err)
		}
	}
}

func TestLoadApprovedChecks(t *testing.T) {
	b := edit(t, func(m map[string]any) { obj(m, "marker")["samples"] = 80 })
	path := filepath.Join(t.TempDir(), "oracle-v1.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	approve(t, sum(b))
	copies := fstest.MapFS{"approved/" + sum(b) + ".json": {Data: b}}
	if _, _, err := loadApproved(copies, path); err == nil || !strings.Contains(err.Error(), "marker sha256-pcg-mod-v1, 80 samples") {
		t.Errorf("err %v, want Check's marker problem", err)
	}
}

func TestLoadByHash(t *testing.T) {
	b := readFixture(t)
	h := sum(b)
	other := strings.Repeat("0", 64)
	fsys := fstest.MapFS{
		"approved/" + h + ".json":     {Data: b},
		"approved/" + other + ".json": {Data: b},
	}
	approve(t, h, other)
	if p, err := loadByHash(fsys, h); err != nil || p.Version != Version {
		t.Errorf("LoadByHash(%s): %v", h, err)
	}
	if _, err := loadByHash(fsys, other); err == nil || !strings.Contains(err.Error(), h) {
		t.Errorf("name and content differ: err %v, want the content's hash", err)
	}
	if _, err := loadByHash(fstest.MapFS{"approved/" + h + ".json": {Data: bytes.ToUpper(b)}}, h); err == nil {
		t.Error("no error for other content")
	}
	delete(Approved, h)
	if _, err := loadByHash(fsys, h); err == nil || !strings.Contains(err.Error(), "not approved") {
		t.Errorf("unapproved copy: err %v", err)
	}
	if _, err := LoadByHash(h); err == nil {
		t.Error("LoadByHash found a copy before any approval")
	}
}

// TestMakefileOracle keeps make baseline-g0a's default oracle an
// approved one.
func TestMakefileOracle(t *testing.T) {
	b, err := os.ReadFile("../../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^G0A_ORACLE \?= (\S+)$`).FindSubmatch(b)
	if m == nil {
		t.Fatal("the Makefile has no G0A_ORACLE default")
	}
	if _, _, err := LoadApproved(filepath.Join("../../..", string(m[1]))); err != nil {
		t.Errorf("G0A_ORACLE %s: %v", m[1], err)
	}
}

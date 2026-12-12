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
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

// TestApprovedRevisions checks that each approved revision follows the
// approved file it names and keeps, byte for byte, what it does not name
// in changed.
func TestApprovedRevisions(t *testing.T) {
	for sha := range Approved {
		p, err := LoadByHash(sha)
		if err != nil {
			t.Fatal(err)
		}
		if p.Revision == 1 {
			continue
		}
		prev, err := LoadByHash(p.PreviousSHA256)
		if err != nil || prev.Revision != p.Revision-1 {
			t.Errorf("%s: previous %s has revision %d, want %d: %v", sha, p.PreviousSHA256, prev.Revision, p.Revision-1, err)
			continue
		}
		got, want := sections(t, sha, p), sections(t, p.PreviousSHA256, prev)
		for name, b := range want {
			if !slices.Contains(p.Changed, name) && !bytes.Equal(got[name], b) {
				t.Errorf("%s: %s differs from %s's, but changed is %q", sha, name, p.PreviousSHA256, p.Changed)
			}
		}
	}
}

// TestApprovedBatches checks that each batch has an approved calibration
// for baselines in its environments to be judged by.
func TestApprovedBatches(t *testing.T) {
	seen := map[string]bool{}
	for sha := range Approved {
		p, err := LoadByHash(sha)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range p.Batches {
			seen[b.Name] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(batchEnvironments)) {
		if !seen[name] {
			t.Errorf("batch %s is in no approved oracle", name)
		}
	}
}

// sections returns the text of the approved copy sha of p by the names
// changed uses: each batch by its name, and the other keys but the
// revision's own as top-level.
func sections(t *testing.T, sha string, p Params) map[string][]byte {
	t.Helper()
	b, err := approved.ReadFile("approved/" + sha + ".json")
	if err != nil {
		t.Fatal(err)
	}
	keys := members("", b, new([]error))
	var batches []json.RawMessage
	if err := json.Unmarshal(keys["batches"], &batches); err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for i, raw := range batches {
		out[p.Batches[i].Name] = raw
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		if !slices.Contains([]string{"revision", "previousSHA256", "changed", "batches"}, k) {
			out["top-level"] = append(append(out["top-level"], k...), keys[k]...)
		}
	}
	return out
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

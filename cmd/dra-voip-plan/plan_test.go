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

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/plan"
)

// inventory copies the planner's test inventory into dir.
func inventory(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile("../../internal/plan/testdata/base-lab.json")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "inventory.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPlanWritesOutput(t *testing.T) {
	d := t.TempDir()
	in, out := inventory(t, d), filepath.Join(d, "plan.json")
	var stdout, stderr bytes.Buffer
	if got := Main([]string{"plan", "-inventory", in, "-o", out}, &stdout, &stderr); got != 0 {
		t.Fatalf("exit %d, stderr %s", got, stderr.String())
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var o plan.Output
	if err := json.Unmarshal(b, &o); err != nil || o.Kind != "Plan" || len(o.Records) != 2 {
		t.Errorf("output %s: kind %q, %d records, %v; want Plan, 2 records", out, o.Kind, len(o.Records), err)
	}
	// A second run does not replace the first output.
	if got := Main([]string{"plan", "-inventory", in, "-o", out}, &stdout, &stderr); got != 1 {
		t.Errorf("second run: exit %d, want 1", got)
	}
}

func TestPlanRefusedWritesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		out     func(d, in string) string
		entries int // in the directory: the inventory and the symlinks
	}{
		"link to itself": {func(d, _ string) string { return symlink(t, "plan.json", filepath.Join(d, "plan.json")) }, 2},
		"loop with its parent": {func(d, _ string) string {
			return filepath.Join(symlink(t, filepath.Join(d, "loop"), filepath.Join(d, "loop")), "plan.json")
		}, 2},
		"the inventory": {func(_, in string) string { return in }, 1},
		"a collision": {func(d, in string) string {
			b, err := os.ReadFile(in)
			if err != nil {
				t.Fatal(err)
			}
			b = bytes.Replace(b, []byte(`"kamailioSetID": 2`), []byte(`"kamailioSetID": 1`), 1)
			if err := os.WriteFile(in, b, 0o600); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(d, "plan.json")
		}, 1},
	} {
		d := t.TempDir()
		in := inventory(t, d)
		out := tc.out(d, in)
		before, fi := read(t, in)
		var stdout, stderr bytes.Buffer
		if got := Main([]string{"plan", "-inventory", in, "-o", out}, &stdout, &stderr); got != 1 {
			t.Errorf("%s: exit %d, want 1", name, got)
		}
		if after, fi2 := read(t, in); !bytes.Equal(before, after) || !fi.ModTime().Equal(fi2.ModTime()) {
			t.Errorf("%s: the inventory changed", name)
		}
		if es, _ := os.ReadDir(d); len(es) != tc.entries {
			t.Errorf("%s: %d entries in the directory, want %d", name, len(es), tc.entries)
		}
	}
}

func read(t *testing.T, p string) ([]byte, os.FileInfo) {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return b, fi
}

func symlink(t *testing.T, target, link string) string {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}

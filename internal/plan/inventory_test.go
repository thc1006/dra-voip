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

package plan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const head = `{"apiVersion": "plan.dra.voip/v1alpha1", "kind": "Inventory"`

func writeFile(t *testing.T, data string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "inventory.json")
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadBaseLab(t *testing.T) {
	inv, err := Load("testdata/base-lab.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Nodes) != 2 || len(inv.Blocks) != 8 || *inv.Blocks[7].MediaFirst != 21256 {
		t.Errorf("got %d nodes and %d blocks, want 2 and 8 with the last at 21256", len(inv.Nodes), len(inv.Blocks))
	}
}

func TestLoadRejects(t *testing.T) {
	for name, data := range map[string]string{
		"no apiVersion":     `{"kind": "Inventory"}`,
		"null apiVersion":   `{"apiVersion": null, "kind": "Inventory"}`,
		"other apiVersion":  `{"apiVersion": "dra.voip/v1alpha1", "kind": "Inventory"}`,
		"no kind":           `{"apiVersion": "plan.dra.voip/v1alpha1"}`,
		"lowercase kind":    `{"apiVersion": "plan.dra.voip/v1alpha1", "kind": "inventory"}`,
		"duplicate key":     head + `, "nodes": {}, "nodes": {}}`,
		"duplicate node":    head + `, "nodes": {"a": {}, "a": {}}}`,
		"unknown field":     head + `, "node": {}}`,
		"case variant key":  head + `, "Nodes": {}}`,
		"invalid UTF-8":     head + ", \"nodes\": {\"\xff\": {}}}",
		"trailing value":    head + `} {}`,
		"leading zero":      head + `, "serviceNodePortRange": {"first": 030000, "last": 32767}}`,
		"YAML":              "apiVersion: plan.dra.voip/v1alpha1\nkind: Inventory\n",
		"string for number": head + `, "serviceNodePortRange": {"first": "30000", "last": 32767}}`,
	} {
		if _, err := Load(writeFile(t, data)); err == nil {
			t.Errorf("%s: Load(%q) = nil error, want one", name, data)
		}
	}
}

func TestLoadSizeLimit(t *testing.T) {
	pad := maxInventory - len(head) - 1
	if _, err := Load(writeFile(t, head+strings.Repeat(" ", pad)+"}")); err != nil {
		t.Errorf("1 MiB: %v", err)
	}
	if _, err := Load(writeFile(t, head+strings.Repeat(" ", pad+1)+"}")); err == nil {
		t.Error("1 MiB and a byte: nil error, want one")
	}
}

func TestLoadSymlinkLoop(t *testing.T) {
	d := t.TempDir()
	a, b := filepath.Join(d, "a"), filepath.Join(d, "b")
	if err := os.Symlink(b, a); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(a, b); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(a); err == nil {
		t.Error("Load of a symlink loop: nil error, want one")
	}
}

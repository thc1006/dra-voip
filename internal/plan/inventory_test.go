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
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/endpoint"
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

// rejected are inventories Load refuses, by why.
var rejected = map[string]string{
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
}

func TestLoadRejects(t *testing.T) {
	for name, data := range rejected {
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

// labA1 is the name of the first block of base-lab.json, from
// printf 'dra-voip-block-v2\nrealm=lab\n...authority=dra\n' | sha256sum.
const labA1 = "ep-0cb72c033ccec166614dd336"

// labFile writes base-lab.json, changed by edit, and returns its path.
func labFile(t *testing.T, edit func(inv, b0 map[string]any)) string {
	t.Helper()
	data, err := os.ReadFile("testdata/base-lab.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	edit(m, m["blocks"].([]any)[0].(map[string]any))
	if data, err = json.Marshal(m); err != nil {
		t.Fatal(err)
	}
	return writeFile(t, string(data))
}

// baseLab returns base-lab.json, changed by edit, decoded and laid out.
func baseLab(t *testing.T, edit func(inv, b0 map[string]any)) (layout, error) {
	t.Helper()
	inv, err := Load(labFile(t, edit))
	if err != nil {
		return layout{}, err
	}
	return inv.layout()
}

func TestLayoutBaseLab(t *testing.T) {
	l, err := baseLab(t, func(inv, b0 map[string]any) {
		b0["retired"], b0["givenName"] = true, labA1
		inv["retiredStatus"] = map[string]any{labA1: true}
	})
	if err != nil {
		t.Fatal(err)
	}
	b := l.blocks[0]
	if len(l.blocks) != 8 || b.Name != labA1 || b.Node != "worker-a" || !b.Retired || b.Clean == nil || !*b.Clean {
		t.Errorf("first of %d blocks: %+v, want %s on worker-a, retired clean", len(l.blocks), b, labA1)
	}
	if f := l.nodes["worker-b"]; *f.NodePort != endpoint.DefaultNodePortRange || f.UnprivilegedPortStart != 1024 || len(f.Metrics) != 1 {
		t.Errorf("worker-b: %+v", f)
	}
}

// Each retired block has the status given under its own name.
func TestLayoutRetiredStatus(t *testing.T) {
	l, err := baseLab(t, func(_, _ map[string]any) {})
	if err != nil {
		t.Fatal(err)
	}
	second := l.blocks[1].Name
	l, err = baseLab(t, func(inv, b0 map[string]any) {
		b0["retired"], inv["blocks"].([]any)[1].(map[string]any)["retired"] = true, true
		inv["retiredStatus"] = map[string]any{labA1: false, second: true}
	})
	if err != nil {
		t.Fatal(err)
	}
	if a, b := l.blocks[0].Clean, l.blocks[1].Clean; a == nil || *a || b == nil || !*b {
		t.Errorf("clean: %v and %v, want false for %s and true for %s", a, b, labA1, second)
	}
}

func TestLayoutRejects(t *testing.T) {
	node := func(inv map[string]any) map[string]any {
		return inv["nodes"].(map[string]any)["worker-a"].(map[string]any)
	}
	for name, tc := range map[string]struct {
		edit func(inv, b0 map[string]any)
		want string
	}{
		"unknown node":         {func(_, b0 map[string]any) { b0["nodeName"] = "worker-c" }, `blocks[0].nodeName: "worker-c" is not in nodes`},
		"record on two nodes":  {func(_, b0 map[string]any) { b0["nodeName"] = "worker-b" }, "blocks[1]: nodeName or ipFamily differs from blocks[0]"},
		"IPv6":                 {func(_, b0 map[string]any) { b0["ipFamily"] = "IPv6" }, `blocks[0].ipFamily: "IPv6", want IPv4`},
		"schema v1":            {func(_, b0 map[string]any) { b0["schemaVersion"] = "dra-voip-block-v1" }, "blocks[0].schemaVersion"},
		"other given name":     {func(_, b0 map[string]any) { b0["givenName"] = "ep-0cb72c033ccec166614dd337" }, "is not the block's name " + labA1},
		"null realm":           {func(_, b0 map[string]any) { b0["realm"] = nil }, "blocks[0].realm: missing"},
		"no gate port":         {func(_, b0 map[string]any) { delete(b0["gateIngress"].(map[string]any), "port") }, "blocks[0].gateIngress.port: missing"},
		"empty realm":          {func(_, b0 map[string]any) { b0["realm"] = "" }, "blocks[0]: realm: required"},
		"no retired":           {func(_, b0 map[string]any) { delete(b0, "retired") }, "blocks[0].retired: missing"},
		"no unprivileged port": {func(inv, _ map[string]any) { delete(node(inv), "ipUnprivilegedPortStart") }, "nodes.worker-a.ipUnprivilegedPortStart: missing"},
		"null unprivileged":    {func(inv, _ map[string]any) { node(inv)["ipUnprivilegedPortStart"] = nil }, "ipUnprivilegedPortStart: missing"},
		"unprivileged string":  {func(inv, _ map[string]any) { node(inv)["ipUnprivilegedPortStart"] = "1024" }, "cannot unmarshal string"},
		"unprivileged 65536":   {func(inv, _ map[string]any) { node(inv)["ipUnprivilegedPortStart"] = 65536 }, "65536 is outside 0 to 65535"},
		"no addresses":         {func(inv, _ map[string]any) { delete(node(inv), "addresses") }, "nodes.worker-a: addresses and ipLocalReservedPorts are required"},
		"bad address":          {func(inv, _ map[string]any) { node(inv)["addresses"] = []any{"10.77.0.256"} }, "nodes.worker-a.addresses[0]"},
		"reversed range":       {func(inv, _ map[string]any) { node(inv)["ipLocalPortRange"] = map[string]any{"first": 2, "last": 1} }, "first 2 is above last 1"},
		"no node port range":   {func(inv, _ map[string]any) { delete(inv, "serviceNodePortRange") }, "serviceNodePortRange: missing"},
		"no retiredStatus":     {func(inv, _ map[string]any) { delete(inv, "retiredStatus") }, "retiredStatus are required"},
		"status of no block":   {func(inv, _ map[string]any) { inv["retiredStatus"] = map[string]any{"ep-0": true} }, "retiredStatus.ep-0: no retired block"},
		"status of a live one": {func(inv, _ map[string]any) { inv["retiredStatus"] = map[string]any{labA1: true} }, "retiredStatus." + labA1 + ": no retired block"},
		"same block twice": {func(inv, b0 map[string]any) {
			b0["retired"] = true
			inv["blocks"] = append(inv["blocks"].([]any), b0)
		}, "blocks[8]: the same block as an earlier one, " + labA1},
		"null clean": {func(inv, b0 map[string]any) {
			b0["retired"], inv["retiredStatus"] = true, map[string]any{labA1: nil}
		}, "retiredStatus." + labA1 + ": missing"},
	} {
		_, err := baseLab(t, tc.edit)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want an error with %q", name, err, tc.want)
		}
	}
}

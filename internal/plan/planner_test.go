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
	"crypto/sha256"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

func planLab(t *testing.T, edit func(inv, b0 map[string]any)) (*Output, error) {
	t.Helper()
	inv, err := Load(labFile(t, edit))
	if err != nil {
		t.Fatal(err)
	}
	return Plan(inv)
}

func TestPlanBaseLab(t *testing.T) {
	out, err := planLab(t, func(_, _ map[string]any) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Records) != 2 {
		t.Fatalf("got %d records, want 2", len(out.Records))
	}
	r := out.Records[0]
	if r.Name != "lab.10.77.0.11" || r.NodeName != "worker-a" || r.IPFamily != "IPv4" || len(r.Blocks) != 4 {
		t.Errorf("first record %s on %s, %s, %d blocks; want lab.10.77.0.11 on worker-a, IPv4, 4 blocks", r.Name, r.NodeName, r.IPFamily, len(r.Blocks))
	}
	want := v1alpha1.BlockEntry{Name: labA1, AdvertisedIP: "10.77.0.11", MediaFirst: 20000, MediaLast: 20255,
		GateIngress:  v1alpha1.ListenerSpec{Transport: "UDP", BindIP: "10.77.0.11", Port: 25001},
		RelayBackend: v1alpha1.ListenerSpec{Transport: "TCP", BindIP: "127.0.0.1", Port: 26001}, KamailioSetID: 1, Authority: "dra"}
	if r.Blocks[0] != want {
		t.Errorf("first block:\n%+v\nwant\n%+v", r.Blocks[0], want)
	}
	// IN-LAB-A-2 comes before the B01 blocks, as in the inventory.
	if r.Blocks[1].MediaFirst != 20256 || r.Blocks[2].MediaFirst != 21000 {
		t.Errorf("second and third block start at %d and %d, want 20256 and 21000", r.Blocks[1].MediaFirst, r.Blocks[2].MediaFirst)
	}
}

func TestPlanCollisions(t *testing.T) {
	block := func(inv map[string]any, i int) map[string]any { return inv["blocks"].([]any)[i].(map[string]any) }
	node := func(inv map[string]any) map[string]any {
		return inv["nodes"].(map[string]any)["worker-a"].(map[string]any)
	}
	clean := func(ok bool) func(inv, b0 map[string]any) {
		return func(inv, b0 map[string]any) {
			b0["retired"], inv["retiredStatus"] = true, map[string]any{labA1: ok}
			block(inv, 1)["mediaFirst"], block(inv, 1)["mediaLast"] = 20000, 20255
		}
	}
	for name, tc := range map[string]struct {
		edit func(inv, b0 map[string]any)
		want string // "" when the plan is accepted
	}{
		"overlap of two ports": {func(inv, _ map[string]any) { block(inv, 1)["mediaFirst"], block(inv, 1)["mediaLast"] = 20254, 20509 }, "bindTuple: media: "},
		"adjacent":             {func(inv, _ map[string]any) { block(inv, 1)["mediaFirst"] = 20256 }, ""},
		"reuse of clean media": {clean(true), ""},
		"reuse of unclean":     {clean(false), "retiredUnclean: media: "},
		"reuse before status": {func(inv, b0 map[string]any) {
			clean(true)(inv, b0)
			inv["retiredStatus"] = map[string]any{}
		}, "retiredUnclean: media: "},
		"unclean, later in the file": {func(inv, _ map[string]any) {
			b1 := block(inv, 1)
			b1["retired"], b1["mediaFirst"], b1["mediaLast"] = true, 20000, 20255
		}, "retiredUnclean: media: " + labA1},
		"retired gate":      {func(inv, b0 map[string]any) { b0["retired"], block(inv, 1)["gateIngress"] = true, b0["gateIngress"] }, "gateReuse: gateIngress: "},
		"set id":            {func(inv, _ map[string]any) { block(inv, 1)["kamailioSetID"] = 1 }, "setIDReuse: kamailioSetID: "},
		"NodePort":          {func(_, b0 map[string]any) { b0["mediaFirst"], b0["mediaLast"] = 30000, 30255 }, "with service-node-port-range 30000-32767"},
		"unprivileged":      {func(inv, _ map[string]any) { node(inv)["ipUnprivilegedPortStart"] = 20002 }, "ip_unprivileged_port_start 20002"},
		"port of /readyz":   {func(_, b0 map[string]any) { b0["relayBackend"].(map[string]any)["port"] = endpoint.NodeReadyzPort }, "with dra-voip-node /readyz"},
		"no such address":   {func(inv, _ map[string]any) { node(inv)["addresses"] = []any{"10.77.0.31"} }, "localIPAbsent: localIP: " + labA1},
		"metrics ephemeral": {func(inv, _ map[string]any) { node(inv)["metrics"].([]any)[0].(map[string]any)["port"] = 40000 }, "hostRange: worker-a with metrics TCP 10.78.0.11:40000 in ip_local_port_range"},
		"readyz in reserved": {func(inv, _ map[string]any) {
			node(inv)["ipLocalReservedPorts"] = []any{map[string]any{"first": 9440, "last": 9440}}
		}, "hostRange: worker-a with dra-voip-node /readyz"},
		"a node's second record": {func(inv, _ map[string]any) {
			b := block(inv, 1)
			b["localIP"], b["advertisedIP"] = "10.77.0.31", "10.77.0.31"
			b["gateIngress"].(map[string]any)["bindIP"] = "10.77.0.31"
		}, "node worker-a owns 2 records; one is supported: lab.10.77.0.11, lab.10.77.0.31"},
		"another node's second record": {func(inv, _ map[string]any) {
			b := block(inv, 2)
			b["localIP"], b["advertisedIP"] = "10.77.0.32", "10.77.0.32"
			b["gateIngress"].(map[string]any)["bindIP"] = "10.77.0.32"
		}, "node worker-b owns 2 records; one is supported: lab.10.77.0.32, lab.10.77.0.12"},
	} {
		out, err := planLab(t, tc.edit)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: got %v, want an error with %q", name, err, tc.want)
		case tc.want != "" && out != nil:
			t.Errorf("%s: an output with the error", name)
		}
	}
}

func TestLoadOutput(t *testing.T) {
	out, err := planLab(t, func(_, _ map[string]any) {})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "plan.json")
	if err := WriteOutput(p, out); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, sum, err := LoadOutput(p); err != nil || !reflect.DeepEqual(got, out) || sum != sha256.Sum256(b) {
		t.Errorf("LoadOutput of WriteOutput's file: %v, sha256 %x; want the output back with sha256 %x", err, sum, sha256.Sum256(b))
	}
	for name, data := range map[string]string{
		"an inventory":  head + "}",
		"other kind":    `{"apiVersion": "plan.dra.voip/v1alpha1", "kind": "Inventory", "records": []}`,
		"unknown field": `{"apiVersion": "plan.dra.voip/v1alpha1", "kind": "Plan", "records": [], "nodes": {}}`,
	} {
		if _, _, err := LoadOutput(writeFile(t, data)); err == nil {
			t.Errorf("%s: nil error, want one", name)
		}
	}
}

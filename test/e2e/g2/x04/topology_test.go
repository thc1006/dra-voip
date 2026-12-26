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

package x04

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// slice returns a ResourceSlice of driver on node with a block at ip
// for each of ports, its number of media ports.
func slice(driver, node, ip string, ports ...int) string {
	var d []string
	for i, n := range ports {
		d = append(d, fmt.Sprintf(`{"name": "b-%d", "attributes": {"localIP": {"string": %q}, "mediaFirst": {"int": 20000}, "mediaLast": {"int": %d}}}`,
			i+1, ip, 20000+n-1))
	}
	return fmt.Sprintf(`{"spec": {"driver": %q, "nodeName": %q, "pool": {"name": "p"}, "devices": [%s]}}`, driver, node, strings.Join(d, ", "))
}

// twoBlocks is the slices of X04's topology.
var twoBlocks = `{"items": [` + slice("dra.voip", "worker-a", "10.77.0.11", 4, 4) + `, ` + slice("other.example", "worker-b", "10.77.0.12", 8) + `]}`

func TestTopology(t *testing.T) {
	for _, tc := range []struct{ name, slices, want string }{
		{"X04's topology", twoBlocks, "holds"},
		{"a third block", `{"items": [` + slice("dra.voip", "worker-a", "10.77.0.11", 4, 4) + `, ` + slice("dra.voip", "worker-b", "10.77.0.12", 4) + `]}`,
			"the cluster has 3 blocks of dra.voip, not 2"},
		{"a block on worker-b", `{"items": [` + slice("dra.voip", "worker-a", "10.77.0.11", 4) + `, ` + slice("dra.voip", "worker-b", "10.77.0.11", 4) + `]}`,
			`block b-1 is on "worker-b" at "10.77.0.11" with 4 media ports, not on worker-a at 10.77.0.11 with 4`},
		{"one block", `{"items": [` + slice("dra.voip", "worker-a", "10.77.0.11", 4) + `]}`, "the cluster has 1 blocks of dra.voip, not 2"},
		{"another address", `{"items": [` + slice("dra.voip", "worker-a", "10.77.0.12", 4, 4) + `]}`,
			`block b-2 is on "worker-a" at "10.77.0.12" with 4 media ports`},
		{"8 ports", `{"items": [` + slice("dra.voip", "worker-a", "10.77.0.11", 4, 8) + `]}`, `block b-2 is on "worker-a" at "10.77.0.11" with 8 media ports`},
		{"no node", `{"items": [` + strings.Replace(slice("dra.voip", "", "10.77.0.11", 4, 4), `"nodeName": "", `, "", 1) + `]}`, `block b-1 is on "" at`},
		{"not JSON", "{", "slices.json: unexpected end"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "slices.json"), []byte(tc.slices), 0o644); err != nil {
				t.Fatal(err)
			}
			o := Topology(dir)
			got := fmt.Sprint(o.Reasons)
			if tc.want == "holds" && o.Result != "holds" || tc.want != "holds" && (o.Result != "void" || !strings.Contains(got, tc.want)) {
				t.Errorf("Topology() = %s %q; want %s", o.Result, got, tc.want)
			}
		})
	}
}

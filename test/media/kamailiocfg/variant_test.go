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

package kamailiocfg_test

import (
	"bytes"
	"maps"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestVariantSets(t *testing.T) {
	g := topology.G0a()
	if got := (kamailiocfg.Variant{}).Topology(g); !maps.Equal(got.Sets, g.Sets) {
		t.Errorf("M01's sets = %v, want the topology's %v", got.Sets, g.Sets)
	}
	same := kamailiocfg.Variant{SameRelay: true}.Topology(g)
	if want := map[string]int{"ua-a": 1, "ua-b": 1, "ua-c": 1, "ua-d": 1}; !maps.Equal(same.Sets, want) {
		t.Errorf("same-relay sets = %v, want %v", same.Sets, want)
	}
	if !maps.Equal(g.Sets, topology.G0a().Sets) {
		t.Errorf("the variant changed the topology it was given: %v", g.Sets)
	}
	var b bytes.Buffer
	if err := kamailiocfg.WriteSets(&b, same); err != nil {
		t.Fatal(err)
	}
	if want := `if ($fU == "ua-d") { $var(set) = 1; }`; !strings.Contains(b.String(), want) {
		t.Errorf("g0-sets.cfg has no %s:\n%s", want, b.String())
	}
}

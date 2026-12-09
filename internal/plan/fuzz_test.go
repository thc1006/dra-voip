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
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// FuzzPlan feeds any bytes to the inventory decoder and the planner.
// Every block they plan must parse back, by its record, with its name.
func FuzzPlan(f *testing.F) {
	lab, err := os.ReadFile("testdata/base-lab.json")
	if err != nil {
		f.Fatal(err)
	}
	f.Add(lab)
	for _, s := range rejected {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		inv, err := decode(b)
		if err != nil {
			return
		}
		out, err := Plan(inv)
		if err != nil {
			return
		}
		for _, r := range out.Records {
			s := v1alpha1.EndpointOwnershipSpec{Realm: r.Realm, LocalIP: r.LocalIP}
			for _, e := range r.Blocks {
				if _, err := endpoint.ParseBlockEntry(s, e); err != nil {
					t.Errorf("record %s block %s: %v", r.Name, e.Name, err)
				}
			}
		}
	})
}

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
	"slices"
	"testing"
)

// The states a block took after the Cleaning of A's epoch leave out those of
// an earlier turn.
func TestLeftCleaning(t *testing.T) {
	goes := func(from, to string) ev {
		return ev{"p1", 0, "block-state", map[string]string{"block": "b-1", "from": from, "to": to}}
	}
	window := ev{"p1", 0, "quiet-window", map[string]string{"block": "b-1", "epoch": epochA}}
	type row struct {
		name string
		evs  []ev
		want []string
	}
	rows := []row{
		{"quarantined in use, then cleaned", []ev{goes("Serving", "Quarantined"), goes("Quarantined", "Cleaning"), window, goes("Cleaning", "Quarantined")}, []string{"Quarantined"}},
		{"cleaned twice", []ev{goes("Draining", "Cleaning"), goes("Cleaning", "Cooling"), goes("Cooling", "Cleaning"), window, goes("Cleaning", "Quarantined")},
			[]string{"Cooling", "Cleaning", "Quarantined"}},
	}
	// The Cleaning of the epoch itself is missing from these.
	for _, s := range []string{"Prepared", "Starting", "Serving", "Draining"} {
		rows = append(rows, row{"an earlier Cleaning, then " + s, []ev{goes("Draining", "Cleaning"), goes("Cleaning", "Cooling"), goes("", s), window, goes("Cleaning", "Quarantined")}, []string{"Quarantined"}})
	}
	for _, tc := range rows {
		if got, _ := leftCleaning(record(tc.evs...), "b-1", epochA); !slices.Equal(got, tc.want) {
			t.Errorf("%s: leftCleaning() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

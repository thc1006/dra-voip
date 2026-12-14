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

package g1

import "testing"

// allStarting reports whether there are relays relays and blocks blocks, each
// block Starting.
func allStarting(relayUIDs, states map[string]string, relays, blocks int) bool {
	if len(relayUIDs) != relays || len(states) != blocks {
		return false
	}
	for _, state := range states {
		if state != "Starting" {
			return false
		}
	}
	return true
}

func TestAllStarting(t *testing.T) {
	two := map[string]string{"relay-1": "u1", "relay-2": "u2"}
	for _, tc := range []struct {
		name           string
		relays, blocks map[string]string
		want           bool
	}{
		{"all Starting", two, map[string]string{"w1/a": "Starting", "w2/b": "Starting"}, true},
		{"one Prepared", two, map[string]string{"w1/a": "Starting", "w2/b": "Prepared"}, false},
		{"one without a state", two, map[string]string{"w1/a": "Starting", "w2/b": ""}, false},
		{"no block", two, map[string]string{}, false},
		{"one block short", two, map[string]string{"w1/a": "Starting"}, false},
		{"one relay short", map[string]string{"relay-1": "u1"}, map[string]string{"w1/a": "Starting", "w2/b": "Starting"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := allStarting(tc.relays, tc.blocks, 2, 2); got != tc.want {
				t.Errorf("allStarting(%v, %v, 2, 2) = %t, want %t", tc.relays, tc.blocks, got, tc.want)
			}
		})
	}
}

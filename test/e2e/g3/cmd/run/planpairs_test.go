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
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Each order comes equally often, in the first half too, and is the one that
// the seed beside it draws.
func TestPlanPairs(t *testing.T) {
	for id, names := range map[string][]string{"B01": {"dra", "baseline"}, "B02": {"dra", "kubevoip-widen", "kubevoip-replicas"}} {
		var out strings.Builder
		if code := run(t.Context(), []string{"plan-pairs", "-series=5", "-seed=7", id}, &out, t.Output()); code != 0 {
			t.Fatalf("plan-pairs %s exits %d, want 0", id, code)
		}
		lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
		if len(lines) != 12 {
			t.Fatalf("plan-pairs %s prints %d attempts, want 12:\n%s", id, len(lines), out.String())
		}
		orders := map[string]int{}
		last := uint64(6)
		for i, line := range lines {
			flags, order, _ := strings.Cut(line, ": ")
			var series, attempt int
			var seed uint64
			if _, err := fmt.Sscanf(flags, "-purpose=formal -series=%d -attempt=%d -seed=%d "+id, &series, &attempt, &seed); err != nil {
				t.Fatalf("%q: %v", line, err)
			}
			if series != 5+i/3 || attempt != 1+i%3 || seed <= last {
				t.Errorf("line %d is %q, want series %d, attempt %d and a seed over %d", i+1, line, 5+i/3, 1+i%3, last)
			}
			if got := strings.Fields(order); !slices.Equal(got, g1.Order(names, seed)) {
				t.Errorf("%q: seed %d draws %q", line, seed, g1.Order(names, seed))
			}
			last = seed
			orders[order]++
			if want := map[string]int{"B01": 2, "B02": 6}[id]; i == 5 && len(orders) != want || i == 11 && orders[order] != 12/want {
				t.Errorf("%s: after %d attempts the orders are %v, want %d equally often", id, i+1, orders, want)
			}
		}
	}
}

// The runner takes seed 0 as none.
func TestPlanPairsWithoutSeed0(t *testing.T) {
	var out strings.Builder
	run(t.Context(), []string{"plan-pairs", fmt.Sprintf("-seed=%d", uint64(math.MaxUint64)-1), "B01"}, &out, t.Output())
	if strings.Count(out.String(), "\n") != 12 || strings.Contains(out.String(), "-seed=0 ") {
		t.Errorf("plan-pairs prints %s, want 12 attempts and none with seed 0", out.String())
	}
}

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

package runjson

import (
	"slices"
	"testing"
)

func strs[T ~string](s []T) []string {
	var out []string
	for _, v := range s {
		out = append(out, string(v))
	}
	return out
}

func TestG0ItemsExport(t *testing.T) {
	got := G0Items()
	if len(got) != len(g0Items) {
		t.Fatalf("%d items, want %d", len(got), len(g0Items))
	}
	for i, it := range g0Items {
		g := got[i]
		if g.Purpose != it.purpose || g.CaseID != it.caseID || !slices.Equal(g.Variants, it.variants) ||
			!slices.Equal(g.Checks, it.checks) ||
			!slices.Equal(strs(g.Declared), it.declared) ||
			!slices.Equal(strs(g.Envs), it.envs) {
			t.Errorf("item %d = %+v, want %+v", i, g, it)
		}
		// nil stays nil: no variant, no outcome, every environment.
		if (g.Variants == nil) != (it.variants == nil) || (g.Declared == nil) != (it.declared == nil) ||
			(g.Checks == nil) != (it.checks == nil) || (g.Envs == nil) != (it.envs == nil) {
			t.Errorf("item %d: nil lists differ: %+v, %+v", i, g, it)
		}
	}
	// A caller's change does not reach the list Validate uses.
	for _, g := range got {
		for i := range g.Variants {
			g.Variants[i] = "changed"
		}
		for i := range g.Checks {
			g.Checks[i] = "changed"
		}
	}
	for _, it := range g0Items {
		if slices.Contains(it.variants, "changed") || slices.Contains(it.checks, "changed") {
			t.Fatalf("G0Items shares %+v with g0Items", it)
		}
	}
}

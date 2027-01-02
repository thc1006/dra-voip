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
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"testing"
)

func TestPlan(t *testing.T) {
	var out, again bytes.Buffer
	if err := errors.Join(run([]string{"plan", "9048"}, &out), run([]string{"plan", "9048"}, &again)); err != nil {
		t.Fatal(err)
	}
	if out.String() != again.String() {
		t.Error("seed 9048 gave two plans")
	}
	var runs []planned
	if err := json.Unmarshal(out.Bytes(), &runs); err != nil {
		t.Fatal(err)
	}
	if slices.Equal(runs, plan(9049)) {
		t.Error("seeds 9048 and 9049 gave the same plan")
	}
	got := map[string]int{}
	for p := range slices.Chunk(runs, 2) {
		if p[0].Run[:3] != p[1].Run[:3] || p[0].Restart != p[1].Restart {
			t.Fatalf("%v and %v are not a pair", p[0], p[1])
		}
		kind := p[0].Run[3:] + p[1].Run[3:]
		if p[0].Restart {
			kind += " restart"
		}
		got[kind]++
	}
	if want := map[string]int{"AB": 14, "BA": 14, "AB restart": 7, "BA restart": 7}; !maps.Equal(got, want) {
		t.Errorf("pairs %v, want %v", got, want)
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{{}, {"plan"}, {"plan", "x"}, {"plan", "1", "2"}, {"read"}, {"x", "1"}} {
		if err := run(args, io.Discard); !errors.Is(err, errUsage) {
			t.Errorf("run(%q) = %v, want the usage", args, err)
		}
	}
}

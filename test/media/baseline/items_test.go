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

package baseline

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

var g0Envs = []runjson.Environment{"g0a-podman", "g0a-docker", "g0b"}

// rows expands items into one line per environment, case and variant.
func rows(env runjson.Environment, items []runjson.G0Item) []string {
	var out []string
	for _, it := range items {
		if it.Purpose != "baseline" || it.Envs != nil && !slices.Contains(it.Envs, env) {
			continue
		}
		variants := it.Variants
		if variants == nil {
			variants = []string{""}
		}
		for _, v := range variants {
			out = append(out, fmt.Sprintf("%s %s %s %v", it.CaseID, v, it.Declared, it.Checks))
		}
	}
	return out
}

// diffItems lists the rows of items and of runjson that differ.
func diffItems(items []Item, ref []runjson.G0Item) []string {
	var diff []string
	for _, env := range g0Envs {
		var got []string
		for _, it := range items {
			if it.Envs == nil || slices.Contains(it.Envs, env) {
				got = append(got, fmt.Sprintf("%s %s [%s] %v", it.CaseID, it.Variant, it.Declared, it.Checks))
			}
		}
		want := rows(env, ref)
		for _, g := range got {
			if !slices.Contains(want, g) {
				diff = append(diff, fmt.Sprintf("%s: table has %q", env, g))
			}
		}
		for _, w := range want {
			if !slices.Contains(got, w) {
				diff = append(diff, fmt.Sprintf("%s: runjson has %q", env, w))
			}
		}
		if len(got) != len(want) {
			diff = append(diff, fmt.Sprintf("%s: %d rows, runjson %d", env, len(got), len(want)))
		}
	}
	return diff
}

func TestItemsMatchRunjson(t *testing.T) {
	if d := diffItems(slices.Concat(table, natTable, forkTable, timerTable), runjson.G0Items()); d != nil {
		t.Errorf("the table and runjson differ:\n%s", strings.Join(d, "\n"))
	}
	// The comparison sees a row that differs.
	bad := slices.Clone(table)
	bad[3].Checks = []judge.Kind{judge.SDP}
	if diffItems(bad, runjson.G0Items()) == nil {
		t.Error("a row with other checks went unnoticed")
	}
	if diffItems(append(slices.Clone(table), table[0]), runjson.G0Items()) == nil {
		t.Error("a row twice went unnoticed")
	}
}

func TestFind(t *testing.T) {
	for _, tc := range []struct {
		env             runjson.Environment
		caseID, variant string
		ok              bool
		declared        runjson.Declared
	}{
		{"g0a-podman", "N01", "preserve", true, "pass"},
		{"g0a-podman", "N02", "rewrite", true, "pass"},
		{"g0a-docker", "N01", "preserve", false, ""},
		{"g0b", "N01", "preserve", true, "pass"},
		{"g0b", "N02", "rewrite", true, "pass"},
		{"g0b", "N02", "return-dropped", true, "negative"},
		{"g0a-podman", "N02", "return-dropped", false, ""},
		{"g0b", "M04", "main", true, "pass"},
		{"g0b", "M04", "worker-b", true, "pass"},
		{"g0b", "M04", "load", true, "pass"},
		{"g0a-podman", "M04", "main", false, ""},
		{"g0b", "M10", "planned", true, "pass"},
		{"g0b", "M10", "sigterm", true, "pass"},
		{"g0b", "M11", "", true, "pass"},
		{"g0b", "M16", "", true, "pass"},
		{"g0b", "M17", "replaced", true, "pass"},
		{"g0b", "NG05", "", true, "pass"},
		{"g0b", "NG11", "delete-delay", true, "pass"},
		{"g0b", "NG11", "tombstone", true, "pass"},
		{"g0b", "NG11", "early", false, ""},
		{"g0b", "F05", "replay", true, "pass"},
		{"g0b", "M01-DTLS", "", true, "pass"},
		{"g0a-podman", "M01-DTLS", "", false, ""},
		{"g0b", "M19", "dtls", true, "pass"},
		{"g0b", "M19", "refuse", false, ""},
		{"g0b", "NG15", "dtls", true, "pass"},
		{"g0b", "NG15", "untracked", false, ""},
		{"g0b", "F05", "wrong-key", true, "pass"},
		{"g0a-podman", "N01", "rewrite", false, ""},
		{"g0a-docker", "M20", "port-block", true, "negative"},
		{"g0b", "T9", "", false, ""},
		{"g0b", "X01", "first", true, "pass"},
		{"g0b", "X01", "second", true, "pass"},
		{"g0a-podman", "X01", "second", false, ""},
		{"g0b", "X01", "", false, ""},
		{"g0b", "M15-P2", "update", true, "pass"},
		{"g0a-podman", "M15-P2", "update", false, ""},
	} {
		it, ok := Find(tc.env, tc.caseID, tc.variant)
		if ok != tc.ok || it.Declared != tc.declared || ok && (it.CaseID != tc.caseID || it.Variant != tc.variant) {
			t.Errorf("Find(%s, %s, %q) = %+v, %t; want declared %q, %t", tc.env, tc.caseID, tc.variant, it, ok, tc.declared, tc.ok)
		}
	}
	// The G0 baseline does not run them.
	for _, env := range g0Envs {
		if slices.ContainsFunc(Items(env), func(it Item) bool {
			return slices.Contains([]string{"N01", "N02", "X01", "M15-P2", "M04", "M10", "M11", "M16", "M17", "NG05", "NG11", "F05"}, it.CaseID)
		}) {
			t.Errorf("Items(%s) has an item of G2 or G4", env)
		}
	}
}

func TestItemsCount(t *testing.T) {
	// Three runs each: 84 in either G0a environment, 78 in G0b.
	for env, want := range map[runjson.Environment]int{"g0a-podman": 28, "g0a-docker": 28, "g0b": 26} {
		if got := len(Items(env)); got != want {
			t.Errorf("%s: %d items, want %d", env, got, want)
		}
	}
}

func TestDeclaredReasonKeys(t *testing.T) {
	want := map[string][]judge.Key{
		"T3 no-stop":              {"observation-requirement/injection-event"},
		"T3 late-stop":            {"observation-requirement/negative-window-cells"},
		"T4 ":                     {"observation-requirement/negative-window-cells"},
		"T5 port-block":           {"observation-requirement/pre-injection-cells", "observation-requirement/nft-counter"},
		"T5 stop-relay":           {"observation-requirement/pre-injection-cells"},
		"T6 kill":                 {"derivation/wav-structure"},
		"T6 no-auto-rec":          {"observation-requirement/w0-log"},
		"T6 wrong-ip-no-auto-rec": {"observation-requirement/w0-log"},
		"T8 1.5s":                 {"sample-tolerance/recording-length"},
		"T8 400ms":                {"sample-tolerance/anchor-gap"},
	}
	got := map[string][]judge.Key{}
	for _, it := range table {
		name := it.CaseID + " " + it.Variant
		voidish := it.Declared == "void" || it.Declared == "injection-invalid"
		if voidish != (len(it.DeclaredReasons) > 0) {
			t.Errorf("%s: declared %s with reasons %q", name, it.Declared, it.DeclaredReasons)
		}
		if voidish != it.Rerun.EnvOnly {
			t.Errorf("%s: declared %s, EnvOnly %t", name, it.Declared, it.Rerun.EnvOnly)
		}
		pauses := 0
		if name == "T8 400ms" {
			pauses = 3
		}
		if it.Rerun.Pauses != pauses {
			t.Errorf("%s: Pauses %d, want %d", name, it.Rerun.Pauses, pauses)
		}
		for _, k := range it.DeclaredReasons {
			if !slices.Contains(judge.Keys(), k) {
				t.Errorf("%s: %s is no reason key the analyzer writes", name, k)
			}
		}
		if len(it.DeclaredReasons) > 0 {
			got[name] = it.DeclaredReasons
		}
	}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("declared reasons = %q, want %q", got, want)
	}
}

func TestPremises(t *testing.T) {
	want := map[string][]Premise{
		"T3 no-stop":              {PremiseCapture, PremisePidwatchRunning},
		"T3 late-stop":            {PremiseCapture, PremisePidwatchExit},
		"T4 ":                     {PremiseCapture, PremisePidwatchExit},
		"T5 port-block":           {PremiseCapture, PremiseBothLoads, PremisePreBlockCounter},
		"T5 stop-relay":           {PremiseCapture, PremisePreBlockLoad, PremisePreBlockCounter, PremisePidwatchExit},
		"T6 kill":                 {PremiseCapture, PremiseWrapperKill},
		"T6 no-auto-rec":          {PremiseCapture, PremiseNoFrames},
		"T6 wrong-ip-no-auto-rec": {PremiseCaptureByMarkers, PremiseNoFrames},
		"T8 1.5s":                 {PremiseCapture, PremiseStopAndCont},
		"T8 400ms":                {PremiseCapture, PremiseStopAndCont, PremisePauseInCheck},
	}
	got := map[string][]Premise{}
	for _, it := range table {
		if it.Premises != nil {
			got[it.CaseID+" "+it.Variant] = it.Premises
		}
	}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("premises = %q, want %q", got, want)
	}
}

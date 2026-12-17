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
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestUsage(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		nil,
		{"-env=kind", "-evidence=" + dir},
		{"-env=kind", "D03"},
		{"-env=lab", "-evidence=" + dir, "D03"},
		{"-env=kind", "-evidence=" + dir, "D99"},
		{"-env=kind", "-evidence=" + dir, "-purpose=demo", "D03"},
		{"-env=kind", "-evidence=" + dir, "-purpose=formal", "D03", "prepare"},
	} {
		if got := run(t.Context(), args, io.Discard, io.Discard); got != 2 {
			t.Errorf("run(%q) = %d, want 2", args, got)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("usage errors left %d entries in the evidence directory, want none", len(entries))
	}
}

// Each case has a judge, an executable driver and variants of their own.
func TestCases(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "..")
	for _, c := range cases {
		if g3.Judges[c.ID] == nil {
			t.Errorf("%s has no judge", c.ID)
		}
		if fi, err := os.Stat(filepath.Join(root, c.Driver)); err != nil || fi.Mode()&0o100 == 0 {
			t.Errorf("%s's driver %s is not an executable file: %v", c.ID, c.Driver, err)
		}
		var names []string
		for _, v := range c.Variants {
			names = append(names, v.Name)
		}
		// D12 judges the abort of its bound relay; D03 keeps relay-1 bound on purpose.
		if c.HoldsRelay != (c.ID == "D03") {
			t.Errorf("%s holds a relay: %v, want %v", c.ID, c.HoldsRelay, c.ID == "D03")
		}
		if len(names) == 0 || len(slices.Compact(slices.Sorted(slices.Values(names)))) != len(names) {
			t.Errorf("%s has variants %q, want at least one, none twice", c.ID, names)
		}
	}
}

func TestNewAttempt(t *testing.T) {
	c := g3.Case{ID: "X03", Variants: []g3.Variant{{Name: "sigterm"}, {Name: "sigkill"}}}
	a, err := newAttempt(c, nil, 2, 3, "formal", "kind")
	if err != nil || !slices.Equal(a.Variants, []string{"sigterm", "sigkill"}) || a.Role != "formal" || a.Series != 2 || a.Attempt != 3 {
		t.Errorf("newAttempt(formal) = %+v, %v, want both variants, role formal, series 2, attempt 3", a, err)
	}
	if a, err := newAttempt(c, []string{"sigkill"}, 1, 1, "check", "kind"); err != nil || !slices.Equal(a.Variants, []string{"sigkill"}) || a.Role != "" {
		t.Errorf("newAttempt(check sigkill) = %+v, %v, want sigkill alone, no role", a, err)
	}
	if _, err := newAttempt(c, []string{"sigkill"}, 1, 1, "formal", "kind"); err == nil {
		t.Error("newAttempt(formal sigkill) = nil error, want a formal attempt of one variant refused")
	}
}

func TestStatus(t *testing.T) {
	for _, tc := range []struct {
		verdict string
		err     error
		want    int
	}{{"PASS", nil, 0}, {"FAIL", nil, 1}, {"INVALID", nil, 1}, {"PASS", errors.New("x"), 1}} {
		if got := status(g1.Summary{Verdict: runjson.VerdictValue(tc.verdict)}, tc.err); got != tc.want {
			t.Errorf("status(%s, %v) = %d, want %d", tc.verdict, tc.err, got, tc.want)
		}
	}
}

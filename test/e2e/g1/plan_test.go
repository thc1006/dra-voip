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

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestWritePlan(t *testing.T) {
	dir := t.TempDir()
	variants := []string{"a", "b", "c", "d", "e"}
	a, s, err := WritePlan(dir, Attempt{CaseID: "D03", Series: 2, Attempt: 3, Variants: variants}, 7)
	if err != nil {
		t.Fatal(err)
	}
	// The order seed 7 drew before the plan moved out of TestG1.
	if want := []string{"c", "e", "d", "a", "b"}; !slices.Equal(a.Variants, want) {
		t.Errorf("variants = %q, want %q", a.Variants, want)
	}
	if !slices.Equal(variants, []string{"a", "b", "c", "d", "e"}) {
		t.Errorf("WritePlan reordered its argument to %q", variants)
	}
	if s.Value != 7 || !slices.Equal(s.Controls, []runjson.SeedControl{"test-order"}) {
		t.Errorf("seed = %+v, want 7 controlling the test order", s)
	}
	b, err := os.ReadFile(filepath.Join(dir, "plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(a.PlanSHA256), fmt.Sprintf("%x", sha256.Sum256(b)); got != want {
		t.Errorf("plan hash = %s, want the file's %s", got, want)
	}
	var got struct {
		CaseID          string
		Series, Attempt int
		Seed            runjson.Seed
		Variants        []string
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.CaseID != "D03" || got.Series != 2 || got.Attempt != 3 || got.Seed.Value != 7 || !slices.Equal(got.Variants, a.Variants) {
		t.Errorf("plan.json = %+v, want D03 series 2 attempt 3 seed 7 variants %q", got, a.Variants)
	}
	if _, _, err := WritePlan(dir, Attempt{CaseID: "D03", Series: 2, Attempt: 3, Variants: variants}, 7); !errors.Is(err, fs.ErrExist) {
		t.Errorf("second WritePlan = %v, want %v", err, fs.ErrExist)
	}
}

func TestAttemptStart(t *testing.T) {
	a := Attempt{CaseID: "D12", Series: 1, Attempt: 2, PlanSHA256: "ab", Role: "formal", Purpose: "formal", Environment: "kind"}
	s := runjson.Seed{Value: 9}
	r := a.Start("revoked", s, "c0ffee")
	want := runjson.Run{SchemaVersion: runSchema, CaseID: "D12", Variant: "revoked", Attempt: 2, Series: 1, PlanSHA256: "ab",
		Role: "formal", Purpose: "formal", Environment: "kind", Seed: &s, RunID: r.RunID, Start: r.Start}
	want.Commits.Test, want.Commits.Analyzer = "c0ffee", "c0ffee"
	got, _ := json.Marshal(r.Run)
	wantJSON, _ := json.Marshal(want)
	if string(got) != string(wantJSON) {
		t.Errorf("Start() = %s, want %s", got, wantJSON)
	}
	if r.RunID == "" || r.Start.IsZero() {
		t.Errorf("Start() has run ID %q and start %v, want both set", r.RunID, r.Start)
	}
}

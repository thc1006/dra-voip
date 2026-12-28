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
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUsage(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{{nil, "usage"}, {[]string{"D14"}, "usage"}, {[]string{"D11-G1", t.TempDir()}, `no judge for case "D11-G1"`}} {
		var stderr strings.Builder
		if got := run(tt.args, io.Discard, &stderr); got != 2 || !strings.Contains(stderr.String(), tt.want) {
			t.Errorf("run(%q) = %d with %q, want 2 with %q", tt.args, got, stderr.String(), tt.want)
		}
	}
}

func TestMissingEvidence(t *testing.T) {
	dir := t.TempDir()
	if got := run([]string{"D14", dir}, io.Discard, io.Discard); got != 1 {
		t.Errorf("run() of an empty directory = %d, want 1", got)
	}
	b, err := os.ReadFile(filepath.Join(dir, "verdict.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct{ Verdict struct{ Value string } }
	if err := json.Unmarshal(b, &v); err != nil || v.Verdict.Value != "INVALID" {
		t.Errorf("verdict.json of an empty directory has %q (%v), want INVALID", v.Verdict.Value, err)
	}
}

func TestVerdictExists(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "verdict.json")
	if err := os.WriteFile(name, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		args []string
		want int
		kept bool
	}{
		{[]string{"D14", dir}, 2, true},
		{[]string{"-overwrite", "D14", dir}, 1, false},
	} {
		if got := run(tt.args, io.Discard, io.Discard); got != tt.want {
			t.Errorf("run(%q) = %d, want %d", tt.args, got, tt.want)
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if kept := string(b) == "old"; kept != tt.kept {
			t.Errorf("run(%q) kept the old verdict.json: %t, want %t", tt.args, kept, tt.kept)
		}
	}
}

// The case X03 runs X03's judge, whose first read is the variant file.
func TestX03(t *testing.T) {
	dir := t.TempDir()
	run([]string{"X03", dir}, io.Discard, io.Discard)
	b, err := os.ReadFile(filepath.Join(dir, "verdict.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "open variant: ") {
		t.Errorf("verdict.json of X03 on an empty directory does not name variant:\n%s", b)
	}
}

// CI uploads what the judge prints of an upgrade run and its verdict.json,
// but not when they have a path of the runner.
func TestUpgradeWithoutPaths(t *testing.T) {
	dir := t.TempDir()
	var stdout strings.Builder
	run([]string{"UPGRADE", dir}, &stdout, io.Discard)
	b, err := os.ReadFile(filepath.Join(dir, "verdict.json"))
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]string{"the output": stdout.String(), "verdict.json": string(b)} {
		if strings.Contains(s, dir) || !strings.Contains(s, "open marks.tsv: ") {
			t.Errorf("%s of an empty directory has %s or does not name marks.tsv:\n%s", name, dir, s)
		}
	}
}

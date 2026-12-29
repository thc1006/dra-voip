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
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	dir := t.TempDir()
	for f, s := range map[string]string{
		"plan.json":               `{"variants": ["baseline", "dra"]}`,
		"dra/run.json":            `{"purpose": "check", "verdict": {"value": "PASS"}}`,
		"baseline/run.json":       `{"purpose": "check", "verdict": {"value": "PASS"}}`,
		"dra/expansion.json":      `{"accepted": "2026-12-22T01:00:00Z"}`,
		"baseline/expansion.json": `{"accepted": "2026-12-22T01:00:00Z"}`,
	} {
		name := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		args []string
		want int
		out  string
	}{
		{nil, 2, ""},
		{[]string{dir}, 0, `"pairs": 1`},
		{[]string{"-formal", dir}, 1, `"pairs": 0`},
		{[]string{t.TempDir()}, 2, ""},
	} {
		var out bytes.Buffer
		if got := run(tc.args, &out, io.Discard); got != tc.want || !strings.Contains(out.String(), tc.out) {
			t.Errorf("run(%q) = %d and wrote %s, want %d and %s", tc.args, got, out.String(), tc.want, tc.out)
		}
	}
}

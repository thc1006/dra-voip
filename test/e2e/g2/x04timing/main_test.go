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

func TestPlan(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "study")
	var out bytes.Buffer
	args := []string{"-evidence=" + dir, "-stage=/stage", "-lab-state=/lab", "-runner=/g3run", "-series=7", "-seed=101"}
	if got := run(args, &out, os.Stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0", args, got)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 20 {
		t.Fatalf("run(%q) printed %d lines, want 20\n%s", args, len(lines), out.String())
	}
	const common = " -env=lab -stage=/stage -lab-state=/lab -evidence="
	for i, want := range map[int]string{
		0:  "X04_NETEM=1 /g3run" + common + dir + "/run-01 -purpose=check -preflight -series=7 -attempt=1 -seed=101 X04 main",
		19: "X04_NETEM=1 /g3run" + common + dir + "/run-20 -purpose=check -preflight -series=26 -attempt=1 -seed=120 X04 main",
	} {
		if lines[i] != want {
			t.Errorf("run %d is\n%s\nwant\n%s", i+1, lines[i], want)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the plan left %s: %v", dir, err)
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{{}, {"-evidence=e"}, {"-stage=s"}, {"-evidence=e", "-stage=s", "-series=0"}, {"-evidence=e", "-stage=s", "-seed=0"},
		{"-evidence=e", "-stage=s", "main"}, {"-evidence=e", "-stage=s", "-report=r"}, {"-report=r", "main"}} {
		if got := run(args, io.Discard, io.Discard); got != 2 {
			t.Errorf("run(%q) = %d, want 2", args, got)
		}
	}
}

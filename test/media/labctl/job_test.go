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

package labctl

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// superviseG0run writes a job of g0run lab m01 with script as g0run and
// supervises it in this process.
func superviseScript(t *testing.T, script string, maxSeconds int) (JobDone, string) {
	state := t.TempDir()
	g0run := filepath.Join(state, "g0run")
	if err := os.WriteFile(g0run, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	old := g0runPath
	g0runPath = func() (string, error) { return g0run, nil }
	t.Cleanup(func() { g0runPath = old })
	dir := jobDir(state, "j1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := JobRecord{Schema: 1, JobID: "j1", Argv: []string{"g0run", "lab", "m01"}, MaxSeconds: maxSeconds}
	if err := writeFile(filepath.Join(dir, "job.json"), mustJSON(rec)); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := supervise(state, "j1", &stderr)
	var d JobDone
	if err := readJSONFile(filepath.Join(dir, "done.json"), &d); err != nil || code != d.ExitCode {
		t.Fatalf("done.json %+v, %v; supervise %d, %s", d, err, code, stderr.String())
	}
	return d, state
}

func TestSuperviseG0run(t *testing.T) {
	// A g0run killed by a signal ends as in a shell, not as 255.
	for script, want := range map[string]int{"exit 7\n": 7, "kill -KILL $$\n": 137} {
		if d, _ := superviseScript(t, script, 60); d.ExitCode != want || d.Canceled || d.Ended.IsZero() {
			t.Errorf("g0run %q: done %+v, want exit code %d", script, d, want)
		}
	}
}

func TestSuperviseMaxSeconds(t *testing.T) {
	// The job's time runs out: g0run gets one SIGINT and ends its own way.
	start := time.Now()
	d, state := superviseScript(t, "trap 'echo int >> \"$0.ints\"; exit 130' INT\nwhile :; do sleep 0.05; done\n", 1)
	b, _ := os.ReadFile(filepath.Join(state, "g0run.ints"))
	if d.ExitCode != 130 || !d.Canceled || string(b) != "int\n" || time.Since(start) > 10*time.Second {
		t.Errorf("done %+v, SIGINTs %q", d, b)
	}
}

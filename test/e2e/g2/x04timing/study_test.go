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
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// fakeRunner returns a study in dir/study whose g3run logs its netem and
// arguments to dir/calls and runs the shell code step, in which $n is the
// run's number and $out its directory. It then leaves the run's files with
// commit as the one that the run tested.
func fakeRunner(t *testing.T, dir, commit, step string) config {
	t.Helper()
	made := filepath.Join(dir, "made")
	for n := 1; n <= runs; n++ {
		for name, b := range runFiles(made, n) {
			labfake.WriteFiles(t, map[string]string{name: strings.Replace(b, testStudy.Commit, commit, 1)})
		}
	}
	c := config{evidence: filepath.Join(dir, "study"), stage: filepath.Join(dir, "stage"), labState: filepath.Join(dir, "lab"),
		runner: filepath.Join(dir, "g3run"), series: testStudy.Series, seed: testStudy.Seed}
	labfake.WriteFiles(t, map[string]string{c.runner: `#!/bin/sh
echo "netem=$X04_NETEM cap=$X04_CAP $*" >>"` + dir + `/calls"
for a; do case $a in -evidence=*) out=${a#*=} ;; esac; done
n=${out##*-}
` + step + `
cp -r "` + made + `/run-$n/X04" "$out/"
`})
	t.Setenv("X04_CAP", "5")
	return c
}

// waitFor waits until the file name exists.
func waitFor(t *testing.T, name string) {
	t.Helper()
	tick, deadline := time.NewTicker(10*time.Millisecond), time.After(10*time.Second)
	defer tick.Stop()
	for {
		if _, err := os.Stat(name); err == nil {
			return
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("no %s after 10 s", name)
		}
	}
}

func TestLaunch(t *testing.T) {
	dir := t.TempDir()
	c := fakeRunner(t, dir, testStudy.Commit, `read -r _ _ _ _ group _ </proc/$$/stat
[ "$group" = $$ ] && echo leads its process group`)
	c.evidence = dir
	rec := c.launch(t.Context(), 3)
	if files, err := hashes(runDir(dir, 3)); rec.Error != "" || len(files) != 4 || !maps.Equal(rec.Files, files) {
		t.Errorf("launch() = %+v, want the hashes %v, %v", rec, files, err)
	}
	want := "netem=1 cap= " + strings.Join(c.args(3), " ") + "\n"
	if b, err := os.ReadFile(filepath.Join(dir, "calls")); string(b) != want {
		t.Errorf("ran %q, %v; want %q", b, err, want)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "run-03", "runner.log")); string(b) != "leads its process group\n" {
		t.Errorf("runner.log has %q, %v; want that g3run leads its process group", b, err)
	}
	for _, name := range []string{"run-03", "run-03/runner.log"} {
		if st, err := os.Stat(filepath.Join(dir, name)); err != nil || st.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v, %v; want it closed to others", name, st, err)
		}
	}
	if got := c.launch(t.Context(), 3).Error; !strings.Contains(got, "file exists") {
		t.Errorf("a second launch() has the error %q, want that the run's directory exists", got)
	}
}

// A canceled launch sends g3run one TERM and waits for it.
func TestLaunchCanceled(t *testing.T) {
	dir := t.TempDir()
	c := fakeRunner(t, dir, testStudy.Commit, `trap 'echo term >>"$out/signals"; exit 1' TERM
: >"$out/up"
while :; do sleep 0.01; done`)
	c.evidence = dir
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan receipt, 1)
	go func() { done <- c.launch(ctx, 1) }()
	waitFor(t, filepath.Join(dir, "run-01", "up"))
	cancel()
	if rec := <-done; rec.Error != "exit status 1" || len(rec.Files) != 3 {
		t.Errorf("launch() = %+v, want exit status 1 and 3 files", rec)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "run-01", "signals")); string(b) != "term\n" {
		t.Errorf("g3run got %q, %v; want one TERM", b, err)
	}
}

func TestInterrupts(t *testing.T) {
	sigs := make(chan os.Signal)
	var stderr bytes.Buffer
	first, second := interrupts(sigs, &stderr)
	sigs <- os.Interrupt
	<-first.Done()
	if !strings.Contains(stderr.String(), "the study ends after this run") || second.Err() != nil {
		t.Errorf("after one signal: %q, second %v; want the notice and no cancel", stderr.String(), second.Err())
	}
	sigs <- os.Interrupt
	<-second.Done()
}

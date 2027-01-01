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
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/runjson"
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

// fakeLab changes to a checkout with one commit, which holds a lab and a
// stage, and returns a study there with fakeRunner's g3run.
func fakeLab(t *testing.T, step string) config {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	git := func(args ...string) string {
		t.Helper()
		b, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %q: %v", args, err)
		}
		return strings.TrimSpace(string(b))
	}
	labfake.WriteFiles(t, map[string]string{"tracked": "x", "stage/SHA256SUMS": "sums\n", "lab/current": "b1\n"})
	git("init", "-q")
	git("add", "tracked")
	git("commit", "-q", "-m", "t")
	head := git("rev-parse", "HEAD")
	oldModules, oldBuild := missingModules, readBuild
	t.Cleanup(func() { missingModules, readBuild = oldModules, oldBuild })
	missingModules = func(...string) (runjson.Reason, error) { return "", nil }
	readBuild = builtFrom(head, "false")
	return fakeRunner(t, dir, head, step)
}

// builtFrom reads the build information of a g3run built from commit, with
// changes if modified is true.
func builtFrom(commit, modified string) func(string) (*debug.BuildInfo, error) {
	return func(string) (*debug.BuildInfo, error) {
		return &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: commit}, {Key: "vcs.modified", Value: modified}}}, nil
	}
}

func TestExecute(t *testing.T) {
	c := fakeLab(t, "")
	var out, stderr bytes.Buffer
	args := []string{"-execute", "-evidence=" + c.evidence, "-stage=" + c.stage, "-lab-state=" + c.labState, "-runner=" + c.runner, "-series=7", "-seed=101"}
	if got := run(args, &out, &stderr); got != 0 {
		t.Fatalf("run(%q) = %d, want 0\n%s", args, got, stderr.String())
	}
	var rep report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || len(rep.Intervals) == 0 || rep.Study.ID == "" || rep.Study.LabBuild != "b1" {
		t.Errorf("run(%q) reported %+v, %v; want intervals of a study with an ID on b1", args, rep, err)
	}
	if b, _ := os.ReadFile("calls"); bytes.Count(b, []byte("\n")) != 20 {
		t.Errorf("g3run ran as\n%s\nwant 20 runs", b)
	}
	for _, name := range []string{"", "study.json", "run-01.json"} {
		if st, err := os.Stat(filepath.Join(c.evidence, name)); err != nil || st.Mode().Perm()&0o077 != 0 {
			t.Errorf("study/%s: %v, %v; want it closed to others", name, st, err)
		}
	}
	// A study is never taken up again.
	if err := c.execute(t.Context(), t.Context(), io.Discard); !os.IsExist(err) {
		t.Errorf("a second execute() = %v, want that %s exists", err, c.evidence)
	}
}

// execute refuses, before it writes anything, what identify or the modules
// speak against.
func TestExecuteRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, c *config)
		want   string
	}{
		{"a changed checkout", func(t *testing.T, _ *config) { labfake.WriteFiles(t, map[string]string{"tracked": "y"}) }, "commit or stash the changes"},
		{"a runner of another commit", func(*testing.T, *config) {
			readBuild = builtFrom("c0ffee", "false")
		}, "was not built with vcs.revision="},
		{"a runner built with changes", func(t *testing.T, _ *config) {
			head, err := exec.Command("git", "rev-parse", "HEAD").Output()
			if err != nil {
				t.Fatal(err)
			}
			readBuild = builtFrom(strings.TrimSpace(string(head)), "true")
		}, "was not built with vcs.modified=false"},
		{"no stage", func(_ *testing.T, c *config) { c.stage = c.evidence }, "SHA256SUMS"},
		{"no lab", func(_ *testing.T, c *config) { c.labState = c.evidence }, "current"},
		{"a module missing", func(*testing.T, *config) {
			missingModules = func(need ...string) (runjson.Reason, error) { return runjson.Reason(fmt.Sprint(need)), nil }
		}, "[sch_netem sch_htb cls_u32]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fakeLab(t, "")
			tc.change(t, &c)
			if err := c.execute(t.Context(), t.Context(), io.Discard); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("execute() = %v, want %q", err, tc.want)
			}
			for _, p := range []string{"study", "calls"} {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Errorf("execute() left %s: %v", p, err)
				}
			}
		})
	}
}

// A run that does not count ends the study.
func TestExecuteStops(t *testing.T) {
	for _, tc := range []struct{ name, step, want string }{
		{"g3run fails", `[ $n != 03 ] || exit 1`, "run 3: exit status 1"},
		{"no netem", `[ $n != 03 ] || sed -i s/x04-netem/x/ made/run-03/X04/main/run.json`, "run 3: the run had no netem"},
		{"the checkout changes", `[ $n != 03 ] || echo more >>tracked`, "run 3: a formal run's images are built from HEAD"},
		{"the stage changes", `[ $n != 03 ] || echo more >>stage/SHA256SUMS`, "run 3: the study is now"},
		{"the lab's build changes", `[ $n != 03 ] || echo b2 >lab/current`, "run 3: the study is now"},
		{"g3run changes", `[ $n != 03 ] || echo '#' >>g3run`, "run 3: the study is now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fakeLab(t, tc.step)
			if err := c.execute(t.Context(), t.Context(), io.Discard); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("execute() = %v, want %q", err, tc.want)
			}
			if b, _ := os.ReadFile("calls"); bytes.Count(b, []byte("\n")) > 3 {
				t.Errorf("ran on after run 3:\n%s", b)
			}
			rep, err := readReport(c.evidence)
			if err == nil || rep.Runs[1].Times == nil || rep.Runs[2].Times != nil || rep.Runs[3].Excluded != "not run" {
				t.Errorf("readReport() = %+v, %v; want run 2 and no later one to count", rep.Runs[1:4], err)
			}
		})
	}
}

// An interrupt during g3run's last revert ends the study after the run.
func TestExecuteInterrupted(t *testing.T) {
	c := fakeLab(t, `trap 'echo term >>last' TERM
echo revert >>last
until [ -e go ]; do sleep 0.01; done
echo check >>last`)
	stop, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.execute(stop, t.Context(), io.Discard) }()
	waitFor(t, "last")
	cancel()
	labfake.WriteFiles(t, map[string]string{"go": ""})
	if err := <-done; err == nil || err.Error() != "interrupted before run 2" {
		t.Errorf("execute() = %v, want that run 2 did not start", err)
	}
	if b, err := os.ReadFile("last"); string(b) != "revert\ncheck\n" {
		t.Errorf("g3run ended with %q, %v; want its revert and check, and no TERM", b, err)
	}
	if rep, err := readReport(c.evidence); err == nil || rep.Runs[0].Times == nil {
		t.Errorf("readReport() = %+v, %v; want run 1 to count", rep, err)
	}
}

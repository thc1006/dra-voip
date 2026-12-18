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

package ci

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A runner of the maintainers has podman and no docker, so each job of
// e2e-kind.yml names docker in a step for GitHub-hosted runners alone.
func TestRuntimeFromRunner(t *testing.T) {
	const name, hostedOnly = "Use docker on a GitHub-hosted runner", "runner.environment == 'github-hosted'"
	wf := load(t, "e2e-kind.yml")
	if v, ok := wf.Env["CONTAINER_RUNTIME"]; ok {
		t.Errorf("workflow env CONTAINER_RUNTIME is %q on every runner, want it set by step %q", v, name)
	}
	for jn, j := range wf.Jobs {
		if v, ok := j.Env["CONTAINER_RUNTIME"]; ok {
			t.Errorf("job %s: env CONTAINER_RUNTIME is %q on every runner, want it set by step %q", jn, v, name)
		}
		found := false
		for i, s := range j.Steps {
			if v, ok := s.Env["CONTAINER_RUNTIME"]; ok {
				t.Errorf("job %s, step %q: env CONTAINER_RUNTIME is %q on every runner, want it set by step %q", jn, s.Name, v, name)
			}
			if s.Name != name {
				run := strings.ReplaceAll(s.Run, "${CONTAINER_RUNTIME:-podman}", "")
				if strings.Contains(run, "CONTAINER_RUNTIME") || strings.Contains(run, "docker") {
					t.Errorf("job %s, step %q: run names CONTAINER_RUNTIME or docker, want only ${CONTAINER_RUNTIME:-podman} and step %q to set it", jn, s.Name, name)
				}
				continue
			}
			found = true
			if want := `echo CONTAINER_RUNTIME=docker >>"$GITHUB_ENV"`; s.Run != want || s.If != hostedOnly {
				t.Errorf("job %s, step %q: if %q, run %q; want %q, %q", jn, name, s.If, s.Run, hostedOnly, want)
			}
			// Every script of the job must see the variable.
			for _, p := range j.Steps[:i] {
				if !strings.HasPrefix(p.Uses, "actions/checkout@") && !nodeDeadline.MatchString(p.Run) {
					t.Errorf("job %s: step %q comes before step %q, want only the checkout and the node image's deadline", jn, p.Name, name)
				}
			}
		}
		if !found {
			t.Errorf("job %s: no step %q", jn, name)
		}
	}
}

// A runner of the maintainers may keep each kind node's /var in memory, but
// only a tree whose cluster.sh can keep the nodes' state on a disk may take
// it: the node plugin refuses its state on tmpfs. The step must come before
// any podman command, which fixes podman's volume path for the job.
func TestKindVolumesFromRunner(t *testing.T) {
	const name = "Keep the kind nodes' /var in memory where the runner offers it"
	const want = `conf=${DRAVOIP_KIND_MEMORY_CONF:-} state=${DRAVOIP_KIND_STATE_DISK:-}
if [[ -n $conf && -n $state && $conf$state != *$'\n'* ]] &&
  DRAVOIP_KIND_STATE_ROOT=$state hack/kind/cluster.sh config dravoip-g1-e2e >/dev/null 2>&1; then
  echo "CONTAINERS_CONF_OVERRIDE=$conf" >>"$GITHUB_ENV"
  echo "DRAVOIP_KIND_STATE_ROOT=$state" >>"$GITHUB_ENV"
  echo "kind's nodes keep /var in memory and their state in $state"
else
  echo "kind's nodes keep /var on the runner's disk"
fi
`
	j := load(t, "e2e-kind.yml").Jobs["g1-kind"]
	if got := step(t, j, name); got != want {
		t.Errorf("step %q: run %q, want %q", name, got, want)
	}
	for i, s := range j.Steps {
		if s.Name != name {
			continue
		}
		if s.If != "runner.environment != 'github-hosted'" {
			t.Errorf("step %q: if %q, want runner.environment != 'github-hosted'", name, s.If)
		}
		if i != 2 {
			t.Errorf("step %q is step %d of the job, want 2, right after the docker step", name, i)
		}
	}
}

// The step takes the runner's offer only when the tree's cluster.sh has the
// config verb; any other failure of the check leaves the job on the disk.
func TestKindVolumesChoice(t *testing.T) {
	run := step(t, load(t, "e2e-kind.yml").Jobs["g1-kind"], "Keep the kind nodes' /var in memory where the runner offers it")
	const memory = "CONTAINERS_CONF_OVERRIDE=/m.conf\nDRAVOIP_KIND_STATE_ROOT=/state\n"
	offer := []string{"DRAVOIP_KIND_MEMORY_CONF=/m.conf", "DRAVOIP_KIND_STATE_DISK=/state"}
	tests := []struct {
		name    string
		env     []string
		cluster string // the fake cluster.sh; empty: none
		want    string
	}{
		{"offer, cluster.sh with config", offer, `test "$DRAVOIP_KIND_STATE_ROOT" = /state`, memory},
		{"offer that cluster.sh refuses", []string{offer[0], "DRAVOIP_KIND_STATE_DISK=relative"}, `test "$DRAVOIP_KIND_STATE_ROOT" != relative`, ""},
		{"offer, cluster.sh without config", offer, "echo usage >&2; exit 2", ""},
		{"offer, config fails otherwise", offer, "echo 'jq: not found' >&2; exit 127", ""},
		{"offer, no cluster.sh", offer, "", ""},
		{"no offer", nil, "exit 0", ""},
		{"state directory alone", offer[1:], "exit 0", ""},
		{"newline in the configuration's path", []string{"DRAVOIP_KIND_MEMORY_CONF=/m.conf\nX=1", offer[1]}, "exit 0", ""},
	}
	for _, tc := range tests {
		dir := t.TempDir()
		if tc.cluster != "" {
			if err := os.MkdirAll(filepath.Join(dir, "hack/kind"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "hack/kind/cluster.sh"), []byte("#!/bin/sh\n"+tc.cluster+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		env := filepath.Join(dir, "github-env")
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", run)
		cmd.Dir = dir
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "GITHUB_ENV=" + env}, tc.env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("%s: step failed: %v; output: %s", tc.name, err, out)
		}
		got, _ := os.ReadFile(env)
		if string(got) != tc.want {
			t.Errorf("%s: GITHUB_ENV %q, want %q", tc.name, got, tc.want)
		}
	}
}

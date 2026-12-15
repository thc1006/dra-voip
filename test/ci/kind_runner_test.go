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
	"strings"
	"testing"
)

// A runner of the maintainers has podman and no docker, so g1-kind names
// docker in a step for GitHub-hosted runners and nowhere else.
func TestRuntimeFromRunner(t *testing.T) {
	const name, hostedOnly = "Use docker on a GitHub-hosted runner", "runner.environment == 'github-hosted'"
	wf := load(t)
	if v, ok := wf.Env["CONTAINER_RUNTIME"]; ok {
		t.Errorf("workflow env CONTAINER_RUNTIME is %q on every runner, want it set by step %q", v, name)
	}
	j := wf.Jobs["g1-kind"]
	if v, ok := j.Env["CONTAINER_RUNTIME"]; ok {
		t.Errorf("job g1-kind: env CONTAINER_RUNTIME is %q on every runner, want it set by step %q", v, name)
	}
	if got, want := step(t, j, name), `echo CONTAINER_RUNTIME=docker >>"$GITHUB_ENV"`; got != want {
		t.Errorf("step %q: run %q, want %q", name, got, want)
	}
	for i, s := range j.Steps {
		if v, ok := s.Env["CONTAINER_RUNTIME"]; ok {
			t.Errorf("step %q: env CONTAINER_RUNTIME is %q on every runner, want it set by step %q", s.Name, v, name)
		}
		if s.Name != name {
			if strings.Contains(s.Run, "CONTAINER_RUNTIME=") {
				t.Errorf("step %q: run sets CONTAINER_RUNTIME, want it set by step %q alone", s.Name, name)
			}
			continue
		}
		if s.If != hostedOnly {
			t.Errorf("step %q: if %q, want %q", name, s.If, hostedOnly)
		}
		// Every script of the job must see the variable: only the checkout may come first.
		if i != 1 {
			t.Errorf("step %q is step %d of the job, want 1, right after the checkout", name, i)
		}
	}
}

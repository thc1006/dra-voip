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

package g3

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// runD13Lab runs d13lab.sh with extra in its environment on a fake lab
// whose sleep returns at once and whose record has one conflict, and a
// second from its third read after worker-c joined, and returns its
// output directory, the lab's calls and the driver's error.
func runD13Lab(t *testing.T, extra ...string) (string, string, error) {
	t.Helper()
	joined := filepath.Join(t.TempDir(), "joined")
	kubectl := `case "$*" in
*"--watch"*) echo '{"type": "ADDED", "object": {}}' ;;
*"get endpointownerships"*)
  c='[{}]'
  if [ -e ` + joined + ` ]; then
    echo read >>` + joined + `
    if [ "$(wc -l <` + joined + `)" -ge 3 ]; then c='[{}, {}]'; fi
  fi
  echo "{\"items\": [{\"spec\": {\"owners\": [{\"nodeName\": \"worker-a\"}]}, \"status\": {\"conflicts\": $c}}]}" ;;
*"get node worker-a -o json") echo '{"status": {"conditions": [{"type": "Ready", "status": "Unknown"}]}}' ;;
*"get pod -n dra-voip-system"*) echo pod/node-a ;;
*) echo '{}' ;;
esac
`
	env, calls := labfake.Lab(t, kubectl)
	bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
	state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(bin, "sleep"): "#!/bin/sh\n",
		filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\necho \"labctl $*\" >>" + calls + `
case $1 in
create-worker-c) mkdir -p "$3/lab-build/b1" && echo '[{"uuid": "C"}]' >"$3/lab-build/b1/worker-c.json" ;;
join-worker-c) touch ` + joined + ` ;;
esac
`,
		filepath.Join(stage, "bin", "g0run"): "#!/bin/sh\necho \"g0run $*\" >>" + calls + "\n",
	})
	out := t.TempDir()
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "d13lab.sh"), out)
	cmd.Env = append(append(os.Environ(), env...), extra...)
	b, err := cmd.CombinedOutput()
	t.Logf("%s", b)
	c, _ := os.ReadFile(calls)
	return out, string(c), err
}

// d13lab.sh makes worker-c before the cuts, runs every cut of the run as
// one g0run faults plan, and joins worker-c as worker-a inside T1.
func TestD13LabJoin(t *testing.T) {
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	want := []string{"create -f", "wait -n voip-ns1 --for=condition=Ready pod/relay-1", "labctl create-worker-c -evidence " + out + "/evidence",
		"ssh sudo install -d", "get node worker-a -o json", "labctl join-worker-c -node worker-a -state", "-lock-fd 3", "get endpointownerships"}
	// g0run faults runs in the background, so its line may come after later ones.
	faults := regexp.MustCompile(`(?m)^g0run faults -plan ` + regexp.QuoteMeta(out) + `/plan.json -out ` + regexp.QuoteMeta(out) + ` -start \S+ -state \S+ -lock-fd 3$`)
	if !labfake.InOrder(calls, want) || strings.Count(calls, "g0run faults") != 1 || !faults.MatchString(calls) {
		t.Errorf("d13lab.sh's calls are not %q in order with one g0run faults under the lab lock:\n%s", want, calls)
	}
	var plan struct {
		Steps []struct{ ID, Kind, Match, On, Off string }
	}
	if err := readJSON(filepath.Join(out, "plan.json"), &plan); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range plan.Steps {
		got = append(got, strings.Join([]string{s.ID, s.Kind, s.Match, s.On, s.Off}, " "))
	}
	wantPlan := []string{`media-worker-c port-block iifname "lm-worker-c" 0s 1500s`, `media-worker-c-in port-block oifname "lm-worker-c" 0s 1500s`,
		`t1-worker-a port-block iifname "lg-worker-a" 0s 600s`, `t1-worker-a-in port-block oifname "lg-worker-a" 0s 600s`,
		`t2-worker-a port-block iifname "lg-worker-a" 780s 1380s`, `t2-worker-a-in port-block oifname "lg-worker-a" 780s 1380s`}
	if !slices.Equal(got, wantPlan) {
		t.Errorf("plan.json steps = %q, want %q", got, wantPlan)
	}
	m, err := marks(filepath.Join(out, "marks.tsv"))
	if err != nil || m["join"].IsZero() || m["joined"].Before(m["join"]) {
		t.Errorf("marks.tsv = %v, %v; want join, then joined", m, err)
	}
	var eo struct{ Status struct{ Conflicts []any } }
	if err := readJSON(filepath.Join(out, "eo-after-join.json"), &eo); err != nil || len(eo.Status.Conflicts) != 2 {
		t.Errorf("eo-after-join.json has %d conflicts, %v; want 2 with the one that comes after the join", len(eo.Status.Conflicts), err)
	}
	for _, f := range []string{"worker-c.json", "node-before.json", "node-pod-before.json", "eo-applied.json", "node-after-join.json", "eo-after-join.json"} {
		if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || len(b) == 0 {
			t.Errorf("d13lab.sh left %s empty or missing: %v", f, err)
		}
	}
}

func TestD13LabUnknownVariant(t *testing.T) {
	_, calls, err := runD13Lab(t, "D13_VARIANT=node-deleted")
	if err == nil || calls != "" {
		t.Errorf("d13lab.sh with D13_VARIANT=node-deleted: error %v, calls %q; want an error and no call", err, calls)
	}
}

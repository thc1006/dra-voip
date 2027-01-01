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

// Package ci tests the contract of .github/workflows/ci.yml: what ci-ok
// waits for, and why each job may be skipped.
package ci

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"
)

// Every job is in exactly one tier. alwaysRun maps a job to its if:; a
// light job runs when one changes output is true and the run is not
// superseded, and a topOnly job also only on the top of a stack.
var (
	alwaysRun = map[string]string{
		"changes": "", "verify": "", "lint": "",
		"dco":   "github.event_name == 'pull_request'",
		"ci-ok": "always()",
	}
	light   = []string{"vuln", "state-compat", "workflow-lint", "g0a-docker"}
	topOnly = []string{"unit", "media", "rollback", "images", "e2e-kind", "g2-path"}
	// prOnly are the topOnly jobs that do not run for a push. For e2e-kind,
	// ci-kind.yml does.
	prOnly = []string{"e2e-kind", "g2-path"}
	// lateStop are the jobs of the topOnly ones that ask again when they start.
	lateStop = []string{"unit", "demo", "g1-kind", "relay-rules"}
	// pathRules are the outputs the changes step sets from file patterns
	// alone, g2-path also from kind; every other gating output also reads
	// hack/ci-deps/OUTPUT.txt.
	pathRules = []string{"code", "g2-path", "images", "workflows"}
	hosted    = "ubuntu-24.04"
	// ownJobs maps a job to the repository variable that may name its
	// runner for a push to main and a pull request from this repository;
	// CI_RUNNER_KIND serves only the pull request. A job of a workflow that
	// ci.yml calls goes by its own name.
	ownJobs = map[string]string{
		"changes": "CI_RUNNER_LIGHT", "dco": "CI_RUNNER_LIGHT", "ci-ok": "CI_RUNNER_LIGHT",
		"lint": "CI_RUNNER_GO", "verify": "CI_RUNNER_GO",
		"vuln": "CI_RUNNER_SHORT", "workflow-lint": "CI_RUNNER_SHORT", "state-compat": "CI_RUNNER_SHORT",
		"unit":    "CI_RUNNER_UNIT",
		"g1-kind": "CI_RUNNER_KIND",
		"media":   "CI_RUNNER_CONTAINER", "rollback": "CI_RUNNER_CONTAINER",
		"images": "CI_RUNNER_IMAGES",
	}
	// flakeJobs maps a job of flake-hunt.yml to the variable naming its
	// runner. ownWorkflows names every file with such jobs; outside ci.yml
	// and e2e-kind.yml, which it calls, they start only by hand or on a
	// schedule.
	flakeJobs    = map[string]string{"hunt": "CI_RUNNER_UNIT"}
	ownTriggers  = []string{"schedule", "workflow_dispatch"}
	ownWorkflows = map[string]map[string]string{"ci.yml": ownJobs, "e2e-kind.yml": ownJobs, "flake-hunt.yml": flakeJobs}
)

// kindJobs need kind clusters: ci.yml runs them for a pull request, through
// e2e-kind, and ci-kind.yml for a push to main.
var kindJobs = []string{"kind", "demo", "g1-kind", "relay-rules", "upgrade-kind", "upgrade-g3"}

// kindLegs are the legs of g1-kind's matrix that the kind runners take.
var kindLegs = []string{"K02 K03"}

// Each leg of g1-kind goes where the list in its runs-on says: a leg
// renamed in the matrix but not in the list would move to the hosted
// runner unnoticed. At least one leg stays there.
func TestKindLegs(t *testing.T) {
	j := load(t, "e2e-kind.yml").Jobs["g1-kind"]
	m := regexp.MustCompile(`fromJSON\('([^']*)'\), matrix\.cases\)`).FindStringSubmatch(j.RunsOn)
	if m == nil {
		t.Fatalf("g1-kind: runs-on %q has no list of legs", j.RunsOn)
	}
	var listed []string
	if err := json.Unmarshal([]byte(m[1]), &listed); err != nil {
		t.Fatalf("g1-kind: list of legs %q: %v", m[1], err)
	}
	cases := j.legs()
	for _, l := range listed {
		if !slices.Contains(cases, l) {
			t.Errorf("listed leg %q is not in g1-kind's matrix %q", l, cases)
		}
	}
	for _, c := range cases {
		if got, want := slices.Contains(listed, c), slices.Contains(kindLegs, c); got != want {
			t.Errorf("leg %q: on the kind runners %v, want %v", c, got, want)
		}
	}
	if len(listed) >= len(cases) {
		t.Errorf("listed legs %q take all of g1-kind's matrix; keep one on the hosted runner or drop the list", listed)
	}
}

// ci-ok does not see that a leg is missing from g1-kind's matrix, so the legs
// are named here.
func TestAllKindLegs(t *testing.T) {
	want := []string{"D09-MVP D10 K04 COOLING", "D04 D01 D02", "D07 D06 K03", "K01 D05 K02", "K02 K03"}
	if got := load(t, "e2e-kind.yml").Jobs["g1-kind"].legs(); !slices.Equal(got, want) {
		t.Errorf("g1-kind's legs %q, want %q", got, want)
	}
}

// floorNode matches kind's node image, by digest, of the oldest Kubernetes
// the chart allows.
func floorNode(t *testing.T) *regexp.Regexp {
	t.Helper()
	b, err := os.ReadFile("../../deployments/helm/dra-voip/Chart.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^kubeVersion: ">= (\d+\.\d+\.\d+)-0"$`).FindSubmatch(b)
	if m == nil {
		t.Fatal("Chart.yaml has no kubeVersion floor")
	}
	// Podman on the kind runners resolves no short names.
	return regexp.MustCompile(`^docker\.io/kindest/node:v` + regexp.QuoteMeta(string(m[1])) + `@sha256:[0-9a-f]{64}$`)
}

// One g1-kind leg runs on the oldest Kubernetes the chart allows, from a
// node image pinned by digest that a step of the leg records for TestG1.
func TestKindFloorLeg(t *testing.T) {
	pinned := floorNode(t)
	j := load(t, "e2e-kind.yml").Jobs["g1-kind"]
	floor := false
	for _, l := range j.Strategy.Matrix.Include {
		if l.Cases != "" && pinned.MatchString(l.Node) {
			floor = true
		}
	}
	if !floor {
		t.Errorf("g1-kind legs %+v: none on a node image matching %s", j.Strategy.Matrix.Include, pinned)
	}
	// Without the record, TestG1 builds the default node image.
	gated := regexp.MustCompile(`(^|&& )matrix\.node( &&|$)`)
	record := regexp.MustCompile(`(?m)KIND_NODE_IMAGE_RECORD=.*>>"\$GITHUB_ENV"$`)
	for _, s := range j.Steps {
		if gated.MatchString(s.If) && record.MatchString(s.Run) {
			return
		}
	}
	t.Error("g1-kind: no step gated on matrix.node writes KIND_NODE_IMAGE_RECORD to GITHUB_ENV")
}

// ownRunner returns the runs-on of a job whose runner variable v may name;
// without v, and for a fork, it is the hosted runner.
func ownRunner(v string) string {
	trusted := "github.event_name == 'pull_request' && github.event.pull_request.head.repo.full_name == github.repository"
	if v != "CI_RUNNER_KIND" {
		trusted = "((github.event_name == 'push' && github.ref == 'refs/heads/main') || (" + trusted + "))"
	}
	return "${{ " + trusted + " && vars." + v + " || '" + hosted + "' }}"
}

// wantRunsOn returns the runs-on of job n.
func wantRunsOn(n string) string {
	v, ok := ownJobs[n]
	if !ok {
		return hosted
	}
	if n != "g1-kind" {
		return ownRunner(v)
	}
	legs, _ := json.Marshal(kindLegs)
	return strings.Replace(ownRunner(v), "&& vars.", "&& contains(fromJSON('"+string(legs)+"'), matrix.cases) && vars.", 1)
}

// ciJobs returns the jobs of ci.yml and of the workflows it calls.
func ciJobs(t *testing.T) map[string]job {
	t.Helper()
	jobs := map[string]job{}
	for name, j := range load(t, "ci.yml").Jobs {
		called := map[string]job{name: j}
		if f, ok := strings.CutPrefix(j.Uses, "./.github/workflows/"); ok {
			called = load(t, f).Jobs
		}
		for n, c := range called {
			if _, dup := jobs[n]; dup {
				t.Fatalf("two jobs named %s in ci.yml and the workflows it calls", n)
			}
			jobs[n] = c
		}
	}
	return jobs
}

type job struct {
	Needs       json.RawMessage   `json:"needs"`
	If          string            `json:"if"`
	RunsOn      string            `json:"runs-on"`
	Uses        string            `json:"uses"`
	With        map[string]any    `json:"with"`
	Concurrency any               `json:"concurrency"`
	Secrets     any               `json:"secrets"`
	Timeout     int               `json:"timeout-minutes"`
	Permissions map[string]string `json:"permissions"`
	Outputs     map[string]string `json:"outputs"`
	Env         map[string]string `json:"env"`
	Strategy    struct {
		MaxParallel int `json:"max-parallel"`
		Matrix      struct {
			Cases   []string `json:"cases"`
			Demo    []string `json:"demo"`
			Shard   []int    `json:"shard"`
			Include []struct {
				Cases string `json:"cases"`
				Node  string `json:"node"`
			} `json:"include"`
		} `json:"matrix"`
	} `json:"strategy"`
	Steps []struct {
		ID              string            `json:"id"`
		Name            string            `json:"name"`
		If              string            `json:"if"`
		Uses            string            `json:"uses"`
		Run             string            `json:"run"`
		Shell           string            `json:"shell"`
		With            map[string]any    `json:"with"`
		Env             map[string]string `json:"env"`
		ContinueOnError bool              `json:"continue-on-error"`
		Timeout         int               `json:"timeout-minutes"`
	} `json:"steps"`
	ContinueOnError bool     `json:"continue-on-error"`
	Defaults        defaults `json:"defaults"`
}

type defaults struct {
	Run struct {
		Shell string `json:"shell"`
	} `json:"run"`
}

// legs returns the cases of j's matrix and those its include adds.
func (j job) legs() []string {
	l := slices.Clone(j.Strategy.Matrix.Cases)
	for _, i := range j.Strategy.Matrix.Include {
		if i.Cases != "" && !slices.Contains(l, i.Cases) {
			l = append(l, i.Cases)
		}
	}
	return l
}

type workflow struct {
	Permissions map[string]string `json:"permissions"`
	Env         map[string]string `json:"env"`
	Concurrency struct {
		Group            string `json:"group"`
		CancelInProgress any    `json:"cancel-in-progress"`
	} `json:"concurrency"`
	Defaults defaults `json:"defaults"`
	Jobs     map[string]job
}

// load reads the workflow file name in .github/workflows.
func load(t *testing.T, name string) workflow {
	t.Helper()
	b, err := os.ReadFile("../../.github/workflows/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var wf workflow
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatal(err)
	}
	return wf
}

// Every script runs with pipefail, as the tests here run them: GitHub sets it
// only for shell: bash, and a failed command piped into tee is green without it.
func TestShell(t *testing.T) {
	type defaults struct {
		Run struct {
			Shell string `json:"shell"`
		} `json:"run"`
	}
	files, err := filepath.Glob("../../.github/workflows/*.y*ml")
	if err != nil || len(files) == 0 {
		t.Fatalf("found no workflows: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var wf struct {
			Defaults defaults `json:"defaults"`
			Jobs     map[string]struct {
				Defaults defaults `json:"defaults"`
				Steps    []struct {
					Name  string `json:"name"`
					Run   string `json:"run"`
					Shell string `json:"shell"`
				} `json:"steps"`
			} `json:"jobs"`
		}
		if err := yaml.Unmarshal(b, &wf); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for name, j := range wf.Jobs {
			for i, s := range j.Steps {
				if shell := cmp.Or(s.Shell, j.Defaults.Run.Shell, wf.Defaults.Run.Shell); s.Run != "" && shell != "bash" {
					t.Errorf("%s, job %s, step %d %q: shell %q, want bash", filepath.Base(f), name, i, s.Name, shell)
				}
			}
		}
	}
}

var (
	gatedIf  = regexp.MustCompile(`^needs\.changes\.outputs\.([a-z0-9-]+) == 'true' && needs\.changes\.outputs\.superseded != 'true'( && needs\.changes\.outputs\.stack-top != 'false')?$`)
	gateObj  = regexp.MustCompile(`\{([^}]*)\} as \$gate`)
	gatePair = regexp.MustCompile(`"?([a-z0-9-]+)"?: "([a-z0-9-]+)"`)
	topList  = regexp.MustCompile(`\[([^\]]*)\] as \$top`)
)

func TestWorkflowContract(t *testing.T) {
	wf := load(t, "ci.yml")
	var needs []string
	if err := json.Unmarshal(wf.Jobs["ci-ok"].Needs, &needs); err != nil {
		t.Fatalf("ci-ok needs: %v", err)
	}
	skip := step(t, wf.Jobs["ci-ok"], "Fail if a job was skipped without a reason")
	gates := map[string]string{}
	for _, m := range gatePair.FindAllStringSubmatch(gateObj.FindString(skip), -1) {
		gates[m[1]] = m[2]
	}
	// state-compat finds the previous release among the tags, which a
	// shallow checkout does not fetch.
	checkouts := 0
	for _, s := range wf.Jobs["state-compat"].Steps {
		if !strings.HasPrefix(s.Uses, "actions/checkout@") {
			continue
		}
		checkouts++
		if fmt.Sprint(s.With["fetch-depth"]) != "0" {
			t.Errorf("job state-compat: checkout with fetch-depth %v, want 0", s.With["fetch-depth"])
		}
	}
	if checkouts != 1 {
		t.Errorf("job state-compat: %d checkout steps, want 1", checkouts)
	}
	filter := step(t, wf.Jobs["changes"], "Detect changed areas")
	if !strings.Contains(filter, "stack_top=true") {
		t.Errorf("the changes step must start from stack_top=true, so that a pull request outside a stack runs unit and the e2e jobs")
	}

	for out, v := range wf.Jobs["changes"].Outputs {
		if want := "${{ steps.filter.outputs." + out + " }}"; out != "superseded" && v != want {
			t.Errorf("the changes job's output %s is %q, want %q", out, v, want)
		}
	}
	for name, j := range wf.Jobs {
		if name != "ci-ok" && !slices.Contains(needs, name) {
			t.Errorf("job %s: add it to ci-ok's needs, or ci-ok passes without it", name)
		}
		// A job that calls a workflow runs the jobs of that workflow, and
		// its if: decides for all of them.
		called := map[string]job{name: j}
		if f, ok := strings.CutPrefix(j.Uses, "./.github/workflows/"); ok {
			if j.Permissions == nil {
				t.Errorf("job %s: set permissions (permissions: {} for none)", name)
			}
			called = load(t, f).Jobs
			for n, c := range called {
				if c.If != "" || c.Needs != nil {
					t.Errorf("job %s of %s: if %q, needs %s; ci-ok cannot see a skip there", n, f, c.If, c.Needs)
				}
			}
		}
		for n, c := range called {
			if c.Timeout <= 0 || c.Permissions == nil {
				t.Errorf("job %s: set timeout-minutes and permissions (permissions: {} for none)", n)
			}
			if want := wantRunsOn(n); c.RunsOn != want {
				t.Errorf("job %s: runs-on %q, want %q", n, c.RunsOn, want)
			}
			for _, s := range c.Steps {
				if strings.Contains(s.If, "steps.superseded") && !strings.Contains(s.If, "steps.superseded.outputs.superseded != 'true'") {
					t.Errorf("job %s, step %q: if %q; test steps.superseded.outputs.superseded != 'true', so that a run the check cannot tell about does its work", n, s.Name, s.If)
				}
			}
		}
		if want, ok := alwaysRun[name]; ok {
			if j.If != want {
				t.Errorf("job %s runs always: if %q, want %q", name, j.If, want)
			}
			continue
		}
		onTop := slices.Contains(topOnly, name)
		if !onTop && !slices.Contains(light, name) {
			t.Errorf("job %s: classify this job: add it to light or topOnly in this test", name)
			continue
		}
		cond := j.If
		if slices.Contains(prOnly, name) {
			const pr = "github.event_name == 'pull_request' && "
			var ok bool
			if cond, ok = strings.CutPrefix(cond, pr); !ok {
				t.Errorf("job %s: if %q, want it to start with %q", name, j.If, pr)
			}
		}
		// One seed, so that a failure repeats.
		if got := fmt.Sprint(j.With["seed"]); name == "g2-path" && got != "20261216" {
			t.Errorf("job %s: seed %s, want 20261216", name, got)
		}
		m := gatedIf.FindStringSubmatch(cond)
		if m == nil || m[1] == "superseded" || m[1] == "stack-top" || (m[2] != "") != onTop {
			want := "needs.changes.outputs.OUTPUT == 'true' && needs.changes.outputs.superseded != 'true'"
			if onTop {
				want += " && needs.changes.outputs.stack-top != 'false'"
			}
			t.Errorf("job %s: if %q, want %s", name, j.If, want)
			continue
		}
		out := m[1]
		if gates[name] != out {
			t.Errorf("job %s: if reads %s, but ci-ok's skip table maps it to %q; add %s: %q to $gate in ci-ok", name, out, gates[name], name, out)
		}
		if _, ok := wf.Jobs["changes"].Outputs[out]; !ok {
			t.Errorf("job %s: the changes job has no output %s", name, out)
		}
		list := "hack/ci-deps/" + out + ".txt"
		if !slices.Contains(pathRules, out) && !strings.Contains(filter, list) {
			t.Errorf("job %s: the changes step does not read %s; write it in hack/ci-deps.sh or add %s to pathRules here", name, list, out)
		}
	}
	for name := range gates {
		if _, ok := wf.Jobs[name]; !ok {
			t.Errorf("ci-ok's skip table names %s, which is no job", name)
		}
	}
	var got []string
	for _, m := range regexp.MustCompile(`"([a-z0-9-]+)"`).FindAllStringSubmatch(topList.FindString(skip), -1) {
		got = append(got, m[1])
	}
	slices.Sort(got)
	want := slices.Clone(topOnly)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("ci-ok accepts \"not the top of a stack\" for %v, want %v", got, want)
	}
}

// A new run of a pull request cancels the older ones. A push to main cancels
// only a run of ci.yml or ci-kind.yml that has not started.
func TestConcurrency(t *testing.T) {
	for _, tc := range []struct {
		file, group string
		cancel      any
	}{
		{"ci.yml", "${{ github.workflow }}-${{ github.event.pull_request.number || github.ref }}", "${{ github.event_name == 'pull_request' }}"},
		{"ci-kind.yml", "${{ github.workflow }}-${{ github.ref }}", false},
		{"e2e-kind.yml", "", nil},
	} {
		wf := load(t, tc.file)
		if c := wf.Concurrency; c.Group != tc.group || c.CancelInProgress != tc.cancel {
			t.Errorf("%s: concurrency group %q, cancel-in-progress %#v; want group %q, cancel-in-progress %#v", tc.file, c.Group, c.CancelInProgress, tc.group, tc.cancel)
		}
		for name, j := range wf.Jobs {
			if j.Concurrency != nil {
				t.Errorf("%s, job %s: concurrency %v, want only the workflow's", tc.file, name, j.Concurrency)
			}
		}
	}
}

// ci-kind.yml runs every kind job for a push to main, as ci.yml's e2e-kind
// does for a pull request, each with a timeout and only read access.
func TestKindOnPush(t *testing.T) {
	const name = "ci-kind.yml"
	b, err := os.ReadFile("../../.github/workflows/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var top struct {
		On map[string]json.RawMessage `json:"true"`
	}
	if err := yaml.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	if got := string(top.On["push"]); len(top.On) != 1 || got != `{"branches":["main"]}` {
		t.Errorf("%s: triggers %q, push %s; want a push to main alone", name, slices.Sorted(maps.Keys(top.On)), got)
	}
	wf := load(t, name)
	var got []string
	for jn, j := range wf.Jobs {
		// The push alone decides, and no kind job needs a secret.
		if j.If != "" || j.Secrets != nil {
			t.Errorf("%s, job %s: if %q, secrets %v; want neither", name, jn, j.If, j.Secrets)
		}
		f, ok := strings.CutPrefix(j.Uses, "./.github/workflows/")
		if !ok {
			t.Errorf("%s, job %s: call a workflow that a pull request also runs", name, jn)
			continue
		}
		for n, c := range load(t, f).Jobs {
			got = append(got, n)
			if c.Timeout <= 0 || c.Permissions == nil {
				t.Errorf("%s, job %s: set timeout-minutes and permissions (permissions: {} for none)", f, n)
			}
			for scope, access := range c.Permissions {
				if access != "read" {
					t.Errorf("%s, job %s: permission %s: %s, want read: a push to main runs it", f, n, scope, access)
				}
			}
		}
	}
	slices.Sort(got)
	if want := slices.Sorted(slices.Values(kindJobs)); !slices.Equal(got, want) {
		t.Errorf("%s runs %q, want %q", name, got, want)
	}
	pr, push := load(t, "ci.yml").Jobs["e2e-kind"], wf.Jobs["e2e-kind"]
	if pr.Uses != push.Uses || !reflect.DeepEqual(pr.With, push.With) || !maps.Equal(pr.Permissions, push.Permissions) || pr.Secrets != nil {
		t.Errorf("%s, job e2e-kind: uses %q, with %v, permissions %v; want ci.yml's %q, %v, %v and no secrets (ci.yml: %v)", name, push.Uses, push.With, push.Permissions, pr.Uses, pr.With, pr.Permissions, pr.Secrets)
	}
	up := wf.Jobs["upgrade-kind"]
	if got, want := up.With["before"], "${{ github.event.before }}"; got != want {
		t.Errorf("%s, job upgrade-kind: before %v, want %q", name, got, want)
	}
	if want := map[string]string{"actions": "read", "contents": "read"}; !maps.Equal(up.Permissions, want) {
		t.Errorf("%s, job upgrade-kind: permissions %v, want %v for hack/upgrade-base.sh", name, up.Permissions, want)
	}
}

// Each upgrade job chooses its base right after a checkout of all of main's
// history, before what takes time, and its test takes that base. Only the step
// that chooses has GH_TOKEN. A run whose upgrade was skipped or failed must not
// pass: the next base would be past it.
func TestUpgradeBase(t *testing.T) {
	for name, j := range load(t, "release-upgrade.yml").Jobs {
		if want := map[string]string{"actions": "read", "contents": "read"}; !maps.Equal(j.Permissions, want) || j.Needs != nil {
			t.Errorf("%s: permissions %v, needs %s; want %v and to wait for no job", name, j.Permissions, j.Needs, want)
		}
		if j.If != "" || j.ContinueOnError {
			t.Errorf("%s: if %q, continue-on-error %v; want neither", name, j.If, j.ContinueOnError)
		}
		i := 0
		for k, s := range j.Steps {
			if s.ID == "base" {
				i = k
			}
		}
		if i == 0 {
			t.Fatalf("%s: no step with id base after the checkout", name)
		}
		checkout, base := j.Steps[i-1], j.Steps[i]
		if !strings.HasPrefix(checkout.Uses, "actions/checkout@") || fmt.Sprint(checkout.With["fetch-depth"]) != "0" || checkout.With["persist-credentials"] != false {
			t.Errorf("%s: %q with %v before the base; want a checkout with fetch-depth 0 and no credentials kept", name, checkout.Uses, checkout.With)
		}
		if want := map[string]string{"BEFORE": "${{ inputs.before }}", "GH_TOKEN": "${{ github.token }}"}; !maps.Equal(base.Env, want) ||
			strings.TrimSpace(base.Run) != `hack/upgrade-base.sh | tee -a "$GITHUB_OUTPUT"` || base.If != "" || base.ContinueOnError {
			t.Errorf("%s: base %+v; want hack/upgrade-base.sh with %v, whose failure ends the job", name, base, want)
		}
		uses := 0
		for _, s := range j.Steps {
			if b, ok := s.Env["BASE"]; ok {
				uses++
				if b != "${{ steps.base.outputs.base }}" || s.If != "" {
					t.Errorf("%s, step %q: BASE %q, if %q; want the base chosen, always", name, s.Name, b, s.If)
				}
			}
			if s.ID != "" && s.ContinueOnError {
				t.Errorf("%s, step %s: its failure has to fail the job", name, s.ID)
			}
		}
		if uses != 1 {
			t.Errorf("%s: %d steps take the base, want 1", name, uses)
		}
	}
	b, err := os.ReadFile("../../.github/workflows/release-upgrade.yml")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "github.token"); n != 2 || strings.Contains(string(b), "secrets.") {
		t.Errorf("release-upgrade.yml names github.token %d times, or a secret; want it for the two base steps alone", n)
	}
	run := step(t, load(t, "release-upgrade.yml").Jobs["upgrade-kind"], "Run the upgrade, the rollback and the second upgrade")
	for _, want := range []string{`-upgrade-base="$BASE"`, `from base $BASE" | tee -a "$GITHUB_STEP_SUMMARY"`, `echo "$BASE" >"$RUNNER_TEMP/upgrade/base.txt"`} {
		if !strings.Contains(run, want) {
			t.Errorf("upgrade-kind: run %q, want %s", run, want)
		}
	}
}

// The changes step asks hack/ci-stack.sh for the stack with the job's
// token, and goes on without a stack when the script fails.
func TestStackLookup(t *testing.T) {
	changes := load(t, "ci.yml").Jobs["changes"]
	if changes.Permissions["pull-requests"] != "read" {
		t.Errorf("the changes job: permissions %v, want pull-requests: read for hack/ci-stack.sh", changes.Permissions)
	}
	for _, s := range changes.Steps {
		if s.Name != "Detect changed areas" {
			continue
		}
		if want := "stack=$(hack/ci-stack.sh) || stack="; !strings.Contains(s.Run, want) {
			t.Errorf("the changes step does not run %q", want)
		}
		if want := "${{ github.token }}"; s.Env["GH_TOKEN"] != want {
			t.Errorf("the changes step: GH_TOKEN %q, want %q", s.Env["GH_TOKEN"], want)
		}
		return
	}
	t.Errorf("the changes job has no step \"Detect changed areas\"")
}

// A topOnly job that waited may start below the top of a stack. Each job of
// lateStop asks hack/ci-superseded.sh, and every later step has an if on the
// answer, or on the result of a step that has one.
func TestLateStop(t *testing.T) {
	jobs := ciJobs(t)
	for _, name := range lateStop {
		j := jobs[name]
		for _, scope := range []string{"actions", "pull-requests"} {
			if j.Permissions[scope] != "read" {
				t.Errorf("job %s: permission %s: %q, want read for hack/ci-superseded.sh", name, scope, j.Permissions[scope])
			}
		}
		var gated []string // the results a later step may test
		for _, s := range j.Steps {
			switch {
			case s.ID == "superseded":
				gated = []string{"steps.superseded.outputs.superseded != 'true'"}
				// The maintainers' check before a merge finds a stopped job by this name.
				if want := "Check whether this run still has to test"; s.Name != want {
					t.Errorf("job %s: the superseded step is named %q, want %q", name, s.Name, want)
				}
				if want := "hack/ci-superseded.sh " + name + ` | tee -a "$GITHUB_OUTPUT"`; s.Run != want || s.Env["GH_TOKEN"] != "${{ github.token }}" {
					t.Errorf("job %s: the superseded step runs %q with GH_TOKEN %q, want %q with the job's token", name, s.Run, s.Env["GH_TOKEN"], want)
				}
			case gated != nil && !slices.ContainsFunc(gated, func(r string) bool { return strings.Contains(s.If, r) }):
				t.Errorf("job %s, step %q: if %q, want steps.superseded.outputs.superseded != 'true'", name, s.Name, s.If)
			case gated == nil && s.Name == "Run make test":
				t.Errorf("job %s: step %q comes before the superseded step", name, s.Name)
			case gated != nil && s.ID != "":
				gated = append(gated, "steps."+s.ID+".")
			}
		}
		if gated == nil {
			t.Errorf("job %s: no step with id superseded", name)
		}
	}
}

// The demo's first demo does not count; its step records what it loaded and
// must not fail the job.
func TestWarmUpRecorded(t *testing.T) {
	for _, s := range load(t, "e2e-kind.yml").Jobs["demo"].Steps {
		if s.Name != "Warm up the kernel modules with a first demo" {
			continue
		}
		if !s.ContinueOnError || !strings.Contains(s.Run, "_output/warm-up/warm-up.md") || !strings.Contains(s.Run, "GITHUB_STEP_SUMMARY") {
			t.Errorf("the warm-up step must set continue-on-error: true and write _output/warm-up/warm-up.md and the job summary")
		}
		return
	}
	t.Errorf("the demo job has no step \"Warm up the kernel modules with a first demo\"; keep it, or the counted demo fails on modules the runner loads first")
}

// TestCIOKSteps runs ci-ok's skip check on the needs of a few runs, and
// checks the condition of its first step.
func TestCIOKSteps(t *testing.T) {
	ok := load(t, "ci.yml").Jobs["ci-ok"]
	if want := "contains(needs.*.result, 'failure') || contains(needs.*.result, 'cancelled')"; ok.Steps[0].If != want {
		t.Errorf("ci-ok's first step: if %q, want %q", ok.Steps[0].If, want)
	}
	var needs []string
	if err := json.Unmarshal(ok.Needs, &needs); err != nil {
		t.Fatalf("ci-ok needs: %v", err)
	}
	all := map[string]string{"code": "true", "g2-path": "true", "images": "true", "kind": "true", "media": "true", "rollback": "true", "smoke": "true",
		"workflows": "true", "stack-top": "true", "superseded": "false"}
	with := func(k, v string) map[string]string {
		o := maps.Clone(all)
		o[k] = v
		return o
	}
	tests := []struct {
		name, event string
		outputs     map[string]string
		skipped     []string
		pass        bool
	}{
		{"a push runs every job but dco, e2e-kind and g2-path", "push", all, []string{"dco", "e2e-kind", "g2-path"}, true},
		{"a lower layer skips unit and the e2e jobs", "pull_request", with("stack-top", "false"), topOnly, true},
		{"a lower layer skips lint", "pull_request", with("stack-top", "false"), append([]string{"lint"}, topOnly...), false},
		{"a lower layer skips vuln", "pull_request", with("stack-top", "false"), append([]string{"vuln"}, topOnly...), false},
		{"the top of a stack skips unit", "pull_request", all, []string{"unit"}, false},
		{"a superseded run skips the gated jobs", "pull_request", with("superseded", "true"), append(slices.Clone(light), topOnly...), true},
		{"verify skipped", "pull_request", all, []string{"verify"}, false},
		{"dco skipped in a pull request", "pull_request", all, []string{"dco"}, false},
		{"unit skipped with no changes outputs", "pull_request", map[string]string{}, []string{"unit"}, false},
		{"e2e-kind skipped in a pull request", "pull_request", all, []string{"e2e-kind"}, false},
		{"g2-path skipped in a pull request", "pull_request", all, []string{"g2-path"}, false},
		{"g2-path skipped though its own files changed", "pull_request", with("kind", "false"), []string{"e2e-kind", "g2-path"}, false},
		{"no rollback paths changed", "pull_request", with("rollback", "false"), []string{"rollback"}, true},
		{"rollback skipped though its paths changed", "pull_request", all, []string{"rollback"}, false},
		{"a push skips unit", "push", all, []string{"dco", "e2e-kind", "g2-path", "unit"}, false},
	}
	run := step(t, ok, "Fail if a job was skipped without a reason")
	for _, tc := range tests {
		results := map[string]any{}
		for _, n := range needs {
			r := map[string]any{"result": "success", "outputs": map[string]string{}}
			if slices.Contains(tc.skipped, n) {
				r["result"] = "skipped"
			}
			if n == "changes" {
				r["outputs"] = tc.outputs
			}
			results[n] = r
		}
		b, err := json.Marshal(results)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", run)
		cmd.Env = append(os.Environ(), "EVENT="+tc.event, "NEEDS="+string(b))
		out, err := cmd.CombinedOutput()
		if (err == nil) != tc.pass {
			t.Errorf("%s: ci-ok's skip check passed %v, want %v; output: %s", tc.name, err == nil, tc.pass, out)
		}
	}
}

// Before the first release state-compat checks only this commit. Its step
// says whether it checked a release, and ci-ok names a pass that did not
// and fails one that did not say.
func TestStateCompatApplicable(t *testing.T) {
	wf := load(t, "ci.yml")
	if got, want := wf.Jobs["state-compat"].Outputs["applicable"], "${{ steps.compat.outputs.applicable }}"; got != want {
		t.Errorf("job state-compat: output applicable %q, want %q", got, want)
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "hack", "release", "state-compat.sh")
	script := "#!/bin/sh\nmkdir -p \"$1\" && echo record >\"$1/compat.md\" && echo false >\"$1/applicable\"\n"
	if err := errors.Join(os.MkdirAll(filepath.Dir(stub), 0o755), os.WriteFile(stub, []byte(script), 0o755)); err != nil {
		t.Fatal(err)
	}
	output, summary := filepath.Join(dir, "output"), filepath.Join(dir, "summary")
	cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", step(t, wf.Jobs["state-compat"], "Check state.db against the previous release"))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "RUNNER_TEMP="+dir, "GITHUB_OUTPUT="+output, "GITHUB_STEP_SUMMARY="+summary)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the state-compat step: %v: %s", err, out)
	}
	if b, _ := os.ReadFile(output); string(b) != "applicable=false\n" {
		t.Errorf("the state-compat step wrote %q to GITHUB_OUTPUT, want %q", b, "applicable=false\n")
	}
	run := step(t, wf.Jobs["ci-ok"], "Name the checks that did not apply")
	for _, tc := range []struct {
		result, applicable string
		pass, notice       bool
	}{
		{"success", "true", true, false},
		{"success", "false", true, true},
		{"success", "", false, false},
		{"skipped", "", true, false},
	} {
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", run)
		cmd.Env = append(os.Environ(), "COMPAT="+tc.result, "APPLICABLE="+tc.applicable, "GITHUB_STEP_SUMMARY="+summary)
		out, err := cmd.CombinedOutput()
		notice := strings.Contains(string(out), "::notice title=state-compat::not applicable")
		if (err == nil) != tc.pass || notice != tc.notice {
			t.Errorf("state-compat %s, applicable %q: ci-ok passed %v with notice %v, want %v and %v: %s", tc.result, tc.applicable, err == nil, notice, tc.pass, tc.notice, out)
		}
	}
}

var nodeDeadline = regexp.MustCompile(`^echo "KIND_NODE_DEADLINE=\$\(\(\$\(date \+%s\) \+ ([0-9]+) \* 60\)\)" >>"\$GITHUB_ENV"$`)

var goTestTimeout = regexp.MustCompile(`go test .*?-timeout[ =](\S+)`)

// A job that builds the kind node image sets KIND_NODE_DEADLINE before
// the build, early enough that the deadline, the -timeout of each later
// go test and afterBuild minutes for images and cleanup end before the
// job's timeout.
func TestNodeImageDeadline(t *testing.T) {
	const afterBuild = 6
	files, err := filepath.Glob("../../.github/workflows/*.y*ml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflow files: %v", err)
	}
	found := false // a job that builds the image
	for _, p := range files {
		f := filepath.Base(p)
		for name, j := range load(t, f).Jobs {
			deadline, built, later := 0, false, time.Duration(0)
			for _, s := range j.Steps {
				if m := nodeDeadline.FindStringSubmatch(strings.TrimSpace(s.Run)); m != nil && !built {
					deadline, _ = strconv.Atoi(m[1])
				}
				built = built || strings.Contains(s.Run, "hack/kind/build-node-image.sh")
				if !built {
					continue
				}
				limits := goTestTimeout.FindAllStringSubmatch(s.Run, -1)
				if n := strings.Count(s.Run, "go test "); n != len(limits) {
					t.Errorf("%s, job %s, step %q: %d go test, %d with a -timeout", f, name, s.Name, n, len(limits))
				}
				for _, m := range limits {
					d, err := time.ParseDuration(m[1])
					if err != nil || d <= 0 { // 0 is no limit
						t.Errorf("%s, job %s, step %q: -timeout %s, %v", f, name, s.Name, m[1], err)
					}
					later += d
				}
			}
			found = found || built
			if built && (deadline == 0 || time.Duration(deadline+afterBuild)*time.Minute+later >= time.Duration(j.Timeout)*time.Minute) {
				t.Errorf("%s, job %s: KIND_NODE_DEADLINE at minute %d, then go test for %v and %d for the rest; want a deadline set before the build and the sum under the timeout of %d",
					f, name, deadline, later, afterBuild, j.Timeout)
			}
		}
	}
	if !found {
		t.Error("no job runs hack/kind/build-node-image.sh")
	}
}

// A failed TestUpgradeRollback keeps its evidence in a directory that the
// mask checks before its text files are uploaded.
func TestUpgradeEvidence(t *testing.T) {
	const dir = `-evidence="$RUNNER_TEMP/upgrade"`
	var ids, ifs, runs []string
	var paths string
	for _, s := range load(t, "release-upgrade.yml").Jobs["upgrade-kind"].Steps {
		ids, ifs, runs = append(ids, s.ID), append(ifs, s.If), append(runs, s.Run)
		if strings.HasPrefix(s.Uses, "actions/upload-artifact@") {
			paths = fmt.Sprint(s.With["path"])
		}
	}
	n := len(ids)
	if n < 3 || ids[n-3] != "upgrade" || !strings.Contains(runs[n-3], dir) {
		t.Fatalf("release-upgrade.yml: the third step from the end must be the test with id upgrade and %s", dir)
	}
	if ids[n-2] != "mask" || ifs[n-2] != "${{ failure() && steps.upgrade.outcome == 'failure' }}" ||
		!strings.Contains(runs[n-2], `hack/verify-evidence-mask.sh "$RUNNER_TEMP/upgrade"`) {
		t.Errorf("release-upgrade.yml: step %q, if %q, run %q; want the mask of the evidence after a failed test", ids[n-2], ifs[n-2], runs[n-2])
	}
	want := "${{ runner.temp }}/upgrade/**/*.json\n${{ runner.temp }}/upgrade/**/*.log\n${{ runner.temp }}/upgrade/**/*.txt\n"
	if ifs[n-1] != "${{ failure() && steps.mask.outcome == 'success' }}" || paths != want {
		t.Errorf("release-upgrade.yml: upload if %q, path %q; want the text files after the mask passed", ifs[n-1], paths)
	}
}

// upgrade-g3 runs upgrade.sh from the base chosen, names it in the step
// summary and judges the run; the mask passes before the run's files are
// uploaded.
func TestUpgradeG3(t *testing.T) {
	jobs := load(t, "release-upgrade.yml").Jobs
	run := step(t, jobs["upgrade-g3"], "Run upgrade.sh")
	if !strings.Contains(run, `UPGRADE_BASE=$BASE test/e2e/g3/upgrade.sh "$RUNNER_TEMP/upgrade-g3"`) || !strings.Contains(run, `$BASE" | tee -a "$GITHUB_STEP_SUMMARY"`) {
		t.Errorf("upgrade-g3: run %q; want the base commit in the step summary and upgrade.sh from it", run)
	}
	judge := step(t, jobs["upgrade-g3"], "Judge the run")
	if !strings.Contains(judge, `go run ./test/e2e/g3/cmd/judge UPGRADE "$RUNNER_TEMP/upgrade-g3"`) {
		t.Errorf("upgrade-g3: judge step %q; want the UPGRADE judge of the run", judge)
	}
	checkMaskStep(t, step(t, jobs["upgrade-g3"], "Check the evidence mask"), map[string]string{
		"rt/upgrade-g3/base":                 "abc\n",
		"rt/upgrade-g3/bin/prepare":          "binary\n",
		"rt/upgrade-g3/call-upgrade/a.wav":   "audio\n",
		"rt/upgrade-g3/cluster/cluster.json": "{}\n",
		"rt/upgrade-g3/cluster/kubeconfig":   "secret\n",
		"rt/upgrade-g3/marks.tsv":            "m\n",
		"rt/upgrade-g3/metrics-before/n.txt": "m\n",
		"rt/upgrade-g3/verdict.json":         "{}\n",
	}, "./base\n./marks.tsv\n./metrics-before/n.txt\n./verdict.json\n")
	for _, s := range jobs["upgrade-g3"].Steps {
		if strings.HasPrefix(s.Uses, "actions/upload-artifact@") &&
			(!strings.HasSuffix(s.If, "&& steps.mask.outcome == 'success' }}") || s.With["path"] != "${{ runner.temp }}/evidence/") {
			t.Errorf("upgrade-g3: upload if %q, path %q; want the files the mask passed", s.If, s.With["path"])
		}
	}
}

// Each test that make test skips because it needs kind runs in a workflow
// step that selects it by name and requires its PASS line. The lab's tests
// run by hand.
func TestSkippedTestsRunInCI(t *testing.T) {
	b, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`-tags e2e -skip '\^\(([^)]*)\)\$\$'`).FindSubmatch(b)
	if m == nil {
		t.Fatal("no -skip list of the e2e tests in the Makefile")
	}
	var runs []string
	for _, f := range []string{"ci.yml", "e2e-kind.yml", "nightly-kind.yml", "release-upgrade.yml"} {
		for _, j := range load(t, f).Jobs {
			for _, s := range j.Steps {
				runs = append(runs, s.Run)
			}
		}
	}
	for name := range strings.SplitSeq(string(m[1]), "|") {
		if name == "TestD11" || name == "TestD11G2" || name == "TestCoolingBootLab" {
			continue
		}
		named := func(r string) bool {
			return (strings.Contains(r, "-run '^"+name+"$") || strings.Contains(r, `-run "^`+name+"$")) && strings.Contains(r, "--- PASS: "+name)
		}
		if !slices.ContainsFunc(runs, named) {
			t.Errorf("make test skips %s, but no workflow step runs it by name and requires its PASS line", name)
		}
	}
}

// A fork's pull request stays on hosted runners unless it edits the
// workflow, and it runs only after a maintainer approves it.
func TestOwnRunnerJobs(t *testing.T) {
	files, err := filepath.Glob("../../.github/workflows/*.y*ml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflow files: %v", err)
	}
	secret := regexp.MustCompile(`secrets[.[]`)
	// TestWorkflowContract holds the jobs of ci.yml and of the workflows
	// it calls to their runners.
	held := map[string]bool{"ci.yml": true}
	for _, j := range load(t, "ci.yml").Jobs {
		if f, ok := strings.CutPrefix(j.Uses, "./.github/workflows/"); ok {
			held[f] = true
		}
	}
	for _, f := range files {
		name := filepath.Base(f)
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(b)) {
			code, _, _ := strings.Cut(line, "#")
			if strings.Contains(code, "pull_request_target") {
				t.Errorf("%s: pull_request_target runs a fork's pull request without approval; use pull_request", name)
			}
		}
		var wf struct {
			// YAML 1.1 reads the key on as true.
			On   map[string]any `json:"true"`
			Jobs map[string]struct {
				RunsOn      json.RawMessage   `json:"runs-on"`
				If          string            `json:"if"`
				Uses        string            `json:"uses"`
				Permissions map[string]string `json:"permissions"`
			}
		}
		var top struct {
			Permissions json.RawMessage `json:"permissions"`
		}
		if err := errors.Join(yaml.Unmarshal(b, &wf), yaml.Unmarshal(b, &top)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		own := ownWorkflows[name]
		// Also a workflow-level env passes a secret to every job.
		if own != nil && secret.Match(b) {
			t.Errorf("%s reads a secret, and its jobs may run on a self-hosted runner", name)
		}
		// What the whole workflow grants reaches each job that sets no permissions of its own.
		if own != nil {
			var perms map[string]string
			if err := json.Unmarshal(top.Permissions, &perms); err != nil {
				t.Errorf("%s: permissions %s, want a map of read access", name, top.Permissions)
			}
			for scope, access := range perms {
				if access != "read" {
					t.Errorf("%s: permission %s: %s, want read: its jobs may run on a self-hosted runner", name, scope, access)
				}
			}
		}
		// A workflow that ci.yml calls starts only through ci.yml.
		triggers := ownTriggers
		if held[name] {
			triggers = []string{"workflow_call"}
		}
		if own != nil && name != "ci.yml" {
			if len(wf.On) == 0 {
				t.Errorf("%s: no triggers read", name)
			}
			for on := range wf.On {
				if !slices.Contains(triggers, on) {
					t.Errorf("%s: trigger %s, want only %v: its jobs run on our runners", name, on, triggers)
				}
			}
		}
		for job, j := range wf.Jobs {
			_, ok := own[job]
			if !ok {
				if got := string(j.RunsOn); !held[name] && j.Uses == "" && got != strconv.Quote(hosted) {
					t.Errorf("%s, job %s: runs-on %s, want %q: only the jobs of %v may leave the hosted runner", name, job, got, hosted, ownWorkflows)
				}
				continue
			}
			for scope, access := range j.Permissions {
				if access != "read" {
					t.Errorf("%s, job %s: permission %s: %s, want read: the job may run on a self-hosted runner", name, job, scope, access)
				}
			}
		}
	}
}

// A self-hosted runner is kept after a job: sudo there would need no
// password and would change the host for the jobs that follow.
func TestNoSudoOnOwnRunners(t *testing.T) {
	const hostedOnly = "runner.environment == 'github-hosted'"
	for file, own := range ownWorkflows {
		jobs := load(t, file).Jobs
		for name := range own {
			for _, s := range jobs[name].Steps {
				if strings.Contains(s.Run, "sudo") && s.If != hostedOnly {
					t.Errorf("%s, job %s, step %q: sudo with if %q, want %q", file, name, s.Name, s.If, hostedOnly)
				}
			}
		}
	}
	jobs := load(t, "ci.yml").Jobs
	// What the sudo steps made sure of is checked on every runner.
	for _, c := range []struct{ job, step, want string }{
		{"verify", "Check the tools verify-hack uses", "tcpdump"},
		{"verify", "Check unprivileged user namespaces", "unshare --user --map-root-user --pid --net --fork --mount-proc --kill-child ip link set lo up"},
		{"unit", "Check unprivileged user namespaces", "unshare --user --pid --fork --mount-proc --kill-child true"},
		{"unit", "Check unprivileged user namespaces", "unshare --user --map-root-user --net true"},
	} {
		found := false
		for _, s := range jobs[c.job].Steps {
			if s.Name != c.step {
				continue
			}
			found = true
			if s.If != "" || !strings.Contains(s.Run, c.want) {
				t.Errorf("job %s, step %q: if %q, run %q; want no if and %q", c.job, c.step, s.If, s.Run, c.want)
			}
		}
		if !found {
			t.Errorf("job %s: no step %q", c.job, c.step)
		}
	}
	// Ubuntu's AppArmor restricts unprivileged user namespaces on a hosted
	// runner until a step allows them, before the check.
	for _, name := range []string{"verify", "unit"} {
		allowed := false
		for _, s := range jobs[name].Steps {
			if s.Name == "Check unprivileged user namespaces" {
				break
			}
			allowed = allowed || s.If == hostedOnly && strings.Contains(s.Run, "sysctl -w kernel.apparmor_restrict_unprivileged_userns=0")
		}
		if !allowed {
			t.Errorf("job %s: no hosted-only step allows user namespaces before their check", name)
		}
	}
}

// The conditions of the cache steps: a GitHub-hosted runner, a push there,
// and a push there whose cache key has no entry yet.
const (
	onHosted     = "runner.environment == 'github-hosted'"
	pushOnHosted = "github.event_name != 'pull_request' && " + onHosted
	pushMiss     = pushOnHosted + " && steps.go-cache.outputs.cache-hit != 'true'"
)

// A job on a self-hosted runner starts from empty directories and saves
// nothing; only a GitHub-hosted runner restores the caches that pushes to
// main save there. setup-go has a cache of its own unless its cache input
// is false. A key without the commit keeps main's pushes from filling the
// repository's 10 GB of caches with an entry each.
func TestCachesOnHostedOnly(t *testing.T) {
	const hostedPR = "github.event_name == 'pull_request' && " + onHosted
	for name, j := range ciJobs(t) {
		_, own := ownJobs[name]
		for _, s := range j.Steps {
			want := []string{s.If}
			switch {
			case strings.HasPrefix(s.Uses, "actions/cache/restore@"):
				want = []string{onHosted, hostedPR}
			case strings.HasPrefix(s.Uses, "actions/cache/save@"):
				want = []string{pushMiss}
			case strings.HasPrefix(s.Uses, "actions/cache@"):
				want = []string{pushOnHosted}
			}
			if !slices.Contains(want, s.If) {
				t.Errorf("job %s, step %q: if %q, want one of %q", name, s.Name, s.If, want)
			}
			if key, _ := s.With["key"].(string); strings.HasPrefix(s.Uses, "actions/cache") && strings.Contains(key, "github.sha") {
				t.Errorf("job %s, step %q: key %q names the commit", name, s.Name, key)
			}
			if own && strings.HasPrefix(s.Uses, "actions/setup-go@") && s.With["cache"] != false {
				t.Errorf("job %s: setup-go with cache %#v, want false", name, s.With["cache"])
			}
		}
	}
}

// Go and golangci-lint delete the cache entries a build leaves unused for 5
// days, and a restored entry keeps the time of its save, so a job marks its
// restored caches as trimmed right after it downloads the modules, before
// its first build.
func TestRestoredCachesKept(t *testing.T) {
	for name, j := range ciJobs(t) {
		var dirs []string
		restored, download, kept := -1, -1, -1
		for i, s := range j.Steps {
			switch {
			case strings.HasPrefix(s.Run, "hack/go-mod-download.sh") && download < 0:
				download = i
			case strings.HasPrefix(s.Uses, "actions/cache@") || strings.HasPrefix(s.Uses, "actions/cache/restore@"):
				restored = i
				for _, d := range buildCaches(s.With["path"]) {
					if !slices.Contains(dirs, d) {
						dirs = append(dirs, d)
					}
				}
			case s.Name == "Keep the restored caches":
				kept = i
				want := "for d in " + strings.Join(dirs, " ") + `; do mkdir -p "$d" && date +%s >"$d/trim.txt"; done`
				if s.If != "runner.environment == 'github-hosted'" || s.Run != want {
					t.Errorf("job %s, step %q: if %q, run %q; want the hosted runner and %q", name, s.Name, s.If, s.Run, want)
				}
			}
		}
		if restored >= 0 && (download < restored || kept != download+1) {
			t.Errorf("job %s: restores its caches at step %d, downloads the modules at step %d and keeps the caches at step %d; want them in that order, the last two together", name, restored, download, kept)
		}
	}
}

// unit saves its cache before make test, which can run into the job's
// timeout and cancel a save in a post step. The compile and the prune come
// right before the save, under its condition, with the restore's key and
// paths.
func TestUnitSavesBeforeTests(t *testing.T) {
	const compile = "go list -export -test -deps -race ./... >/dev/null"
	steps := load(t, "ci.yml").Jobs["unit"].Steps
	save, tests := -1, -1
	for i, s := range steps {
		switch {
		case strings.HasPrefix(s.Uses, "actions/cache@"):
			t.Errorf("unit, step %q: actions/cache saves after make test; use actions/cache/restore and actions/cache/save", s.Name)
		case strings.HasPrefix(s.Uses, "actions/cache/save@"):
			save = i
		case s.Name == "Run make test":
			tests = i
		}
	}
	if save < 2 || save > tests {
		t.Fatalf("unit: the cache saved at step %d, make test at step %d; want a save before make test", save, tests)
	}
	s, c := steps[save], steps[save-2]
	if c.Run != compile || c.If != s.If {
		t.Errorf("unit: the step before the prune runs %q if %q; want %q if %q", c.Run, c.If, compile, s.If)
	}
	if want := "${{ steps.go-cache.outputs.cache-primary-key }}"; s.With["key"] != want {
		t.Errorf("unit: the save's key %q, want %q", s.With["key"], want)
	}
	// Restored on a push too, or the save gets no key and skips.
	restored := false
	for _, r := range steps {
		if r.ID != "go-cache" {
			continue
		}
		restored = true
		if r.If != onHosted || r.With["path"] != s.With["path"] {
			t.Errorf("unit: the restore if %q, path %q; want %q and the save's path %q", r.If, r.With["path"], onHosted, s.With["path"])
		}
	}
	if !restored {
		t.Error("unit: no step has id go-cache")
	}
}

// A job deletes the build cache files that it did not use right before it saves
// a new entry, so the entry leaves out the builds of an older go.sum. A file
// that it used is up to 60 minutes older than the job.
func TestNewEntriesPruned(t *testing.T) {
	for name, j := range ciJobs(t) {
		for i, s := range j.Steps {
			// actions/cache saves after the job's last step.
			at := len(j.Steps) - 1
			switch {
			case strings.HasPrefix(s.Uses, "actions/cache/save@"):
				at = i - 1
			case !strings.HasPrefix(s.Uses, "actions/cache@"):
				continue
			case s.ID != "go-cache":
				t.Errorf("job %s, step %q: id %q, want go-cache for the prune's condition", name, s.Name, s.ID)
			}
			p := j.Steps[max(at, 0)]
			want := fmt.Sprintf("find %s -type f -name '*-[ad]' -mmin +%d -delete", strings.Join(buildCaches(s.With["path"]), " "), max(90, 60+j.Timeout))
			if at < 0 || p.Name != "Prune the build caches" || p.If != pushMiss || p.Run != want {
				t.Errorf("job %s: the step before the save of %q is %q if %q, run %q; want the prune if %q, run %q", name, s.Name, p.Name, p.If, p.Run, pushMiss, want)
			}
		}
	}
}

// buildCaches returns the directories of a cache step's path but the module
// cache.
func buildCaches(path any) []string {
	p, _ := path.(string)
	return slices.DeleteFunc(strings.Fields(p), func(d string) bool { return d == "~/go/pkg/mod" })
}

// unit reuses no test result from the cache its runner starts with.
func TestUnitClearsTestResults(t *testing.T) {
	for _, s := range load(t, "ci.yml").Jobs["unit"].Steps {
		if s.Name == "Run make test" {
			break
		}
		if strings.Contains(s.Run, "go clean -testcache") && s.If == "" {
			return
		}
	}
	t.Error("unit: no step without an if runs go clean -testcache before make test")
}

var goRunTool = regexp.MustCompile(`go run (\S+@\S+)`)

// A tool that a job runs with go run PACKAGE@VERSION is downloaded first by
// hack/go-mod-download.sh, which retries a reset download; go run does not.
func TestToolsDownloadedFirst(t *testing.T) {
	for name, j := range ciJobs(t) {
		var fetched []string
		for _, s := range j.Steps {
			for _, m := range goRunTool.FindAllStringSubmatch(s.Run, -1) {
				if !slices.Contains(fetched, m[1]) {
					t.Errorf("job %s: go run %s; add a step before it that runs hack/go-mod-download.sh %s", name, m[1], m[1])
				}
			}
			if args, ok := strings.CutPrefix(s.Run, "hack/go-mod-download.sh "); ok {
				fetched = append(fetched, strings.Fields(args)...)
			}
		}
	}
}

// A job's first run step after setup-go downloads the modules with
// hack/go-mod-download.sh, which retries a reset download, under the
// same condition as setup-go.
func TestModulesDownloadedFirst(t *testing.T) {
	for name, j := range load(t, "ci.yml").Jobs {
		setup := -1
		for i, s := range j.Steps {
			if strings.HasPrefix(s.Uses, "actions/setup-go@") {
				setup = i
			}
			if setup < 0 || s.Run == "" {
				continue
			}
			if !strings.HasPrefix(s.Run, "hack/go-mod-download.sh") || s.If != j.Steps[setup].If {
				t.Errorf("job %s: the first step after setup-go is %q if %q, want hack/go-mod-download.sh if %q", name, s.Name, s.If, j.Steps[setup].If)
			}
			break
		}
	}
}

// curl --retry alone does not retry the 403 that GitHub's downloads
// sometimes return, and its default waits of 1, 2 and 4 s were too short
// for it in three runs (#2924). A POST goes without --retry-all-errors: a
// 4xx there means the request is wrong.
func TestCurlRetriesAllErrors(t *testing.T) {
	for name, j := range ciJobs(t) {
		for _, s := range j.Steps {
			for line := range strings.Lines(strings.ReplaceAll(s.Run, "\\\n", " ")) {
				if !strings.Contains(line, "curl ") || !strings.Contains(line, "--retry ") || strings.Contains(line, "--data") {
					continue
				}
				for _, flag := range []string{"--retry-all-errors", "--retry-delay 10"} {
					if !strings.Contains(strings.TrimSpace(line)+" ", flag+" ") {
						t.Errorf("job %s: add %s to %s", name, flag, strings.TrimSpace(line))
					}
				}
			}
		}
	}
}

var commitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Every workflow takes an action at one commit, and kind from one download
// with its checksum, so that a bump in ci.yml cannot leave another behind.
func TestPinsMatchCI(t *testing.T) {
	files, err := filepath.Glob("../../.github/workflows/*.yml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflow files: %v", err)
	}
	pins := map[string][]string{}
	kinds := map[string][]string{}
	for _, f := range files {
		name := filepath.Base(f)
		for jn, j := range load(t, name).Jobs {
			for _, s := range j.Steps {
				where := name + ", job " + jn
				if action, ref, ok := strings.Cut(s.Uses, "@"); ok {
					if !commitSHA.MatchString(ref) {
						t.Errorf("%s: %s, want a commit SHA", where, s.Uses)
					}
					// actions/cache/restore is a path in actions/cache.
					owner, repo, _ := strings.Cut(action, "/")
					repo, _, _ = strings.Cut(repo, "/")
					if r := owner + "/" + repo; !slices.Contains(pins[r], ref) {
						pins[r] = append(pins[r], ref)
					}
				}
				if strings.Contains(s.Run, "kubernetes-sigs/kind/releases/download/") {
					kinds[s.Run] = append(kinds[s.Run], where)
				}
			}
		}
	}
	for repo, refs := range pins {
		if len(refs) > 1 {
			t.Errorf("actions of %s at %d commits %v, want one", repo, len(refs), refs)
		}
	}
	if len(kinds) != 1 {
		t.Errorf("kind installed by %d different steps, want one: %v", len(kinds), slices.Collect(maps.Values(kinds)))
	}
}

// changedAreas returns the outputs, NAME=VALUE, of the changes step for a pull
// request that changes only FILE, or whose diff git cannot list if FILE is empty.
func changedAreas(t *testing.T, file string) []string {
	filter := step(t, load(t, "ci.yml").Jobs["changes"], "Detect changed areas")
	// git gives the filter a diff of FILE alone.
	const git = `git() {
  case $1 in
    merge-base) echo base ;;
    -c) [[ -n $FILE ]] && printf '%s\0' "$FILE" ;;
    *) echo "unexpected git $*" >&2; return 1 ;;
  esac
}
`
	dir := t.TempDir()
	event := filepath.Join(dir, "event.json")
	if err := os.WriteFile(event, []byte(`{"pull_request":{"number":1}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "output")
	cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", git+filter)
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "GITHUB_EVENT_NAME=pull_request", "GITHUB_EVENT_PATH="+event, "GH_TOKEN=",
		"DEFAULT_BRANCH=main", "RUNNER_TEMP="+dir, "GITHUB_OUTPUT="+output, "FILE="+file)
	out, err := cmd.CombinedOutput()
	want := "1 changed files"
	if file == "" {
		want = "cannot list the changed files"
	}
	if err != nil || !strings.Contains(string(out), want) {
		t.Fatalf("%s: the filter did not read a one-file diff: %v; output: %s", file, err, out)
	}
	got, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(string(got), "\n")
}

// A script that a job runs starts that job when a pull request changes
// only that script.
func TestImageScriptPaths(t *testing.T) {
	tests := []struct {
		file string
		want []string
	}{
		{file: "hack/pull-image.sh", want: []string{"media", "rollback", "smoke"}},
		{file: "hack/scan-images.sh", want: []string{"images", "image-names=dra-voip-node voip-controller voip-relay voip-kamailio-executor"}},
		{file: ".trivyignore.yaml", want: []string{"images", "image-names=dra-voip-node voip-controller voip-relay voip-kamailio-executor"}},
		{file: "hack/build-inputs_test.sh", want: []string{"images", "media", "rollback", "smoke"}},
		{file: "images/nft-helper/Containerfile", want: []string{"images", "smoke", "image-names=nft-helper"}},
		{file: "images/pjsua/Containerfile", want: []string{"images", "rollback", "smoke", "image-names=pjsua pjsua-dtls"}},
		{file: "test/media/cmd/nftclock/main.go", want: []string{"images", "image-names=nft-helper"}},
		{file: "hack/nftclock_container_test.sh", want: []string{"images", "image-names=nft-helper"}},
		{file: "test/e2e/g2/load/uac.xml", want: []string{"images", "image-names=sipp"}},
		{file: "test/e2e/g2/load/load_test.sh", want: []string{"images", "image-names=sipp"}},
	}
	for _, tc := range tests {
		got := changedAreas(t, tc.file)
		for _, k := range tc.want {
			if !strings.Contains(k, "=") {
				k += "=true"
			}
			if !slices.Contains(got, k) {
				t.Errorf("%s: want %s, got:\n%s", tc.file, k, strings.Join(got, "\n"))
			}
		}
	}
}

// kindFiles are files that e2e-kind.yml, or a script or Go program it runs,
// builds, runs or reads.
var kindFiles = []string{
	".github/workflows/ci.yml", ".github/workflows/e2e-kind.yml", "Makefile", "go.mod", "go.sum",
	// Built into g0run, and run by the images' build.
	"test/media/kamailiocfg/kamailiocfg.go", "hack/build-inputs_test.sh",
	"hack/build-images.sh", "hack/ci-stack.sh", "hack/ci-superseded.sh", "hack/fetch-helm.sh", "hack/go-mod-download.sh", "hack/keep.sh", "hack/pull-image.sh",
	"hack/demo/demo.sh", "hack/demo/failures.sh", "hack/demo/inventory/inventory.go", "hack/demo/manifests/main.go", "hack/demo/prepare/main.go",
	"hack/kind/build-node-image.sh", "hack/kind/cluster.sh", "hack/kind/cluster.yaml", "hack/kind/kept-images.sh",
	"hack/kind/nft.sh", "hack/kind/nftrules/main.go", "hack/kind/pod-security.yaml",
	"images/dra-voip-node/Containerfile", "images/pjsua/Containerfile", "images/rtpengine/Containerfile",
	"images/voip-controller/Containerfile", "images/voip-kamailio-executor/Containerfile", "images/voip-relay/Containerfile",
	"deployments/helm/dra-voip/values.yaml", "deployments/helm/dra-voip/templates/daemonset.yaml", "deployments/helm/dra-voip/crds/relays.yaml",
	"cmd/dra-voip-node/main.go", "cmd/dra-voip-plan/main.go", "cmd/voip-controller/main.go", "cmd/voip-relay/main.go",
	"cmd/voip-kamailio-executor/main.go", "test/e2e/g2/lib.sh", "test/e2e/g2/gatefault-image.sh", "test/e2e/g2/cmd/path/main.go",
	"internal/node/node.go", "internal/state/validate.go", "pkg/endpoint/collision.go",
	"test/e2e/g1/k01_test.go", "test/e2e/g1/d01.go", "test/e2e/g1/testdata/k01-rev-add-4-added.json", "test/e2e/g1/cmd/observer/main.go",
	"test/e2e/kind/cluster.go", "test/media/cmd/g0run/main.go", "test/e2e/g2/path.go",
	// Built into g0run.
	"config/kamailio/g0.cfg", "config/kamailio/g2.cfg", "test/media/runjson/run-v10.schema.json",
	"test/media/oracle/approved/d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae.json",
}

// Every output but image-names is true when the changed files are not known.
func TestUnknownChanges(t *testing.T) {
	for _, l := range changedAreas(t, "") {
		if name, v, ok := strings.Cut(l, "="); ok && v != "true" && name != "image-names" {
			t.Errorf("%s: want true", l)
		}
	}
}

// The kind jobs run for a pull request that changes a file they use, or one
// that no rule names, but not for the files that the rules leave out.
func TestKindPaths(t *testing.T) {
	tests := map[string][]string{
		// A module file there would take the directory out of the repository's module.
		"true": append([]string{"test/e2e/g2/go.mod", "test/media/runjson/testdata/go.mod", "go.work", "test/e2e/g2/go.work", "newdir/x.sh", "newdir/testdata/x", "test/e2e/g1/newdir/x.sh"}, kindFiles...),
		"false": {
			"internal/node/node_test.go", "cmd/voip-relay/main_test.go", "hack/demo/manifests/main_test.go", "test/e2e/kind/pool_test.go",
			"test/e2e/g2/load/cmd/offers/main.go", "test/e2e/g2/path.sh", "test/e2e/g2/x04/x04lab.sh", "test/e2e/g2/testdata/x.json", "test/e2e/g2/m04/testdata/x.json",
			"test/e2e/g3/run.go", "test/e2e/g3/d08lab.sh", "test/e2e/g3/f02-binder.yaml", "test/e2e/g3/testdata/x.json", "test/e2e/g3/cmd/run/testdata/x.json",
			"test/media/runjson/testdata/x.json", "test/media/capture/testdata/fuzz/FuzzReadUDP/x",
			"hack/ci-deps_test.sh", "hack/demo/demo_test.sh", "hack/kind/cluster_test.sh",
			"docs/lab.md", "docs/cases/g1.md", "hack/lab/up.sh",
		},
	}
	for want, files := range tests {
		for _, f := range files {
			if got := changedAreas(t, f); !slices.Contains(got, "kind="+want) {
				t.Errorf("%s: want kind=%s, got:\n%s", f, want, strings.Join(got, "\n"))
			}
		}
	}
}

// The kind jobs also run for a change to a file or package in these
// directories that e2e-kind.yml, cluster.go or test/e2e/g1 names, or a script
// that these name.
func TestKindFiles(t *testing.T) {
	list, err := os.ReadFile("../../hack/ci-deps/kind.txt")
	if err != nil {
		t.Fatal(err)
	}
	dirs := strings.Split(string(list), "\n")
	g1, err := filepath.Glob("../../test/e2e/g1/*.go")
	if err != nil {
		t.Fatal(err)
	}
	files := slices.Clone(kindFiles)
	for _, f := range g1 {
		files = append(files, strings.TrimPrefix(f, "../../"))
	}
	named := regexp.MustCompile(`\b(cmd|config|deployments|hack|images|test)/[\w./-]*\w`)
	for i := 0; i < len(files); i++ { // files grows
		f := files[i]
		b, err := os.ReadFile("../../" + f)
		if err != nil {
			t.Error(err)
		}
		if !strings.HasSuffix(f, ".sh") && f != ".github/workflows/e2e-kind.yml" && f != "test/e2e/kind/cluster.go" && !slices.Contains(g1, "../../"+f) {
			continue
		}
		for line := range strings.Lines(string(b)) {
			// An import is in kind.txt through go list.
			if l := strings.TrimSpace(line); strings.HasPrefix(l, "#") || strings.HasPrefix(l, "//") || strings.Contains(l, "github.com/thc1006/dra-voip/") {
				continue
			}
			for _, m := range named.FindAllString(line, -1) {
				fi, err := os.Stat("../../" + m)
				if err != nil || slices.Contains(files, m) {
					continue
				}
				if !fi.IsDir() {
					files = append(files, m)
					if !slices.Contains(changedAreas(t, m), "kind=true") {
						t.Errorf("%s names %s, but a change to it does not run the kind jobs", f, m)
					}
				}
				src, _ := filepath.Glob("../../" + m + "/*.go")
				if slices.ContainsFunc(src, func(f string) bool { return !strings.HasSuffix(f, "_test.go") }) && !slices.Contains(dirs, m) {
					t.Errorf("%s names the package %s, which is not in hack/ci-deps/kind.txt", f, m)
				}
			}
		}
	}
}

// The G2 path check runs when the kind jobs do, and for its own files.
func TestG2PathPaths(t *testing.T) {
	for f, want := range map[string]string{
		"internal/node/node.go": "true", "test/e2e/g2/path.sh": "true", "test/e2e/g2/lib.sh": "true", "test/e2e/g2/cmd/path/main.go": "true",
		"test/e2e/g2/k05.sh": "false", "docs/lab.md": "false",
	} {
		if got := changedAreas(t, f); !slices.Contains(got, "g2-path="+want) {
			t.Errorf("%s: want g2-path=%s, got:\n%s", f, want, strings.Join(got, "\n"))
		}
	}
}

// The images job tests nftclock against nft in nft-helper whenever it
// builds that image, after a hosted runner loads the two modules the test
// needs and does not load itself, and a failed test fails the job.
func TestNFTClockStep(t *testing.T) {
	const modulesStep, test = "Load the modules nftclock's test needs", "Test nftclock against nft"
	j := load(t, "ci.yml").Jobs["images"]
	order := map[string]int{}
	for i, s := range j.Steps {
		order[s.Name] = i
		if s.Name == test && (s.If != "" || s.ContinueOnError || s.Env["IMAGE_NAMES"] != "${{ needs.changes.outputs.image-names }}") {
			t.Errorf("step %q: if %q, continue-on-error %v, IMAGE_NAMES %q; want none, false and the changes job's image-names", test, s.If, s.ContinueOnError, s.Env["IMAGE_NAMES"])
		}
	}
	// TestNoSudoOnOwnRunners keeps the module step to hosted runners.
	modules := step(t, j, modulesStep)
	for _, want := range []string{"sudo modprobe -a nf_tables nft_numgen", `"linux-modules-extra-$(uname -r)"`} {
		if !strings.Contains(modules, want) {
			t.Errorf("the module step runs %q, want it to run %q", modules, want)
		}
	}
	if order[modulesStep] > order[test] {
		t.Errorf("step %q comes after %q", modulesStep, test)
	}
	run := step(t, j, test)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "make"), []byte("#!/bin/sh\necho \"$*\" >>\"$MAKE_LOG\"\nexit \"$MAKE_RC\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		names, rc, made string
		pass            bool
	}{
		{names: "all", rc: "0", made: "test-nftclock\n", pass: true},
		{names: "pjsua nft-helper", rc: "0", made: "test-nftclock\n", pass: true},
		{names: "nft-helper", rc: "1", made: "test-nftclock\n"},
		{names: "pjsua", rc: "1", pass: true},
		{names: "", rc: "1", pass: true},
	} {
		log := filepath.Join(t.TempDir(), "make.log")
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", run)
		cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"IMAGE_NAMES="+tc.names, "MAKE_LOG="+log, "MAKE_RC="+tc.rc)
		out, err := cmd.CombinedOutput()
		made, _ := os.ReadFile(log)
		if string(made) != tc.made || (err == nil) != tc.pass {
			t.Errorf("images %q, make exit %s: make ran %q and the step passed %v; want %q and %v: %s", tc.names, tc.rc, made, err == nil, tc.made, tc.pass, out)
		}
	}
}

// The ingress step takes a skip for a missing nf_conntrack_netlink on a
// self-hosted runner only, and warns of it.
func TestIngressStep(t *testing.T) {
	const name = "Check that a port range moves at the ingress"
	j := load(t, "ci.yml").Jobs["unit"]
	for _, s := range j.Steps {
		if s.Name == name && (s.If != "steps.superseded.outputs.superseded != 'true'" || s.ContinueOnError) {
			t.Errorf("step %q: if %q, continue-on-error %v; want it on every runner", name, s.If, s.ContinueOnError)
		}
	}
	run := step(t, j, name)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte("#!/bin/sh\nprintf '%s' \"$GO_OUT\"\nexit \"$GO_RC\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	const (
		passed    = "--- PASS: TestIngressInNetns (0.01s)\nPASS\n"
		skipped   = "--- SKIP: TestIngressInNetns (0.00s)\nPASS\n"
		noNetlink = "    ingress_linux_test.go:56: precondition/kernel-module: nf_conntrack_netlink not loaded\n"
	)
	for _, tc := range []struct {
		runner, out, rc string
		pass, warn      bool
	}{
		{runner: "github-hosted", out: passed, rc: "0", pass: true},
		{runner: "self-hosted", out: passed, rc: "0", pass: true},
		{runner: "github-hosted", out: noNetlink + skipped, rc: "0"},
		{runner: "self-hosted", out: noNetlink + skipped, rc: "0", pass: true, warn: true},
		{runner: "self-hosted", out: noNetlink + skipped, rc: "1"},
		{runner: "self-hosted", out: skipped, rc: "0"},
		{runner: "self-hosted", out: noNetlink + "PASS\n", rc: "0"},
		{runner: "self-hosted", out: passed, rc: "1"},
	} {
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", run)
		cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"RUNNER_ENVIRONMENT="+tc.runner, "GO_OUT="+tc.out, "GO_RC="+tc.rc)
		out, err := cmd.CombinedOutput()
		if (err == nil) != tc.pass || strings.Contains(string(out), "::warning::") != tc.warn {
			t.Errorf("%s, go exit %s: passed %v, want %v and a warning %v:\n%s", tc.runner, tc.rc, err == nil, tc.pass, tc.warn, out)
		}
	}
}

// A failed make test names its failed tests and packages, each once, and
// the marks of a race, a timeout, a full disk, a kill or files a test left
// behind, on the run's page, and keeps make's exit status.
func TestUnitFailureSummary(t *testing.T) {
	run := step(t, load(t, "ci.yml").Jobs["unit"], "Run make test")
	tests := []struct {
		name, log string
		rc        int
		want      []string
	}{
		{
			name: "failed tests",
			log: "--- FAIL: TestA (0.00s)\n    --- FAIL: TestA/sub (0.00s)\n--- FAIL: TestB (0.01s)\n" +
				"WARNING: DATA RACE\nFAIL\tgithub.com/thc1006/dra-voip/internal/node\t1.2s\n",
			rc: 2,
			want: []string{
				"::error::failed tests: TestA TestB",
				"::error::failed packages: github.com/thc1006/dra-voip/internal/node",
				"::error::log marks: WARNING: DATA RACE",
			},
		},
		{
			name: "repeats, other modules and the other marks",
			log: "--- FAIL: TestA (0.00s)\n--- FAIL: TestA (0.00s)\npanic: test timed out after 10m0s\n" +
				"FAIL\tgithub.com/thc1006/dra-voip/internal/node\t600.1s\nFAIL\tgithub.com/thc1006/dra-voip/internal/node\t1.1s\n" +
				"FAIL\tgithub.com/thc1006/dra-voip-x/y\t0.1s\nFAIL\texample.com/github.com/thc1006/dra-voip/y\t0.1s\n" +
				"write a: no space left on device\nwrite b: no space left on device\nsignal: killed\n" +
				"fresh-tmp.sh: go test -race ./... left these in its temporary directory:\n",
			rc: 2,
			want: []string{
				"::error::failed tests: TestA",
				"::error::failed packages: github.com/thc1006/dra-voip/internal/node",
				"::error::log marks: panic: test timed out, no space left on device, signal: killed, left these in its temporary directory",
			},
		},
		{
			name: "a build error",
			log:  "internal/node/x.go:1:1: expected 'package'\nFAIL\tgithub.com/thc1006/dra-voip/internal/node [setup failed]\n",
			rc:   2,
			want: []string{"::error::failed packages: github.com/thc1006/dra-voip/internal/node"},
		},
		{
			name: "no test or package",
			log:  "make: *** [Makefile:38: test] Killed\n",
			rc:   137,
			want: []string{"::error::make test failed without a failed test or package; see its log"},
		},
		{name: "passed", log: "ok\tgithub.com/thc1006/dra-voip/internal/node\t1.2s\n"},
	}
	for _, tc := range tests {
		dir := t.TempDir()
		fake := fmt.Sprintf("#!/bin/sh\ncat <<'EOF'\n%sEOF\nexit %d\n", tc.log, tc.rc)
		if err := os.WriteFile(filepath.Join(dir, "make"), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", run)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "RUNNER_TEMP="+dir)
		out, err := cmd.CombinedOutput()
		if rc := cmd.ProcessState.ExitCode(); rc != tc.rc {
			t.Errorf("%s: exit status %d (%v), want %d", tc.name, rc, err, tc.rc)
		}
		var got []string
		for line := range strings.Lines(string(out)) {
			if strings.HasPrefix(line, "::error::") {
				got = append(got, strings.TrimSuffix(line, "\n"))
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: annotations %q, want %q", tc.name, got, tc.want)
		}
	}
}

// step returns the run script of j's step called name.
func step(t *testing.T, j job, name string) string {
	t.Helper()
	for _, s := range j.Steps {
		if s.Name == name {
			return s.Run
		}
	}
	t.Fatalf("no step %q", name)
	return ""
}

// g2-path-check runs by hand or from another workflow, refuses a seed and cases
// before the long builds, and deletes its clusters also after a failed or
// canceled run.
func TestG2PathCheck(t *testing.T) {
	const name = "g2-path-check.yml"
	b, err := os.ReadFile("../../.github/workflows/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var top struct {
		// YAML 1.1, which sigs.k8s.io/yaml reads, takes the key on for true.
		On map[string]json.RawMessage `json:"true"`
	}
	if err := yaml.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	if got, want := slices.Sorted(maps.Keys(top.On)), []string{"workflow_call", "workflow_dispatch"}; !slices.Equal(got, want) {
		t.Errorf("%s: triggers %q, want %q", name, got, want)
	}
	j := load(t, name).Jobs["path"]
	if want := map[string]string{"contents": "read"}; !maps.Equal(j.Permissions, want) {
		t.Errorf("%s: permissions %v, want %v", name, j.Permissions, want)
	}

	check := step(t, j, "Check the inputs and the image store")
	const classic, containerd = "[[Backing Filesystem extfs]]", "[[driver-type io.containerd.snapshotter.v1]]"
	for _, tc := range []struct {
		seed, cases, store string
		pass               bool
	}{
		{"1", "path control", classic, true},
		{"999999999", "m04/m04", classic, true},
		{"0", "path", classic, false},
		{"1000000000", "path", classic, false},
		{"7 ", "path", classic, false},
		{"7;true", "path", classic, false},
		{"7", "", classic, false},
		{"7", "path;true", classic, false},
		{"7", "../path", classic, false},
		{"20261216", "path", containerd, false},
		{"20261216", "path", "", false}, // docker info fails
	} {
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", "docker() { [[ -n $STORE ]] && echo \"$STORE\"; }\n"+check)
		cmd.Env = append(os.Environ(), "DEMO_SEED="+tc.seed, "CASES="+tc.cases, "STORE="+tc.store)
		if out, err := cmd.CombinedOutput(); (err == nil) != tc.pass {
			t.Errorf("seed %q, cases %q, store %q: check passed %v, want %v; output: %s", tc.seed, tc.cases, tc.store, err == nil, tc.pass, out)
		}
	}

	const cleanup, record = "Delete the clusters", "${{ runner.temp }}/${{ env.CLUSTER }}/record/"
	const evidence, masked = "${{ runner.temp }}/${{ env.CLUSTER }}/evidence/", "${{ failure() && steps.mask.outcome == 'success' }}"
	for _, s := range j.Steps {
		if s.Name == cleanup && s.If != "always() && steps.warm.outcome != 'skipped'" {
			t.Errorf("step %q: if %q, want always() && steps.warm.outcome != 'skipped'", cleanup, s.If)
		}
		// The run directories hold the kubeconfig and the call's recordings.
		if strings.HasPrefix(s.Uses, "actions/upload-artifact@") && s.With["path"] != record && (s.With["path"] != evidence || s.If != masked) {
			t.Errorf("step %q uploads %v if %q, want %s, or %s if %s", s.Name, s.With["path"], s.If, record, evidence, masked)
		}
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "hack/kind"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The first delete fails; the others must still run.
	fake := "#!/bin/bash\necho \"$*\" >>\"$LOG\"\n[[ $2 != *-warm ]]\n"
	if err := os.WriteFile(filepath.Join(dir, "hack/kind/cluster.sh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "log")
	cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", step(t, j, cleanup))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "RUNNER_TEMP=/rt", "CLUSTER=dravoip-g1-p7-1", "CASES=path m04/m04", "LOG="+log)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("step %q passed after a failed delete; output: %s", cleanup, out)
	}
	got, _ := os.ReadFile(log)
	want := "delete dravoip-g1-p7-1-warm /rt/dravoip-g1-p7-1/warm/cluster\ndelete dravoip-g1-p7-1-path /rt/dravoip-g1-p7-1/path/cluster\n" +
		"delete dravoip-g1-p7-1-m04 /rt/dravoip-g1-p7-1/m04/cluster\n"
	if string(got) != want {
		t.Errorf("step %q ran:\n%s\nwant:\n%s", cleanup, got, want)
	}
}

// The cases decide the job: unlike the warm-up, their step fails when a script
// does, after it has run each and recorded its exit.
func TestG2PathCases(t *testing.T) {
	const name = "Run the cases"
	j := load(t, "g2-path-check.yml").Jobs["path"]
	for _, s := range j.Steps {
		if s.Name == name && s.ContinueOnError {
			t.Errorf("step %q: continue-on-error, want the job to fail with it", name)
		}
	}
	run := step(t, j, name)
	for _, rc := range []int{0, 3} {
		dir := t.TempDir()
		work, scripts := filepath.Join(dir, "rt/c"), filepath.Join(dir, "test/e2e/g2")
		fake := "#!/bin/bash\necho 'demo: the call'\n[[ $0 != */path.sh ]] || exit \"$RC\"\n"
		if err := errors.Join(os.MkdirAll(work, 0o755), os.MkdirAll(filepath.Join(scripts, "m04"), 0o755),
			os.WriteFile(filepath.Join(scripts, "path.sh"), []byte(fake), 0o755), os.WriteFile(filepath.Join(scripts, "m04/m04.sh"), []byte(fake), 0o755)); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", run)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "RUNNER_TEMP="+filepath.Join(dir, "rt"), "CLUSTER=c", "CASES=path m04/m04", "RC="+strconv.Itoa(rc))
		out, _ := cmd.CombinedOutput()
		if got := cmd.ProcessState.ExitCode(); (got == 0) != (rc == 0) {
			t.Errorf("path.sh exit %d: step exit %d; output: %s", rc, got, out)
		}
		exits, _ := os.ReadFile(filepath.Join(work, "exits.txt"))
		if want := fmt.Sprintf(`^path exit %d after \d+ s\nm04 exit 0 after \d+ s\n$`, rc); !regexp.MustCompile(want).Match(exits) {
			t.Errorf("path.sh exit %d: exits.txt %q, want %s", rc, exits, want)
		}
	}
}

// A pull request runs path, and every night the other kind cases run. A name
// in nightly-kind.yml that is no script would fail only after the merge.
func TestG2PathLists(t *testing.T) {
	for file, tc := range map[string]struct{ job, cases string }{
		"ci.yml":           {"g2-path", "path"},
		"nightly-kind.yml": {"g2", "control forcestop fencewait activedrain transfer m04/m04"},
	} {
		got, _ := load(t, file).Jobs[tc.job].With["cases"].(string)
		if got != tc.cases {
			t.Errorf("%s: job %s runs cases %q, want %q", file, tc.job, got, tc.cases)
		}
		for _, c := range strings.Fields(got) {
			if fi, err := os.Stat("../e2e/g2/" + c + ".sh"); err != nil || fi.Mode()&0o111 == 0 {
				t.Errorf("%s: case %q is no script in test/e2e/g2: %v", file, c, err)
			}
		}
	}
}

// Every night path also runs on the oldest Kubernetes the chart allows, whose
// node image g2-path-check pulls and records where the demo looks for it.
func TestG2FloorNode(t *testing.T) {
	floor := load(t, "nightly-kind.yml").Jobs["g2-floor"]
	node, _ := floor.With["node"].(string)
	if pinned := floorNode(t); floor.Uses != "./.github/workflows/g2-path-check.yml" || floor.With["cases"] != "path" || !pinned.MatchString(node) {
		t.Errorf("g2-floor: uses %q with %v, want g2-path-check.yml, case path and a node image matching %s", floor.Uses, floor.With, pinned)
	}
	j := load(t, "g2-path-check.yml").Jobs["path"]
	const build, pull = "Build the kind node image", "Pull the kind node image"
	ifs := map[string]string{}
	for _, s := range j.Steps {
		ifs[s.Name] = s.If
		if s.Name == pull && s.Env["NODE"] != "${{ inputs.node }}" {
			t.Errorf("step %q: NODE %q, want the input node", pull, s.Env["NODE"])
		}
		// A night's two calls share a run, whose artifact names are unique.
		if name, _ := s.With["name"].(string); strings.HasPrefix(s.Uses, "actions/upload-artifact@") &&
			!strings.HasPrefix(name, "g2-path${{ inputs.node && '-floor' }}-") {
			t.Errorf("step %q uploads %q, the same name with and without a node", s.Name, name)
		}
	}
	if ifs[build] != "${{ !inputs.node }}" || ifs[pull] != "inputs.node" {
		t.Errorf("step %q if %q, step %q if %q; want one of them for each value of node", build, ifs[build], pull, ifs[pull])
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "hack"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hack/pull-image.sh"), []byte("#!/bin/bash\n[[ \"$*\" == \"docker $NODE\" ]]\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", "docker() { echo sha256:ab12; }\n"+step(t, j, pull))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "NODE="+node)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("step %q: %v; output: %s", pull, err, out)
	}
	var got struct{ Image, ImageID string }
	b, err := os.ReadFile(filepath.Join(dir, "_output/kind-node/node-image.json"))
	if err := errors.Join(err, json.Unmarshal(b, &got)); err != nil || got.Image != node || got.ImageID != "ab12" {
		t.Errorf("node-image.json %s (%v), want image %s and imageID ab12", b, err, node)
	}
}

// A failed job uploads the text files of its cases' directories, and only
// when the evidence mask passes on exactly those files.
func TestG2PathEvidence(t *testing.T) {
	const name = "Check the evidence mask"
	j := load(t, "g2-path-check.yml").Jobs["path"]
	for _, s := range j.Steps {
		if want := "${{ failure() && steps.run.outcome == 'failure' }}"; s.Name == name && s.If != want {
			t.Errorf("step %q: if %q, want %q", name, s.If, want)
		}
	}
	checkMaskStep(t, step(t, j, name), map[string]string{
		"rt/c/path/verdict.txt":               "path: FAIL\n",
		"rt/c/path/setauthorities.json":       "{}\n",
		"rt/c/path/summary/relay-relay-1.log": "log\n",
		"rt/c/path/ng.journal":                "j\n",
		"rt/c/path/cluster/kubeconfig":        "secret\n",
		"rt/c/path/cluster/cluster.json":      "{}\n",
		"rt/c/path/call/ua-a.wav":             "audio\n",
		"rt/c/control/watch.jsonl":            "{}\n",
		"rt/c/m04/add-block.txt":              "plan @rt/c/m04/plan-add.json sha256 1\n",
		"rt/c/warm/summary/relay-relay-1.log": "warm\n",
	}, "./control/watch.jsonl\n./m04/add-block.txt\n./path/setauthorities.json\n./path/summary/relay-relay-1.log\n./path/verdict.txt\n")
}

// checkMaskStep runs a workflow's mask step on files, with @rt in them for
// RUNNER_TEMP, and wants it to hand the mask the files in want, without that
// path, and to exit as the mask does.
func checkMaskStep(t *testing.T, run string, files map[string]string, want string) {
	t.Helper()
	files["hack/verify-evidence-mask.sh"] = "#!/bin/bash\n(cd \"$1\" && find . -type f | sort && ! grep -rF \"$RUNNER_TEMP\" .) >\"$LOG\"\nexit $MASK_RC\n"
	for _, maskRC := range []int{0, 1} {
		dir := t.TempDir()
		for f, body := range files {
			p := filepath.Join(dir, f)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(strings.ReplaceAll(body, "@rt", filepath.Join(dir, "rt"))), 0o755)); err != nil {
				t.Fatal(err)
			}
		}
		log := filepath.Join(dir, "log")
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", run)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "RUNNER_TEMP="+filepath.Join(dir, "rt"), "CLUSTER=c", "CASES=path control m04/m04", "LOG="+log, "MASK_RC="+strconv.Itoa(maskRC))
		out, _ := cmd.CombinedOutput()
		if got := cmd.ProcessState.ExitCode(); got != maskRC {
			t.Errorf("mask exit %d: step exit %d; output: %s", maskRC, got, out)
		}
		if got, _ := os.ReadFile(log); string(got) != want {
			t.Errorf("mask exit %d: the mask read %q, want %q", maskRC, got, want)
		}
	}
}

// A failed g1-kind leg uploads the text files of its failed cases as the
// evidence mask read them, but none in which it finds something; the log
// then names the file and not the text. A binary or unreadable file and a
// case without a directory do not cost the rest.
func TestG1KindEvidence(t *testing.T) {
	const name, upload = "Check the evidence mask", "Upload the evidence of the failed cases"
	j := load(t, "e2e-kind.yml").Jobs["g1-kind"]
	ifs := map[string]string{name: "${{ failure() && steps.cases.outputs.failed != '' }}", upload: "${{ failure() && steps.mask.outcome == 'success' }}"}
	for _, s := range j.Steps {
		if want, ok := ifs[s.Name]; ok && s.If != want {
			t.Errorf("step %q: if %q, want %q", s.Name, s.If, want)
		}
		if s.Name == upload && s.With["path"] != "${{ runner.temp }}/g1-evidence/" {
			t.Errorf("step %q uploads %v, want the files the mask passed", upload, s.With["path"])
		}
	}
	mask, err := filepath.Abs("../../hack/verify-evidence-mask.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	runStep := func(temp string) string {
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", step(t, j, name))
		cmd.Env = append(os.Environ(), "RUNNER_TEMP="+temp, "GITHUB_WORKSPACE="+dir, "FAILED=K01 D05", "MASK="+mask)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("step %q: %v; output: %s", name, err, out)
		}
		return string(out)
	}
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	if _, err := w.Write(bytes.Repeat([]byte("/home/someone\n"), 50)); err != nil || w.Close() != nil {
		t.Fatal("gzip failed")
	}
	const watch = "started\n"
	for f, body := range map[string]string{
		// The case's writer goes on after the check.
		"hack/verify-evidence-mask.sh": "#!/bin/bash\nrc=0\n\"$MASK\" \"$@\" || rc=$?\n" +
			"[[ ! -f $1/K01/watch.json ]] || echo 'peer 8.8.8.8' >>\"$RUNNER_TEMP/g1/K01/watch.json\"\nexit \"$rc\"\n",
		"g1/K01/watch.json":            watch,
		"g1/K01/SHA256SUMS":            "0  plan.json\n",
		"g1/K01/empty.log":             "",
		"g1/K01/packed.log":            "log\n" + gz.String(),
		"g1/K01/secret.txt":            "unreadable\n",
		"g1/K01/peer 8.8.8.8.log":      "unreadable\n",
		"g1/K01/fwd-add/run.json":      "{\n\"record\": \"/home/someone/node-image.json\"\n}\n",
		"g1/K01/fwd-add/address.txt":   "8.8.8.8\n",
		"g1/K01/fwd-add/manifest.yaml": "kind: Pod\n",
		"g1/K01/fwd-add/state.db":      "binary\n",
		"g1/K02/run.json":              "{}\n",
	} {
		p := filepath.Join(dir, f)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(body), 0o755)); err != nil {
			t.Fatal(err)
		}
	}
	// root reads it all the same.
	unreadable := os.Getuid() != 0
	for _, f := range []string{"secret.txt", "peer 8.8.8.8.log"} {
		if err := os.Chmod(filepath.Join(dir, "g1/K01", f), 0); err != nil {
			t.Fatal(err)
		}
	}
	out := runStep(dir)
	lines := []string{"one/K01/fwd-add/run.json: masked string\n", "one/K01/fwd-add/address.txt: address\n", "K01/packed.log: binary\n"}
	want := []string{"K01/SHA256SUMS", "K01/empty.log", "K01/fwd-add/manifest.yaml", "K01/watch.json"}
	if unreadable {
		lines = append(lines, "one/K01/secret.txt: unreadable\n")
	} else {
		want = slices.Insert(want, 3, "K01/secret.txt")
	}
	for _, l := range lines {
		if !strings.Contains(out, l) {
			t.Errorf("output %q, want %q in it", out, l)
		}
	}
	if strings.Contains(out, "someone") || strings.Contains(out, "8.8.8.8") {
		t.Errorf("output %q holds the text the mask found", out)
	}
	var got []string
	evidence := filepath.Join(dir, "g1-evidence")
	if err := filepath.WalkDir(evidence, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			got = append(got, strings.TrimPrefix(p, evidence+"/"))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("uploads %q, want %q", got, want)
	}
	if b, err := os.ReadFile(filepath.Join(evidence, "K01/watch.json")); err != nil || string(b) != watch {
		t.Errorf("watch.json is uploaded with %q (%v), want %q as the mask read it", b, err, watch)
	}
	if out := runStep(t.TempDir()); !strings.HasPrefix(out, "::warning::") {
		t.Errorf("without an evidence directory: output %q, want a warning", out)
	}
}

// A failed TestNodeHandoverKilled uploads the text files of its evidence, but
// none in which the mask finds something or that is binary.
func TestKilledEvidence(t *testing.T) {
	const name, upload = "Check the evidence mask", "Upload the evidence of the failed handover"
	j := load(t, "nightly-kind.yml").Jobs["handover"]
	if run := step(t, j, "Run TestNodeHandoverKilled"); !strings.Contains(run, `-evidence="$RUNNER_TEMP/killed"`) {
		t.Errorf("run %q, want the evidence in $RUNNER_TEMP/killed", run)
	}
	ifs := map[string]string{name: "${{ failure() && steps.killed.outcome == 'failure' }}", upload: "${{ failure() && steps.mask.outcome == 'success' }}"}
	for _, s := range j.Steps {
		if want, ok := ifs[s.Name]; ok && s.If != want {
			t.Errorf("step %q: if %q, want %q", s.Name, s.If, want)
		}
		if s.Name == upload && s.With["path"] != "${{ runner.temp }}/killed-evidence/" {
			t.Errorf("step %q uploads %v, want the files the mask passed", upload, s.With["path"])
		}
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	runStep := func(temp string) string {
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", step(t, j, name))
		cmd.Env = append(os.Environ(), "RUNNER_TEMP="+temp, "GITHUB_WORKSPACE="+root)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("step %q: %v; output: %s", name, err, out)
		}
		return string(out)
	}
	dir := t.TempDir()
	files := []struct {
		name, body string
		kept       bool
	}{
		{"T/helm-history.txt", "1 deployed\n", true},
		{"T/snapshots/failed.json", "{}\n", true},
		{"T/logs/old.log", "log\n", true},
		{"T/logs/address.log", "8.8.8.8\n", false},
		{"T/logs/packed.log", "log\n\x00\x01\n", false},
		{"T/image/dra-voip-node", "binary\n", false},
	}
	for _, f := range files {
		p := filepath.Join(dir, "killed", f.name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(f.body), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	if out := runStep(dir); !strings.Contains(out, "T/logs/address.log: address\n") || strings.Contains(out, "8.8.8.8") {
		t.Errorf("output %q, want the file with an address named and not its text", out)
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, "killed-evidence", f.name))
		if kept := err == nil && string(b) == f.body; kept != f.kept {
			t.Errorf("%s uploaded: %v (%q, %v), want %v", f.name, kept, b, err, f.kept)
		}
	}
	if out := runStep(t.TempDir()); !strings.HasPrefix(out, "::warning::") {
		t.Errorf("without an evidence directory: output %q, want a warning", out)
	}
}

// The record artifact of g2-path-check holds the record alone: no kubeconfig,
// capture or recording of the run directories.
func TestG2PathRecord(t *testing.T) {
	run := step(t, load(t, "g2-path-check.yml").Jobs["path"], "Record the run")
	dir := t.TempDir()
	work := filepath.Join(dir, "rt/c")
	files := map[string]string{
		"_output/kind-node/node-image.json":     `{"image": "node", "imageID": "n1"}`,
		"deployments/helm/dra-voip/values.yaml": "images:\n  kamailio: k@sha256:1\n  postgres: p@sha256:2\n",
		"rt/c/exits.txt":                        "warm exit 1 after 9 s\npath exit 0 after 8 s\n",
		"rt/c/path.log":                         "100 demo: the call\n101 ok\n",
		"rt/c/path/verdict.txt":                 "path: PASS\n",
		"rt/c/path/record/run.json":             "{\"seed\": 7}\n",
		"rt/c/path/ng.journal":                  "j\n",
		"rt/c/path/digests.txt":                 "localhost:5000/relay@sha256:3\n",
		"rt/c/path/cluster/kubeconfig":          "secret\n",
		"rt/c/path/call/ua-a.wav":               "audio\n",
		"rt/c/warm/modules-before.txt":          "bridge\n",
		"rt/c/warm/modules-after.txt":           "bridge\nnf_conntrack\n",
		"rt/c/warm/modules-diff.txt":            "1a2\n> nf_conntrack\n",
		"rt/c/path/modules-before.txt":          "bridge\nnf_conntrack\n",
		"rt/c/path/modules-after.txt":           "bridge\nnf_conntrack\n",
		"rt/c/path/modules-diff.txt":            "",
	}
	for _, n := range []string{"pjsua", "rtpengine", "dra-voip-node", "voip-controller", "voip-relay", "voip-kamailio-executor"} {
		files["_output/images/"+n+".json"] = `{"image": "` + n + `", "imageID": "i"}`
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(body), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	summary := filepath.Join(dir, "summary")
	record := func() {
		t.Helper()
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", "docker() { echo sha256:9; }\nuname() { echo 6.8.0-1-azure; }\n"+run)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "RUNNER_TEMP="+filepath.Join(dir, "rt"), "CLUSTER=c", "CASES=path", "GITHUB_STEP_SUMMARY="+summary,
			"GITHUB_SHA=abc", "DEMO_SEED=7", "GITHUB_RUN_ID=9", "GITHUB_RUN_ATTEMPT=2")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("step failed: %v; output: %s", err, out)
		}
	}
	record()
	entries, err := os.ReadDir(filepath.Join(work, "record"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	want := []string{"images.txt", "modules-path-after.txt", "modules-path-before.txt", "modules-path-diff.txt",
		"modules-warm-after.txt", "modules-warm-before.txt", "modules-warm-diff.txt", "run-path.json", "run.txt", "timings.txt", "verdict-path.txt"}
	if !slices.Equal(got, want) {
		t.Errorf("record holds %q, want %q", got, want)
	}
	for name, want := range map[string]string{
		"run.txt":                "commit abc seed 7 run 9 attempt 2\nkernel 6.8.0-1-azure\n",
		"timings.txt":            "warm exit 1 after 9 s\npath exit 0 after 8 s\n100 path the call\n",
		"modules-warm-diff.txt":  "1a2\n> nf_conntrack\n",
		"modules-warm-after.txt": "bridge\nnf_conntrack\n",
		"run-path.json":          "{\"seed\": 7}\n",
	} {
		if b, _ := os.ReadFile(filepath.Join(work, "record", name)); string(b) != want {
			t.Errorf("%s: %q, want %q", name, b, want)
		}
	}
	s, _ := os.ReadFile(summary)
	for _, want := range []string{"Commit abc, seed 7, run 9, attempt 2.", "path: PASS", "warm: no run.json", "  ng.journal\n", "> nf_conntrack\n"} {
		if !strings.Contains(string(s), want) {
			t.Errorf("summary %q lacks %q", s, want)
		}
	}

	// A warm-up run that got as far as its run.json leaves it too.
	const warm = "{\"seed\": 8}\n"
	p := filepath.Join(work, "warm/record/run.json")
	if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(warm), 0o644)); err != nil {
		t.Fatal(err)
	}
	record()
	if b, err := os.ReadFile(filepath.Join(work, "record/run-warm.json")); err != nil || string(b) != warm {
		t.Errorf("run-warm.json: %q, %v, want %q", b, err, warm)
	}
}

var (
	rollbackTests = regexp.MustCompile(`tests='([^']*)'`)
	rtpengine263  = regexp.MustCompile(`^//go:build .*\brtpengine263\b`)
	testFunc      = regexp.MustCompile(`(?m)^func (Test\w+)\(t \*testing\.T\)`)
)

// The rollback job runs each test that needs the RTPengine 26.3 image, those
// of the test files with the build tag rtpengine263, and no other.
func TestRollbackJobTests(t *testing.T) {
	m := rollbackTests.FindStringSubmatch(step(t, load(t, "ci.yml").Jobs["rollback"], "Run the rollback tests"))
	if m == nil {
		t.Fatal("the rollback job's step has no tests='...' list")
	}
	listed := strings.Fields(m[1])
	var tagged []string
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && path != "../.." && (strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "_") || d.Name() == "vendor"):
			return filepath.SkipDir
		case d.IsDir() || !strings.HasSuffix(path, "_test.go"):
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if first, _, _ := strings.Cut(string(b), "\n"); rtpengine263.MatchString(first) {
			for _, f := range testFunc.FindAllStringSubmatch(string(b), -1) {
				tagged = append(tagged, f[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(listed)
	slices.Sort(tagged)
	if len(tagged) == 0 || !slices.Equal(listed, tagged) {
		t.Errorf("the rollback job runs %v, want the tests of the rtpengine263 files %v", listed, tagged)
	}
}

// nightly-kind runs every night and by hand, and only reads the repository.
func TestNightlyTriggers(t *testing.T) {
	const name = "nightly-kind.yml"
	b, err := os.ReadFile("../../.github/workflows/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var top struct {
		// YAML 1.1, which sigs.k8s.io/yaml reads, takes the key on for true.
		On map[string]json.RawMessage `json:"true"`
	}
	if err := yaml.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	if got, want := slices.Sorted(maps.Keys(top.On)), []string{"schedule", "workflow_dispatch"}; !slices.Equal(got, want) {
		t.Errorf("triggers %q, want %q", got, want)
	}
	if got := string(top.On["schedule"]); !regexp.MustCompile(`^\[\{"cron":"\d+ \d+ \* \* \*"\}\]$`).MatchString(got) {
		t.Errorf("schedule %s, want one cron line for every night", got)
	}
	wf := load(t, name)
	if wf.Permissions == nil || len(wf.Permissions) != 0 {
		t.Errorf("workflow permissions %v, want {}", wf.Permissions)
	}
	for n, j := range wf.Jobs {
		if want := map[string]string{"contents": "read"}; !maps.Equal(j.Permissions, want) {
			t.Errorf("job %s: permissions %v, want %v", n, j.Permissions, want)
		}
	}
}

// Both demos run and the judge checks the handover. The modules are loaded
// before the demo lists them, and a run that times out or is canceled still
// uploads its evidence, with every file that a failure of sharedip.sh names.
func TestNightlyDemo(t *testing.T) {
	j := load(t, "nightly-kind.yml").Jobs["demo"]
	if got, want := j.Strategy.Matrix.Demo, []string{"handover", "sharedip"}; !slices.Equal(got, want) {
		t.Errorf("demos %q, want %q", got, want)
	}
	modules, demo, judge, upload := -1, -1, -1, -1
	for i, s := range j.Steps {
		switch {
		case strings.HasPrefix(s.Run, "sudo modprobe -a "):
			modules = i
		case s.Name == "Run the demo":
			demo = i
		case strings.Contains(s.Run, "/cmd/judge D08 ") && strings.Contains(s.If, "matrix.demo == 'handover'"):
			judge = i
		case s.Name == "Upload the text evidence" && s.If == "always()":
			upload = i
		}
	}
	if modules < 0 || demo < modules || judge < demo || upload < judge {
		t.Fatalf("modprobe, the demo, judge D08 for the handover and the upload with if always() are steps %d, %d, %d and %d, want all four in this order",
			modules, demo, judge, upload)
	}
	b, err := os.ReadFile("../../hack/demo/sharedip.sh")
	if err != nil {
		t.Fatal(err)
	}
	uploaded, _ := j.Steps[upload].With["path"].(string)
	var named []string
	for _, line := range regexp.MustCompile(`(?m)\bfail ".*$`).FindAllString(string(b), -1) {
		for _, m := range regexp.MustCompile(`\$out/([\w./-]+\w)`).FindAllStringSubmatch(line, -1) {
			named = append(named, m[1])
		}
	}
	if len(named) == 0 {
		t.Error("sharedip.sh: no failure names a file")
	}
	for _, f := range named {
		if !slices.ContainsFunc(strings.Fields(uploaded), func(p string) bool {
			_, p, _ = strings.Cut(p, "/run/")
			ok, _ := path.Match(p, f)
			return ok
		}) {
			t.Errorf("a failure of sharedip.sh names %s, which is not uploaded", f)
		}
	}
}

// The demos and the G2 cases take one seed: the input, or else the date in
// Taiwan.
func TestNightlySeed(t *testing.T) {
	wf := load(t, "nightly-kind.yml")
	const picked = "${{ needs.seed.outputs.seed }}"
	if demo, g2 := wf.Jobs["demo"].Env["DEMO_SEED"], wf.Jobs["g2"].With["seed"]; demo != picked || g2 != picked {
		t.Errorf("seed of the demos %v and of the G2 cases %v, want %s", demo, g2, picked)
	}
	if got, want := wf.Jobs["seed"].Outputs["seed"], "${{ steps.pick.outputs.seed }}"; got != want {
		t.Errorf("job seed: output seed %q, want %s", got, want)
	}
	for _, name := range []string{"demo", "g2"} {
		if got := string(wf.Jobs[name].Needs); got != `"seed"` {
			t.Errorf("job %s: needs %s, want seed", name, got)
		}
	}
	pick := step(t, wf.Jobs["seed"], "Pick the seed")
	for input, want := range map[string]string{"": "seed=108\n", "20261216": "seed=20261216\n", "0": ""} {
		dir := t.TempDir()
		out := filepath.Join(dir, "output")
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", "date() { [[ $TZ == Asia/Taipei && $* == +%m%d ]] && echo 0108; }\n"+pick)
		cmd.Env = append(os.Environ(), "SEED="+input, "GITHUB_OUTPUT="+out, "GITHUB_STEP_SUMMARY="+filepath.Join(dir, "summary"))
		b, err := cmd.CombinedOutput()
		got, _ := os.ReadFile(out)
		if (err == nil) != (want != "") || string(got) != want {
			t.Errorf("input %q: output %q, want %q; %v: %s", input, got, want, err, b)
		}
	}
}

// The tests that need a disk run only when TMPDIR is on ext4.
func TestNightlyDisk(t *testing.T) {
	j := load(t, "nightly-kind.yml").Jobs["disk"]
	check := step(t, j, "Check that TMPDIR is on a disk")
	for _, tc := range []struct {
		name, findmnt string
		pass          bool
	}{
		{"ext4", "echo ext4", true},
		{"tmpfs", "echo tmpfs", false},
		{"overlay", "echo overlay", false},
		{"no findmnt", "return 1", false},
	} {
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", "findmnt() { "+tc.findmnt+"; }\n"+check)
		cmd.Env = append(os.Environ(), "TMPDIR="+j.Env["TMPDIR"], "GITHUB_STEP_SUMMARY="+filepath.Join(t.TempDir(), "summary"))
		if out, err := cmd.CombinedOutput(); (err == nil) != tc.pass {
			t.Errorf("%s: the check passed %v, want %v; output: %s", tc.name, err == nil, tc.pass, out)
		}
	}
	run := strings.ReplaceAll(step(t, j, "Check that the tests of state on a disk pass"), "hack/fresh-tmp.sh", "fake")
	const passed = "--- PASS: TestRefusalExitStatus (0.1s)\n--- PASS: TestStateDirChecks (0.1s)\n--- PASS: TestStateDirTrials (0.1s)\n"
	for _, tc := range []struct {
		name, out string
		pass      bool
	}{
		{"all pass", passed + "--- PASS: TestCorruptRootPage (0.1s)", true},
		{"one skips", passed + "--- SKIP: TestCorruptRootPage (0.0s)", false},
		{"one is gone", passed, false},
	} {
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", "fake() { echo \"$OUT\"; }\n"+run)
		cmd.Env = append(os.Environ(), "OUT="+tc.out)
		if out, err := cmd.CombinedOutput(); (err == nil) != tc.pass {
			t.Errorf("%s: the step passed %v, want %v; output: %s", tc.name, err == nil, tc.pass, out)
		}
	}
}

// The disk job tests every package that diskPackages finds. The run's page
// names a test that failed or ran when the time was up.
func TestNightlyDiskPackages(t *testing.T) {
	run := strings.ReplaceAll(step(t, load(t, "nightly-kind.yml").Jobs["disk"], "Test the packages that need a disk"), "hack/fresh-tmp.sh", "fake")
	for _, tags := range []string{"", "dravoip_faults"} {
		dir := t.TempDir()
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", `fake() {
  printf '%s\n' "$@" >"$RUNNER_TEMP/args"
  if [[ " $* " == *" -tags $FAILS "* ]]; then printf '%b\n' '--- FAIL: TestX (0.1s)' '    --- FAIL: TestX/case (0.1s)' '\t\tTestSlow (20m0s)'; return 1; fi
}
`+run)
		cmd.Env = append(os.Environ(), "RUNNER_TEMP="+dir, "GITHUB_STEP_SUMMARY="+filepath.Join(dir, "summary"), "FAILS="+tags)
		out, err := cmd.CombinedOutput()
		summary, _ := os.ReadFile(filepath.Join(dir, "summary"))
		if err == nil || !strings.Contains(string(summary), "--- FAIL: TestX/case") || !strings.Contains(string(summary), "TestSlow") {
			t.Errorf("tags %q: a failed and a slow test gave %v and the summary %q, want an error and both names; output: %s", tags, err, summary, out)
		}
		b, err := os.ReadFile(filepath.Join(dir, "args"))
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Fields(string(b))
		for _, pkg := range diskPackages(t) {
			if !slices.Contains(args, pkg) {
				t.Errorf("tags %q: %s needs a disk, and the disk job does not test it", tags, pkg)
			}
		}
	}
}

// diskPackages returns the packages under cmd and internal that sync a file,
// use O_DIRECT, call internal/journal or internal/state, or change files
// through internal/files.
func diskPackages(t *testing.T) []string {
	t.Helper()
	needs := regexp.MustCompile(`\.Sync\(\)|\bunix\.(Fsync|Fdatasync|O_DIRECT)\b|\bstatetest\.DiskTemp\(|` +
		`\bfiles\.(Fill|Make|Remove|Write)\w*\(|\b(journal|state)\.[A-Z]\w*\(`)
	found := map[string]bool{}
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir("../../"+top, func(p string, d fs.DirEntry, err error) error {
			if err != nil || filepath.Ext(p) != ".go" {
				return err
			}
			b, err := os.ReadFile(p)
			if needs.Match(b) {
				found["./"+strings.TrimPrefix(filepath.ToSlash(filepath.Dir(p)), "../../")] = true
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(found) == 0 {
		t.Fatal("found no package that needs a disk")
	}
	return slices.Sorted(maps.Keys(found))
}

// Every step of the release runs, and the release stops at the first that
// fails.
func TestReleaseStepsUnconditional(t *testing.T) {
	for i, s := range load(t, "release.yml").Jobs["release"].Steps {
		if s.If != "" || s.ContinueOnError {
			t.Errorf("release.yml, step %d %q: if %q, continue-on-error %v; want none and false", i, s.Name, s.If, s.ContinueOnError)
		}
	}
}

// The release reports the vulnerabilities of every image in a file written
// before SHA256SUMS, so the report is attested and uploaded with the others.
// Each image it scans is built first, by that release.
func TestReleaseImageReport(t *testing.T) {
	j := load(t, "release.yml").Jobs["release"]
	run := step(t, j, "Report the vulnerabilities of every image")
	m := regexp.MustCompile(`(?m)^env -u ACTIONS_ID_TOKEN_REQUEST_TOKEN -u ACTIONS_ID_TOKEN_REQUEST_URL hack/scan-images\.sh --report "\$OUT/[^"/]+" (.*)$`).FindStringSubmatch(run)
	if m == nil {
		t.Fatalf("release.yml: the report step does not run hack/scan-images.sh --report \"$OUT/FILE\" without the ID token: %q", run)
	}
	dirs, err := os.ReadDir("../../images")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if !slices.Contains(strings.Fields(m[1]), d.Name()) {
			t.Errorf("release.yml: the report has no image %s", d.Name())
		}
	}
	report, sums := -1, -1
	for i, s := range j.Steps {
		switch s.Name {
		case "Report the vulnerabilities of every image":
			report = i
		case "Write SHA256SUMS":
			sums = i
		}
	}
	if report > sums {
		t.Errorf("release.yml: the report step is step %d, after SHA256SUMS at step %d", report, sums)
	}
	runs := []string{run[:strings.Index(run, m[0])]}
	for _, s := range j.Steps[:report] {
		if s.If == "" { // a step with a condition may not run
			runs = append(runs, s.Run)
		}
	}
	var built []string
	for _, r := range runs {
		for _, b := range regexp.MustCompile(`(?m)^(?:RELEASE_TAG=\$TAG )?hack/build-images\.sh ([^#\n]*)`).FindAllStringSubmatch(r, -1) {
			built = append(built, strings.Fields(b[1])...)
		}
	}
	for _, name := range strings.Fields(m[1]) {
		if !slices.Contains(built, name) {
			t.Errorf("release.yml: the report scans %s, which no step builds before it", name)
		}
	}
}

// The release attests the SBOM of each binary it builds.
func TestReleaseSBOMs(t *testing.T) {
	j := load(t, "release.yml").Jobs["release"]
	loop := regexp.MustCompile(`for name in (.*); do`).FindStringSubmatch(step(t, j, "Build the binaries and their SBOMs"))
	if loop == nil {
		t.Fatal(`release.yml: the binaries step has no "for name in ...; do"`)
	}
	sboms := map[string]string{}
	for _, s := range j.Steps {
		if p, ok := s.With["sbom-path"].(string); ok {
			sboms[fmt.Sprint(s.With["subject-path"])] = p
		}
	}
	for _, name := range strings.Fields(loop[1]) {
		bin := "${{ env.OUT }}/" + name
		if got := sboms[bin]; got != bin+".spdx.json" {
			t.Errorf("release.yml: the SBOM attested for %s is %q, want %s.spdx.json", bin, got, bin)
		}
	}
}

// The release builds, pushes and attests every Go image, an images/NAME
// whose binary is cmd/NAME, with its SBOM, and ships its binary.
func TestReleaseGoImages(t *testing.T) {
	j := load(t, "release.yml").Jobs["release"]
	b, err := os.ReadFile("../../hack/release/push-images.sh")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^names=\((.*)\)$`).FindSubmatch(b)
	if m == nil {
		t.Fatal("hack/release/push-images.sh: no names=(...) line")
	}
	loop := regexp.MustCompile(`for name in (.*); do`).FindStringSubmatch(step(t, j, "Build the binaries and their SBOMs"))
	if loop == nil {
		t.Fatal(`release.yml: the binaries step has no "for name in ...; do"`)
	}
	built, ok := strings.CutPrefix(step(t, j, "Build the images"), "RELEASE_TAG=$TAG hack/build-images.sh ")
	if !ok {
		t.Fatal("release.yml: the images step does not run hack/build-images.sh with the release's tag")
	}
	// The scan runs without the token that signs attestations.
	scanned := regexp.MustCompile(`^env -u ACTIONS_ID_TOKEN_REQUEST_TOKEN -u ACTIONS_ID_TOKEN_REQUEST_URL hack/scan-images\.sh (.*)$`).FindStringSubmatch(step(t, j, "Scan the images"))
	if scanned == nil {
		t.Fatal("release.yml: the scan step does not run hack/scan-images.sh without the ID token")
	}
	ci := regexp.MustCompile(`(?m)^\s*([a-z0-9 |-]+)\) scan\+=`).FindStringSubmatch(step(t, load(t, "ci.yml").Jobs["images"], "Scan the Go images"))
	if ci == nil {
		t.Fatal(`ci.yml: the images job's scan step has no "NAME | ...) scan+=" case`)
	}
	ciScanned := strings.Fields(strings.ReplaceAll(ci[1], "|", " "))
	described := regexp.MustCompile(`^env -u ACTIONS_ID_TOKEN_REQUEST_TOKEN -u ACTIONS_ID_TOKEN_REQUEST_URL hack/scan-images\.sh --sbom "\$OUT" (.*)$`).FindStringSubmatch(step(t, j, "Write the SBOMs of the images"))
	if described == nil {
		t.Fatal("release.yml: the SBOM step does not run hack/scan-images.sh --sbom \"$OUT\" without the ID token")
	}
	var attested, sbomAttested []string
	scan, sbom, push := -1, -1, -1
	for i, s := range j.Steps {
		if n, ok := s.With["subject-name"].(string); ok {
			name := path.Base(n)
			if d, want := s.With["subject-digest"], "${{ steps.push.outputs."+name+" }}"; d != want {
				t.Errorf("release.yml, step %q: digest %v, want %s", s.Name, d, want)
			}
			if s.With["push-to-registry"] != true {
				t.Errorf("release.yml, step %q: push-to-registry %v, want true", s.Name, s.With["push-to-registry"])
			}
			if p, ok := s.With["sbom-path"]; !ok {
				attested = append(attested, name)
			} else if want := "${{ env.OUT }}/" + name + ".image.spdx.json"; p != want {
				t.Errorf("release.yml, step %q: SBOM %v, want %s", s.Name, p, want)
			} else {
				sbomAttested = append(sbomAttested, name)
			}
		}
		switch s.Name {
		case "Scan the images":
			scan = i
		case "Write the SBOMs of the images":
			sbom = i
		case "Push the images":
			push = i
		}
	}
	if scan > push {
		t.Errorf("release.yml: the scan step is step %d, after the push at step %d", scan, push)
	}
	if sbom > push {
		t.Errorf("release.yml: the SBOM step is step %d, after the push at step %d", sbom, push)
	}
	lists := map[string][]string{
		"release.yml binaries":       strings.Fields(loop[1]),
		"release.yml images":         strings.Fields(built),
		"release.yml attested":       attested,
		"release.yml SBOMs":          strings.Fields(described[1]),
		"release.yml SBOMs attested": sbomAttested,
		"release.yml scanned":        strings.Fields(scanned[1]),
		"ci.yml scanned":             ciScanned,
		"push-images.sh pushes":      strings.Fields(string(m[1])),
	}
	dirs, err := os.ReadDir("../../images")
	if err != nil {
		t.Fatal(err)
	}
	var goImages []string
	for _, d := range dirs {
		if _, err := os.Stat("../../cmd/" + d.Name()); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		goImages = append(goImages, d.Name())
		for what, names := range lists {
			if !slices.Contains(names, d.Name()) {
				t.Errorf("%s: %v has no %s", what, names, d.Name())
			}
		}
	}
	for _, name := range ciScanned {
		if !slices.Contains(goImages, name) {
			t.Errorf("ci.yml scanned: %s is not a Go image %v", name, goImages)
		}
	}
}

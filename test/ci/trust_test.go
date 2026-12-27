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
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Only a push to main and a pull request from a branch of this repository
// may reach our runners; a fork's code and every other event never do.
// The runs-on of each job is evaluated as GitHub does.
func TestOwnRunnerTrust(t *testing.T) {
	const repo, fork, fork2 = "thc1006/dra-voip", "fork/dra-voip", "other/voip"
	onMain := []string{"CI_RUNNER_CONTAINER", "CI_RUNNER_GO", "CI_RUNNER_IMAGES", "CI_RUNNER_LIGHT", "CI_RUNNER_SHORT", "CI_RUNNER_UNIT"}
	all := slices.Compact(slices.Sorted(maps.Values(ownJobs)))
	jobs := ciJobs(t)
	for _, c := range []struct {
		name, event, ref string
		head             string // empty: no head repository, as without a pull request or for a deleted fork
		own              []string
	}{
		{"push to main", "push", "refs/heads/main", "", onMain},
		{"push to a branch", "push", "refs/heads/topic", "", nil},
		{"push of a tag", "push", "refs/tags/v1.0.0", "", nil},
		{"pull request from this repository", "pull_request", "refs/pull/1/merge", repo, all},
		{"pull request from a fork", "pull_request", "refs/pull/1/merge", fork, nil},
		{"pull request from another fork", "pull_request", "refs/pull/1/merge", fork2, nil},
		{"pull request from a deleted fork", "pull_request", "refs/pull/1/merge", "", nil},
		{"pull_request_target from this repository", "pull_request_target", "refs/heads/main", repo, nil},
		{"pull_request_target from a fork", "pull_request_target", "refs/heads/main", fork, nil},
		{"workflow_dispatch on main", "workflow_dispatch", "refs/heads/main", "", nil},
		{"schedule on main", "schedule", "refs/heads/main", "", nil},
		{"workflow_run on main", "workflow_run", "refs/heads/main", "", nil},
	} {
		for _, set := range []bool{true, false} {
			ctx := map[string]any{"github.event_name": c.event, "github.ref": c.ref, "github.repository": repo}
			if c.head != "" {
				ctx[headRepo] = c.head
			}
			for _, v := range all {
				ctx["vars."+strings.ToLower(v)] = ""
				if set {
					ctx["vars."+strings.ToLower(v)] = "own-" + v
				}
			}
			for n, j := range jobs {
				legs := j.legs()
				if len(legs) == 0 {
					legs = []string{""}
				}
				for _, leg := range legs {
					delete(ctx, "matrix.cases")
					if leg != "" {
						ctx["matrix.cases"] = leg
					}
					var want any = hosted
					v, ok := ownJobs[n]
					if ok && set && slices.Contains(c.own, v) && (n != "g1-kind" || slices.Contains(kindLegs, leg)) {
						want = "own-" + v
					}
					got, err := evalRunsOn(j.RunsOn, ctx)
					if err != nil {
						t.Fatalf("job %s: %v", n, err)
					}
					if got != want {
						t.Errorf("%s, variables set %v, job %s %s: runs on %#v, want %#v", c.name, set, n, leg, got, want)
					}
				}
			}
		}
	}
}

// The evaluator follows GitHub's rules for the forms runs-on uses.
func TestEvalRunsOn(t *testing.T) {
	ctx := map[string]any{"github.ref": "refs/heads/main", "vars.r": "own", "vars.unset": ""}
	for _, c := range []struct {
		expr string
		want any
	}{
		{"ubuntu-24.04", "ubuntu-24.04"},
		{"${{ github.event.pull_request.head.repo.full_name }}", ""},
		{"${{ github.event.pull_request.head.repo.full_name == '' }}", true},
		{"${{ GITHUB.REF == 'REFS/HEADS/MAIN' && Vars.R }}", "own"},
		{"${{ github.ref != 'refs/heads/main' }}", false},
		{"${{ vars.unset && vars.r }}", ""},
		{"${{ github.ref && vars.r || 'hosted' }}", "own"},
		{"${{ vars.unset || '' || 'hosted' }}", "hosted"},
		{"${{ 'a' == 'b' || 'c' == 'c' && vars.r }}", "own"},
		{"${{ fromJSON('null') == '' && fromJSON('1') == '1' }}", true},
		{"${{ contains(fromJSON('[\"x y\"]'), 'X Y') }}", true},
	} {
		got, err := evalRunsOn(c.expr, ctx)
		if err != nil || got != c.want {
			t.Errorf("%s: got %#v, %v; want %#v", c.expr, got, err, c.want)
		}
	}
	for _, s := range []string{
		"${{ github.head_ref }}", "${{ needs.changes.outputs.runner }}",
		"${{ github.ref == }}", "${{ (vars.r }}", "${{ github }}", "${{ github['ref'] }}",
		"${{ vars.r || 'a' < 'b' }}", "${{ vars.r }", "${{ vars.r",
		"${{ contains( }}", "${{ fromJSON('[') }}", "${{ contains('ab', 'a') }}", "${{ format('{0}', vars.r) }}",
		"${{ !vars.r }}", "${{ contains(fromJSON('[]') 'a') }}", "${{ fromJSON('1', '2') }}",
		"${{ contains(fromJSON('[]'), 'a', 'b') }}",
	} {
		if got, err := evalRunsOn(s, ctx); err == nil {
			t.Errorf("%s: got %#v, want an error", s, got)
		}
	}
}

var exprToken = regexp.MustCompile(`'(?:[^']|'')*'|&&|\|\||[=!]=|[A-Za-z_][\w.-]*|\S`)

// headRepo is the one name a context may lack: runs without a pull request or from a deleted fork do.
const headRepo = "github.event.pull_request.head.repo.full_name"

// expr reads literals, names, ==, !=, &&, ||, parentheses, contains and
// fromJSON. Names ignore case, and a name ctx lacks other than headRepo is
// an error.
type expr struct {
	toks []string
	ctx  map[string]any
	err  error
}

// evalRunsOn returns the value of runs-on s in ctx, whose keys are lower case.
func evalRunsOn(s string, ctx map[string]any) (any, error) {
	body, ok := strings.CutPrefix(s, "${{")
	if !ok {
		return s, nil
	}
	body, ok = strings.CutSuffix(body, "}}")
	e := &expr{toks: exprToken.FindAllString(body, -1), ctx: ctx}
	v := e.or()
	if !ok || e.err != nil || len(e.toks) > 0 {
		return nil, fmt.Errorf("runs-on %q: cannot read it (%v), stopped at %q", s, e.err, e.toks)
	}
	return v, nil
}

func (e *expr) fail(format string, args ...any) {
	if e.err == nil {
		e.err = fmt.Errorf(format, args...)
	}
}

func (e *expr) take(tok string) bool {
	if len(e.toks) == 0 || e.toks[0] != tok {
		return false
	}
	e.toks = e.toks[1:]
	return true
}

func (e *expr) or() any {
	v := e.and()
	for e.take("||") {
		w := e.and()
		if !truthy(v) {
			v = w
		}
	}
	return v
}

func (e *expr) and() any {
	v := e.cmp()
	for e.take("&&") {
		w := e.cmp()
		if truthy(v) {
			v = w
		}
	}
	return v
}

func (e *expr) cmp() any {
	v := e.operand()
	for {
		switch {
		case e.take("=="):
			v = equal(v, e.operand())
		case e.take("!="):
			v = !equal(v, e.operand())
		default:
			return v
		}
	}
}

func (e *expr) operand() any {
	if len(e.toks) == 0 {
		e.fail("missing operand")
		return nil
	}
	tok := e.toks[0]
	e.toks = e.toks[1:]
	switch {
	case tok == "(":
		v := e.or()
		if !e.take(")") {
			e.fail("missing )")
		}
		return v
	case len(tok) > 1 && tok[0] == '\'':
		return strings.ReplaceAll(tok[1:len(tok)-1], "''", "'")
	case e.take("("):
		return e.call(strings.ToLower(tok))
	case strings.Contains(tok, "."):
		name := strings.ToLower(tok)
		v, ok := e.ctx[name]
		if !ok && name != headRepo {
			e.fail("name %s is not in the test's context", tok)
		}
		if !ok {
			// GitHub reads a missing property as ''.
			return ""
		}
		return v
	}
	e.fail("unknown token %q", tok)
	return nil
}

func (e *expr) call(name string) any {
	var args []any
	for !e.take(")") {
		if len(e.toks) == 0 || len(args) > 0 && !e.take(",") {
			e.fail("bad arguments of %s", name)
			return nil
		}
		args = append(args, e.or())
	}
	switch {
	case name == "fromjson" && len(args) == 1:
		var v any
		s, _ := args[0].(string)
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			e.fail("fromJSON: %v", err)
		}
		return v
	case name == "contains" && len(args) == 2:
		list, ok := args[0].([]any)
		if !ok {
			e.fail("contains: %#v is not a list", args[0])
		}
		return slices.ContainsFunc(list, func(x any) bool { return equal(x, args[1]) })
	}
	e.fail("unknown function %s", name)
	return nil
}

func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0 && !math.IsNaN(v)
	}
	return true
}

// equal compares as GitHub does: strings ignore case, and values of
// different types compare as numbers.
func equal(a, b any) bool {
	as, aok := a.(string)
	bs, bok := b.(string)
	if aok && bok {
		return strings.EqualFold(as, bs)
	}
	if a == nil && b == nil {
		return true
	}
	ab, aok := a.(bool)
	bb, bok := b.(bool)
	if aok && bok {
		return ab == bb
	}
	return number(a) == number(b)
}

func number(v any) float64 {
	switch v := v.(type) {
	case nil:
		return 0
	case bool:
		if v {
			return 1
		}
		return 0
	case float64:
		return v
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return 0
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
	}
	return math.NaN()
}

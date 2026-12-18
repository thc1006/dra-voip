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
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Only a push to main and a pull request from a branch of this repository
// may reach our runners; a fork's code and pull_request_target never do.
func TestOwnRunnerTrust(t *testing.T) {
	const repo, fork = "thc1006/dra-voip", "fork/dra-voip"
	main := []string{"CI_RUNNER_CONTAINER", "CI_RUNNER_GO", "CI_RUNNER_LIGHT", "CI_RUNNER_UNIT"}
	all := slices.Compact(slices.Sorted(maps.Values(ownJobs)))
	for _, c := range []struct {
		name, event, ref, head string
		own                    []string
	}{
		{"push to main", "push", "refs/heads/main", "", main},
		{"push to a branch", "push", "refs/heads/topic", "", nil},
		{"pull request from this repository", "pull_request", "refs/pull/1/merge", repo, all},
		{"pull request from a fork", "pull_request", "refs/pull/1/merge", fork, nil},
		{"pull_request_target from this repository", "pull_request_target", "refs/heads/main", repo, nil},
		{"pull_request_target from a fork", "pull_request_target", "refs/heads/main", fork, nil},
	} {
		ctx := map[string]string{
			"github.event_name": c.event,
			"github.ref":        c.ref,
			"github.repository": repo,
			"github.event.pull_request.head.repo.full_name": c.head,
		}
		for _, v := range all {
			if got, want := evalCond(t, ownTrust(v), ctx), slices.Contains(c.own, v); got != want {
				t.Errorf("%s: %s may name the runner: %v, want %v", c.name, v, got, want)
			}
		}
	}
}

var condToken = regexp.MustCompile(`'[^']*'|&&|\|\||==|github\.[a-z_.]+|\S`)

// cond reads a condition of ==, && and || over literals and github names.
type cond struct {
	toks []string
	ctx  map[string]string
	bad  bool
}

// evalCond evaluates expr in ctx; a name ctx lacks is null, as on GitHub.
func evalCond(t *testing.T, expr string, ctx map[string]string) bool {
	t.Helper()
	c := &cond{toks: condToken.FindAllString(expr, -1), ctx: ctx}
	v := c.or()
	if c.bad || len(c.toks) > 0 {
		t.Fatalf("condition %q: cannot read it, stopped at %q", expr, c.toks)
	}
	return v
}

func (c *cond) take(tok string) bool {
	if len(c.toks) == 0 || c.toks[0] != tok {
		return false
	}
	c.toks = c.toks[1:]
	return true
}

func (c *cond) or() bool {
	v := c.and()
	for c.take("||") {
		v = c.and() || v
	}
	return v
}

func (c *cond) and() bool {
	v := c.cmp()
	for c.take("&&") {
		v = c.cmp() && v
	}
	return v
}

func (c *cond) cmp() bool {
	if c.take("(") {
		v := c.or()
		c.bad = c.bad || !c.take(")")
		return v
	}
	a := c.value()
	if !c.take("==") {
		c.bad = true
		return false
	}
	return a == c.value()
}

func (c *cond) value() string {
	if len(c.toks) == 0 {
		c.bad = true
		return ""
	}
	tok := c.toks[0]
	c.toks = c.toks[1:]
	if s, ok := strings.CutPrefix(tok, "'"); ok && len(s) > 0 {
		return strings.TrimSuffix(s, "'")
	}
	if !strings.HasPrefix(tok, "github.") {
		c.bad = true
	}
	return c.ctx[tok]
}

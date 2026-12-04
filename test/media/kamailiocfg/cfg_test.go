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

package kamailiocfg_test

import (
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
)

// g0 is g0.cfg without comment lines, so a comment cannot satisfy a rule.
func g0(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	for l := range strings.Lines(string(kamailio.G0)) {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			b.WriteString(l)
		}
	}
	return b.String()
}

// block returns the braced body that follows the first occurrence of head.
func block(t *testing.T, cfg, head string) string {
	t.Helper()
	i := strings.Index(cfg, head)
	if i < 0 {
		t.Fatalf("no %q in g0.cfg", head)
	}
	open := i + len(head) + strings.Index(cfg[i+len(head):], "{")
	depth := 0
	for j := open; j < len(cfg); j++ {
		switch cfg[j] {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return cfg[open+1 : j]
			}
		}
	}
	t.Fatalf("unbalanced braces after %q", head)
	return ""
}

// inOrder fails unless each of want occurs in s after the previous one.
func inOrder(t *testing.T, where, s string, want ...string) {
	t.Helper()
	at := 0
	for _, w := range want {
		i := strings.Index(s[at:], w)
		if i < 0 {
			t.Errorf("%s: no %q after %q", where, w, s[max(0, at-40):at])
			return
		}
		at += i + len(w)
	}
}

func TestG0ConfigRules(t *testing.T) {
	cfg := g0(t)
	inc := `include_file "g0-sets.cfg"`
	if n := strings.Count(cfg, inc); n != 1 {
		t.Errorf("%s occurs %d times, want 1", inc, n)
	}
	if strings.Index(cfg, inc) < strings.LastIndex(cfg, "loadmodule") {
		t.Errorf("%s comes before the last loadmodule", inc)
	}

	req := block(t, cfg, "request_route")
	if !strings.HasPrefix(strings.TrimSpace(req), `if (is_method("CANCEL"))`) {
		t.Errorf("request_route does not start with the CANCEL block:\n%s", req[:min(len(req), 200)])
	}
	cancel := block(t, req, `is_method("CANCEL")`)
	if !strings.Contains(cancel, "t_check_trans()") {
		t.Errorf("CANCEL block has no t_check_trans():\n%s", cancel)
	}
	for _, bad := range []string{"rtpengine_", "loose_route", "$dlg_var"} {
		if strings.Contains(cancel, bad) {
			t.Errorf("CANCEL block uses %s:\n%s", bad, cancel)
		}
	}

	inv := block(t, cfg, "route[INITIAL_INVITE]")
	inOrder(t, "route[INITIAL_INVITE]", inv,
		"loose_route()", "t_precheck_trans()", "t_check_trans()", "t_check_trans()",
		"t_newtran()", "dlg_manage()", "route(SELECT_SET)", "record_route()", "t_relay()")

	for _, bad := range []string{"rtpengine_manage", "set_rtpengine_set", "setid_default"} {
		if strings.Contains(cfg, bad) {
			t.Errorf("g0.cfg uses %s", bad)
		}
	}
	inOrder(t, "sanity", cfg, `modparam("sanity", "autodrop", 0)`, "if (!sanity_check())", "G0-FAIL", "exit;")
	sel := block(t, cfg, "route[SELECT_SET]")
	inOrder(t, "route[SELECT_SET]", sel, `t_reply("403"`, "exit;")
	for _, w := range []string{"route(SET_OF_USER)", `t_reply("403"`, "G0-FAIL", "$avp(setid)", "$dlg_var(setid)"} {
		if !strings.Contains(sel, w) {
			t.Errorf("route[SELECT_SET] has no %s", w)
		}
	}
	if !strings.Contains(block(t, cfg, "event_route[core:worker-one-init]"), "G0-READY") {
		t.Error("event_route[core:worker-one-init] does not log G0-READY")
	}
}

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
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
)

// code is cfg without its # comment lines, indented or not, so no such
// line can satisfy a rule. It keeps the preprocessor lines, #! and !!.
func code(cfg []byte) string {
	var b strings.Builder
	for l := range strings.Lines(string(cfg)) {
		if c := strings.TrimSpace(l); !strings.HasPrefix(c, "#") || strings.HasPrefix(c, "#!") {
			b.WriteString(l)
		}
	}
	return b.String()
}

// block returns the body of the first braced block that head starts.
func block(t *testing.T, cfg, head string) string {
	t.Helper()
	i := strings.Index(cfg, head)
	if i < 0 {
		t.Fatalf("no %q in the config", head)
	}
	open := i + strings.Index(cfg[i:], "{")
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

// Each G0-FAIL line ends with its Call-ID: g0run's log check takes the
// last ci= of a line as the call it belongs to.
func TestG0ConfigFailCallID(t *testing.T) {
	n := 0
	for l := range strings.Lines(code(kamailio.G0)) {
		if !strings.Contains(l, "G0-FAIL") {
			continue
		}
		n++
		if !strings.HasSuffix(strings.TrimSpace(l), ` ci=$ci\n");`) {
			t.Errorf("g0.cfg logs %q, want it to end with ci=$ci", strings.TrimSpace(l))
		}
	}
	if n == 0 {
		t.Error("g0.cfg has no G0-FAIL line")
	}
}

func TestG0ConfigRules(t *testing.T) {
	cfg := code(kamailio.G0)
	inc := `include_file "g0-sets.cfg"`
	if n := strings.Count(cfg, inc); n != 1 {
		t.Errorf("%s occurs %d times, want 1", inc, n)
	}
	if strings.Index(cfg, inc) < strings.LastIndex(cfg, "loadmodule") {
		t.Errorf("%s comes before the last loadmodule", inc)
	}
	// The variant's defines come before anything that can use them.
	variant := `include_file "g0-variant.cfg"`
	if n := strings.Count(cfg, variant); n != 1 {
		t.Errorf("%s occurs %d times, want 1", variant, n)
	}
	if strings.Index(cfg, variant) > strings.Index(cfg, "loadmodule") {
		t.Errorf("%s comes after the first loadmodule", variant)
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

	// In-dialog retransmissions are absorbed before route(IN_DIALOG), as in
	// the 6.1.6 default config, so a retransmitted BYE deletes once.
	inDialog := block(t, req, "if (has_totag())")
	inOrder(t, "in-dialog request", inDialog, `if (!is_method("ACK"))`, "t_precheck_trans()", "t_check_trans()", "exit;",
		"t_check_trans()", "route(IN_DIALOG)")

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
	// 6.1.6's sanity_check lets an empty Call-ID through; the rule covers
	// the other required headers too.
	inOrder(t, "required headers", req, "if (!sanity_check())", "if ($hdrc(Call-ID) != 1", "G0-FAIL sanity headers", "exit;", "if (has_totag())")
	_, cond, _ := strings.Cut(req, "if (")
	_, cond, _ = strings.Cut(cond, "if (!sanity_check())")
	cond, _, _ = strings.Cut(cond, "G0-FAIL sanity headers")
	for _, h := range []string{"Call-ID", "CSeq", "From", "To", "Via"} {
		if !strings.Contains(cond, "$hdrc("+h+")") || !strings.Contains(cond, "$(hdr("+h+"){s.trim}) == \"\"") {
			t.Errorf("the required-header check does not test %s for a count and an empty body:\n%s", h, cond)
		}
	}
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

func TestG0ConfigMedia(t *testing.T) {
	cfg := code(kamailio.G0)
	inOrder(t, "route[INITIAL_INVITE]", block(t, cfg, "route[INITIAL_INVITE]"),
		"t_newtran()", "route(SELECT_SET)", `has_body("application/sdp")`, "G0-FAIL", `t_reply("488"`,
		"rtpengine_offer(", "G0-FAIL", `t_reply("503"`, "t_on_failure(", "t_relay()")

	// A core onreply_route, unlike a t_on_reply one, cannot see the
	// transaction's AVPs, hence the htable.
	reply := block(t, cfg, "onreply_route {")
	if n, m := strings.Count(cfg, "rtpengine_answer("), strings.Count(reply, "rtpengine_answer("); n != 1 || m != 1 {
		t.Errorf("rtpengine_answer( occurs %d times, %d of them in onreply_route; want 1 and 1", n, m)
	}
	if strings.Contains(cfg, "t_on_reply") {
		t.Error("g0.cfg uses t_on_reply")
	}
	inOrder(t, "onreply_route", reply, "$rs >= 101", "$rs <= 199", `$rb != ""`, "G0-FAIL", "drop",
		"$sht(callset=>$ci)", "drop", "$avp(setid) = $sht(callset=>$ci)", "rtpengine_answer(", "drop")

	failure := block(t, cfg, "failure_route[")
	if !strings.Contains(failure, "rtpengine_delete(") {
		t.Error("failure_route does not call rtpengine_delete")
	}
	inDialog := block(t, cfg, "route[IN_DIALOG]")
	bye := block(t, inDialog, `is_method("BYE")`)
	inOrder(t, "BYE", bye, "$dlg_var(setid) == $null", "G0-FAIL", "$avp(setid) = $(dlg_var(setid)", "rtpengine_delete(", "G0-FAIL")
	// The BYE goes on whatever the delete did.
	after := inDialog[strings.Index(inDialog, bye)+len(bye)+1:]
	if strings.Contains(bye, "exit") || !strings.HasPrefix(strings.TrimSpace(after), "t_relay();") {
		t.Errorf("the BYE block can stop the BYE, or t_relay() does not follow it:\n%s}%s", bye, after)
	}
	inOrder(t, "re-INVITE", block(t, inDialog, `is_method("INVITE|UPDATE")`), "t_newtran()", "G0-FAIL", `t_reply("488"`)

	if !strings.Contains(block(t, cfg, "route[SELECT_SET]"), "$sht(callset=>$ci) = ") {
		t.Error("route[SELECT_SET] does not write $sht(callset=>$ci)")
	}
	inOrder(t, "htable", cfg, `modparam("htable", "htable", "callset=>`, "autoexpire=3600")
	// Once the media is deleted, a late or retransmitted 2xx must not set it
	// up again; it is dropped like any other 2xx with SDP that the relay did
	// not rewrite.
	inOrder(t, "htable", cfg, `modparam("htable", "htable", "deleted=>`, "autoexpire=3600")
	for where, b := range map[string]string{"BYE": bye, "failure_route": failure} {
		inOrder(t, where, b, "$sht(deleted=>$ci) = 1;", "rtpengine_delete(")
	}
	inOrder(t, "onreply_route", reply, "$sht(deleted=>$ci) != $null", "G0-FAIL", "drop", "rtpengine_answer(")
	if before, _, ok := strings.Cut(bye, "$sht(deleted=>$ci) = 1;"); ok && strings.Contains(before, "if") {
		t.Errorf("the BYE block marks the call deleted only on some path:\n%s", bye)
	}
	// A final INVITE 2xx without SDP is logged and still forwarded: the
	// caller must get it to send its ACK.
	noSDP := block(t, reply, `!has_body("application/sdp")`)
	if !strings.Contains(noSDP, "G0-FAIL") || strings.Contains(noSDP, "drop") {
		t.Errorf("the block for a 2xx without SDP must log G0-FAIL and not drop:\n%s", noSDP)
	}
	// The flags come from g0-variant.cfg alone.
	for call, flags := range map[string]string{"rtpengine_offer(": "rtpengine_offer(G0_OFFER_FLAGS)", "rtpengine_answer(": "rtpengine_answer(G0_ANSWER_FLAGS)"} {
		if strings.Count(cfg, call) != strings.Count(cfg, flags) {
			t.Errorf("a %s call in g0.cfg does not take its flags from %s", call, flags)
		}
	}
	if strings.Contains(cfg, "replace-origin") {
		t.Error("g0.cfg names replace-origin itself; it comes from g0-variant.cfg")
	}
	if strings.Contains(cfg, "replace-session-connection") {
		t.Error("g0.cfg uses replace-session-connection, which mr26.0.1.30 ignores")
	}
}

// conditions returns each line of g0.cfg with the preprocessor conditions
// it is under, as NAME or !NAME.
func conditions(t *testing.T) (lines []string, under [][]string) {
	t.Helper()
	var stack []string
	for l := range strings.Lines(string(kamailio.G0)) {
		f := strings.Fields(l)
		switch {
		case len(f) == 2 && f[0] == "#!ifdef":
			stack = append(stack, f[1])
		case len(f) == 2 && f[0] == "#!ifndef":
			stack = append(stack, "!"+f[1])
		case len(f) == 1 && (f[0] == "#!else" || f[0] == "#!endif"):
			if len(stack) == 0 {
				t.Fatalf("%s without #!ifdef", f[0])
			}
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if f[0] == "#!else" {
				stack = append(stack, strings.TrimPrefix("!"+top, "!!"))
			}
		}
		lines, under = append(lines, l), append(under, slices.Clone(stack))
	}
	if len(stack) > 0 {
		t.Fatalf("#!ifdef without #!endif: %q", stack)
	}
	return lines, under
}

func TestG0ConfigSelfTests(t *testing.T) {
	lines, under := conditions(t)
	seen := map[string]bool{}
	for i, l := range lines {
		code := strings.TrimSpace(l)
		if strings.HasPrefix(code, "#") {
			continue
		}
		var want []string
		switch {
		// Self-test 1 calls no relay at all.
		case strings.Contains(code, "rtpengine_offer("), strings.Contains(code, "rtpengine_answer("), strings.Contains(code, "rtpengine_delete("):
			want = []string{"!G0_NO_RELAY"}
		// Self-test 2: rtpengine writes its SDP to $avp(sdp) and leaves
		// the body, and only the answer is put back.
		case strings.Contains(code, "write_sdp_pv"):
			want = []string{"G0_ANSWER_ONLY"}
		case strings.Contains(code, "set_body("):
			want = []string{"!G0_NO_RELAY", "G0_ANSWER_ONLY"}
		default:
			continue
		}
		seen[strings.Join(want, " ")] = true
		for _, w := range want {
			if !slices.Contains(under[i], w) {
				t.Errorf("line %d is not under %s: %s", i+1, w, code)
			}
		}
	}
	if len(seen) != 3 {
		t.Errorf("found the rtpengine calls, write_sdp_pv and set_body under %v; want all three", seen)
	}
	cfg := code(kamailio.G0)
	if !strings.Contains(cfg, `modparam("rtpengine", "write_sdp_pv", "$avp(sdp)")`) || strings.Contains(cfg, "write_sdp_pv_mode") {
		t.Error("g0.cfg does not set write_sdp_pv to $avp(sdp), or sets write_sdp_pv_mode")
	}
	inOrder(t, "onreply_route", block(t, cfg, "onreply_route {"), "rtpengine_answer(", "drop", `set_body("$avp(sdp)", "application/sdp")`)
	if strings.Count(cfg, "set_body(") != 1 {
		t.Error("set_body( occurs more than once")
	}
}

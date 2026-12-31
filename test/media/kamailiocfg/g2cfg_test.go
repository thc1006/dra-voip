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
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
)

var (
	moduleLine   = regexp.MustCompile(`^loadmodule "([a-z_]+)\.so"$`)
	modparamLine = regexp.MustCompile(`^modparam\("([a-z_]+)", "([a-z_]+)", (.+)\)$`)
	coreLine     = regexp.MustCompile(`^([a-z_]+)=(.+)$`)
)

// settings returns the modules cfg loads and its parameters, as
// module.name or core.name, each with its values in order. A line outside
// the route blocks that is none of these fails the test, and so does a
// preprocessor line anywhere: #!subst rewrites quoted strings too.
func settings(t *testing.T, cfg string) (modules []string, params map[string][]string) {
	t.Helper()
	params = map[string][]string{}
	depth := 0
	for l := range strings.Lines(cfg) {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "#!") || strings.HasPrefix(l, "!!") {
			t.Errorf("preprocessor line %q", l)
		}
		top := depth == 0
		depth += strings.Count(l, "{") - strings.Count(l, "}")
		if !top || l == "" || strings.HasSuffix(l, "{") {
			continue
		}
		if m := moduleLine.FindStringSubmatch(l); m != nil {
			modules = append(modules, m[1])
		} else if m := modparamLine.FindStringSubmatch(l); m != nil {
			params[m[1]+"."+m[2]] = append(params[m[1]+"."+m[2]], strings.Trim(m[3], `"`))
		} else if m := coreLine.FindStringSubmatch(l); m != nil {
			params["core."+m[1]] = append(params["core."+m[1]], m[2])
		} else {
			t.Errorf("cannot read %q", l)
		}
	}
	if depth != 0 {
		t.Errorf("braces do not balance: depth %d at the end", depth)
	}
	return modules, params
}

// optionsOff is cfg as Kamailio reads it with every option off but those
// in on: the lines of an #!ifdef block go when its option is off, those of
// an #!ifndef block when it is on, each #!else turning the choice around.
func optionsOff(cfg string, on ...string) string {
	var b strings.Builder
	// Whether the lines of each open block go.
	var off []bool
	for l := range strings.Lines(cfg) {
		switch f := strings.Fields(l); {
		case len(f) == 2 && f[0] == "#!ifdef":
			off = append(off, !slices.Contains(on, f[1]))
		case len(f) == 2 && f[0] == "#!ifndef":
			off = append(off, slices.Contains(on, f[1]))
		case len(f) == 1 && f[0] == "#!else" && len(off) > 0:
			off[len(off)-1] = !off[len(off)-1]
		case len(f) == 1 && f[0] == "#!endif" && len(off) > 0:
			off = off[:len(off)-1]
		default:
			if !slices.Contains(off, true) {
				b.WriteString(l)
			}
		}
	}
	return b.String()
}

// With HASH_TABLE_TOUT or CALL_LIMIT, g2.cfg sets one parameter to it and
// nothing else.
func TestG2ConfigValues(t *testing.T) {
	cfg := code(kamailio.G2)
	for define, param := range map[string]string{"HASH_TABLE_TOUT": "rtpengine.hash_table_tout", "CALL_LIMIT": "dialog.default_timeout"} {
		_, want := settings(t, optionsOff(cfg))
		want[param] = []string{define}
		if _, got := settings(t, optionsOff(cfg, define)); !maps.EqualFunc(got, want, slices.Equal) {
			t.Errorf("g2.cfg with %s sets %v, want %v", define, got, want)
		}
	}
}

// A re-INVITE may change codecs only with WITH_CODEC_CHANGE: off, the
// check that keeps them stands before the offer.
func TestG2ConfigCodecChange(t *testing.T) {
	inOrder(t, "route[REINVITE]", block(t, code(kamailio.G2), "route[REINVITE]"), "#!ifndef WITH_CODEC_CHANGE",
		`t_reply("488", "Codec Change");`, "#!endif", "route(LEG);", "rtpengine_offer(")
}

// Every offer and answer takes its flags from ngf. Only with WITH_SRTP
// does ngf have recrypt and SDES-only, and the profile take an SDES offer.
func TestG2ConfigSRTP(t *testing.T) {
	cfg := code(kamailio.G2)
	for _, m := range regexp.MustCompile(`rtpengine_(?:offer|answer)\("(\S+) `).FindAllStringSubmatch(cfg, -1) {
		if !slices.Contains([]string{"$shv(ngf)", "$var(ofl)", "$var(afl)", "$var(fl)"}, m[1]) {
			t.Errorf("an offer or answer starts its flags with %s, not ngf", m[1])
		}
	}
	for _, w := range []string{"recrypt", "SDES-only", `"rtp/savp"`, "aes_cm_128_hmac_sha1_80", "ANSWER_KEYS"} {
		if strings.Contains(optionsOff(cfg, "WITH_DTLS"), w) {
			t.Errorf("g2.cfg has %s outside WITH_SRTP", w)
		}
	}
	inOrder(t, "route[PROFILE]", block(t, cfg, "route[PROFILE]"), `"^a=crypto")`, "#!ifdef WITH_SRTP",
		"$var(kl) = $sdpitval(p);", "route(SDES_KEY);", "$rc == 1 && $var(m) == 1", "$var(key) = $var(key) + 1;",
		"$var(ok) = 0;", "#!endif", "#!ifndef WITH_SRTP", "$var(ok) = 0;", "#!endif", `"^a=fingerprint:"`, "$var(fp) = $var(fp) + 1;",
		"$var(srtp) = 0;", "#!ifdef WITH_SRTP", `$var(rtp) == "rtp/savp" && $var(key) > 0 && $var(fp) == 0`, "$var(srtp) = 1;", "#!endif",
		`$var(srtp) == 0 && ($var(rtp) != "rtp/avp" || $var(key) > 0)`, `t_reply("488", "Outside Profile");`)
	// A 2xx's keys are checked before its answer.
	inOrder(t, "onreply_route", block(t, cfg, "onreply_route {"), "#!ifdef WITH_SRTP", "route(ANSWER_KEYS);", "$var(keys) = $rc;", "#!endif",
		"#!ifdef WITH_DTLS", "if ($var(keys) == 1) {", "route(ANSWER_DTLS);", "$var(keys) = $rc;", "#!endif", "if ($var(keys) != 1) {",
		"G2-DROP 2xx-answer-keys", "route(RECORD_DELETE);", "route(NO_ANSWER);", "drop;", `rtpengine_answer("$var(afl) `)
	inOrder(t, "route[ANSWER_KEYS]", block(t, cfg, "route[ANSWER_KEYS]"), "$var(an_key) = 0;", "$var(an_savp) = 0;", "$var(an_form) = 1;", "while (")
}

// Only with WITH_UPDATE_REFRESH does an UPDATE go on, and only without a
// body; off, every UPDATE gets 488.
func TestG2ConfigUpdateRefresh(t *testing.T) {
	inOrder(t, "route[IN_DIALOG]", block(t, code(kamailio.G2), "route[IN_DIALOG]"), `if (is_method("UPDATE"))`,
		"#!ifdef WITH_UPDATE_REFRESH", "if (!has_body() && loose_route())", "t_relay();", "#!endif", `sl_send_reply("488"`)
}

// With WITH_FORK, an initial INVITE whose R-URI is in fork, read once, gets
// a second branch before t_relay, each branch with an offer of its own,
// and every branch must pass the UA list checks.
func TestG2ConfigFork(t *testing.T) {
	cfg := code(kamailio.G2)
	inOrder(t, "route[INITIAL_INVITE]", block(t, cfg, "route[INITIAL_INVITE]"), "#!ifdef WITH_FORK",
		"$var(fk) = $sht(fork=>$ru);", `$var(ofl) = $shv(ngf) + " via-branch=next";`, "#!endif", "rtpengine_offer(\"$var(ofl) ",
		"#!ifdef WITH_FORK", "append_branch(\"$var(fk)\");", `t_on_branch("FORK_OFFER");`, "#!endif", "if (!t_relay())")
	if n := strings.Count(cfg, "$sht(fork=>"); n != 2 {
		t.Errorf("g2.cfg reads fork %d times, want twice: the check and the one read", n)
	}
	inOrder(t, "branch_route[FORK_OFFER]", block(t, cfg, "branch_route[FORK_OFFER]"), "if ($T_branch_idx == 0)", "return;",
		"-o$T_branch_idx", `rtpengine_offer("$shv(ngf) via-branch=auto-next `, "drop;", `set_body("$var(new)", "application/sdp");`)
	// The branch that answers is the callee; one branch's failure is not.
	inOrder(t, "onreply_route", block(t, cfg, "onreply_route {"), "#!ifdef WITH_FORK", "if ($dlg_var(fk) != $null && $T_req($tt) == $null)",
		`$var(afl) = $shv(ngf) + " via-branch=1";`, "#!endif", `rtpengine_answer("$var(afl) `)
	inOrder(t, "route[INVITE_EVIDENCE]", block(t, cfg, "route[INVITE_EVIDENCE]"), ":cf) = 1;", "#!ifdef WITH_FORK",
		"route(FORK_EVIDENCE);", "if ($rc != 1)", "return 1;", "#!endif", "$sht(evd=>$var(h):tt) = $tt;")
	inOrder(t, "route[FORK_EVIDENCE]", block(t, cfg, "route[FORK_EVIDENCE]"), "if ($rs < 200 || $tt == $null)", "return -1;",
		"$sht(evd=>$var(h):fx) = $var(fs);", "return -1;", "$sht(evd=>$var(h):ea) = $var(fs);", "$sht(evd=>$var(h):ef) = $null;", "return 1;")
	// A branch that goes after one that could not undoes that one's ns; a
	// further branch is checked against the caller and the first branch.
	inOrder(t, "onsend_route", block(t, cfg, "onsend_route {"), "$var(bs_first) = 0;", "$sht(evd=>$(ci{s.md5}):ea) = $var(bs_ea);",
		"$var(bs_first) = 1;", "#!ifdef WITH_FORK", "$sht(evd=>$(ci{s.md5}):ns) = $null;", "#!endif", "#!ifdef WITH_FORK",
		"$var(bs_first) == 0", `if (!allow_address("1", "$sndto(ip)", "$sndto(port)"))`, "drop;", "G2-SHARED-ADDRESS", "drop;",
		"$sht(evd=>$(ci{s.md5}):ef) = $var(bs_ea);", "#!endif")
}

// The Contact alias is an option: off, g2.cfg neither loads nathelper nor
// marks a side; on, a side gets its alias only once its mark is written,
// so that its 481 is no evidence, and the alias Kamailio added, the last,
// is the one used.
func TestG2ConfigNatAlias(t *testing.T) {
	cfg := code(kamailio.G2)
	off := optionsOff(cfg)
	for _, w := range []string{"nathelper", "nat_uac_test", "contact_alias", "handle_ruri_alias", "caal", "eaal", "G2-ALIAS-481", "#!"} {
		if strings.Contains(off, w) {
			t.Errorf("g2.cfg has %s outside a WITH_NAT_ALIAS block", w)
		}
	}
	if n, m := strings.Count(cfg, "handle_ruri_alias("), strings.Count(cfg, `handle_ruri_alias("1");`); n != 4 || m != n {
		t.Errorf(`g2.cfg calls handle_ruri_alias %d times, %d of them with "1"; want 4, each with "1"`, n, m)
	}
	inOrder(t, "route[INITIAL_INVITE]", block(t, cfg, "route[INITIAL_INVITE]"), `allow_address("1", "$si", "$sp")`,
		"$var(al_c) = 0;", "set_contact_alias()", "$var(al_c) = 1;", "route(PROFILE)", "route(ADMIT)")
	inOrder(t, "route[RECORD_CALL]", block(t, cfg, "route[RECORD_CALL]"), "route(CLEAR_RECORD);", "if ($var(al_c) == 1)",
		"$sht(evd=>$var(h):caal) = 1;", "if ($sht(evd=>$var(h):caal) == $null)", "return -1;")
	inOrder(t, "onreply_route", block(t, cfg, "onreply_route {"), `if (nat_uac_test("1"))`, "route(CONTACT_ALIAS);", "route(INVITE_EVIDENCE);")
	// A re-INVITE's alias goes in before loose_route, where the dialog
	// module takes its Contact.
	inOrder(t, "route[IN_DIALOG]", block(t, cfg, "route[IN_DIALOG]"), `if (is_method("INVITE") && nat_uac_test("19"))`,
		"route(CONTACT_ALIAS);", `if (is_method("INVITE") && loose_route())`)
	if strings.Contains(block(t, cfg, "route[REINVITE]"), "contact_alias") {
		t.Error("route[REINVITE] adds an alias after loose_route")
	}
	inOrder(t, "route[CONTACT_ALIAS]", block(t, cfg, "route[CONTACT_ALIAS]"), "$sht(evd=>$var(h):caal) = 1;", "== $null", "return 1;",
		"$sht(evd=>$var(h):eaal) = 1;", "== $null", "return 1;", "set_contact_alias();")
	inOrder(t, "route[BYE_EVIDENCE]", block(t, cfg, "route[BYE_EVIDENCE]"), "$sht(evd=>$var(h):eaal) != $null", "G2-ALIAS-481 side=e",
		"return 1;", ":er) = $TV(Sm);", "$sht(evd=>$var(h):caal) != $null", "G2-ALIAS-481 side=c", "return 1;", `in_list("$cs=1"`)
	for _, where := range []string{"route[BYE]", "route[REINVITE]"} {
		inOrder(t, where, block(t, cfg, where), `handle_ruri_alias("1");`, "t_relay")
	}
	inOrder(t, "route[IN_DIALOG]", block(t, cfg, "route[IN_DIALOG]"), `if (is_method("UPDATE"))`, "loose_route()",
		`handle_ruri_alias("1");`, "t_relay();")
}

func TestCodeKeepsPreprocessorLines(t *testing.T) {
	got := code([]byte("# comment\n#!subst \"/a/b/\"\n  !!import_file \"x.cfg\"\nchildren=2\n"))
	if want := "#!subst \"/a/b/\"\n  !!import_file \"x.cfg\"\nchildren=2\n"; got != want {
		t.Errorf("code kept %q, want %q", got, want)
	}
}

func TestG2ConfigSettings(t *testing.T) {
	modules, params := settings(t, optionsOff(code(kamailio.G2)))
	slices.Sort(modules)
	want := []string{"cfg_rpc", "ctl", "db_postgres", "dialog", "htable", "kex", "maxfwd", "mqueue", "permissions", "pv", "rr", "rtimer", "rtpengine",
		"sanity", "sdpops", "siputils", "sl", "sqlops", "textops", "textopsx", "tm", "tmx", "xlog"}
	if !slices.Equal(modules, want) {
		t.Errorf("g2.cfg loads %q, want %q", modules, want)
	}
	wantParams := map[string][]string{
		"core.debug":                       {"2"},
		"core.log_stderror":                {"yes"},
		"core.children":                    {"2"},
		"core.disable_tcp":                 {"yes"},
		"core.auto_aliases":                {"no"},
		"core.route_locks_size":            {"1024"},
		"core.onsend_route_reply":          {"yes"},
		"core.use_dns_failover":            {"0"},
		"core.max_while_loops":             {"100"},
		"tm.fr_inv_timer":                  {"120000"},
		"tm.max_inv_lifetime":              {"180000"},
		"tm.wt_timer":                      {"32000"},
		"tm.reply_relay_mode":              {"0"},
		"tm.cancel_b_method":               {"1"},
		"tm.restart_fr_on_each_reply":      {"1"},
		"dialog.default_timeout":           {"14400"},
		"dialog.timeout_noreset":           {"1"},
		"dialog.send_bye":                  {"1"},
		"dialog.timer_procs":               {"1"},
		"dialog.early_timeout":             {"200"},
		"dialog.noack_timeout":             {"60"},
		"dialog.db_mode":                   {"1"},
		"dialog.db_url":                    {"postgres://kamailio@/kamailio"},
		"db_postgres.timeout":              {"2"},
		"db_postgres.retries":              {"0"},
		"db_postgres.con_param":            {"connect_timeout=2"},
		"dialog.profiles_with_value":       {"epoch"},
		"sqlops.sqlcon":                    {"dlg=>postgres://kamailio@/kamailio"},
		"rtpengine.db_url":                 {"postgres://kamailio@/kamailio"},
		"rtpengine.setid_avp":              {"$avp(setid)"},
		"rtpengine.ping_interval":          {"0"},
		"rtpengine.ping_mode":              {"0"},
		"rtpengine.rtpengine_tout_ms":      {"1000"},
		"rtpengine.rtpengine_retr":         {"5"},
		"rtpengine.hash_table_tout":        {"16200"},
		"rtpengine.rtpengine_allow_op":     {"0"},
		"rtpengine.rtpengine_disable_tout": {"60"},
		"rtpengine.read_sdp_pv":            {"$var(sdp)"},
		"rtpengine.write_sdp_pv":           {"$var(new)"},
		"rtpengine.rtp_inst_pvar":          {"$avp(rtpinst)"},
		"htable.htable":                    {"cand=>size=8;", "tok=>size=2;", "admb=>size=8;initval=0;", "adme=>size=8;initval=0;", "callset=>size=8;autoexpire=16200;", "delp=>size=8;", "dels=>size=8;", "delr=>size=8;", "ans=>size=8;autoexpire=16200;", "rst=>size=8;autoexpire=64;", "pof=>size=8;autoexpire=16200;", "resf=>size=8;initval=0;", "resu=>size=8;initval=0;", "rbk1=>size=8;initval=0;", "rbk0=>size=8;initval=0;", "evd=>size=14;autoexpire=16200;", "evo=>size=8;", "evt=>size=8;", "evl=>size=8;autoexpire=64;", "endc=>size=4;"},
		"mqueue.mqueue":                    {"name=delnew", "name=delretry", "name=delgc"},
		"pv.shvset":                        {"auth_ready=i:0", "admfault=i:0", "delmax=i:600000", "gct=i:0", "swept=i:0", "swe=i:-1", "swi=i:-1", "kept=i:1", "ngf=s:replace-origin", "delround=i:0"},
		"rtimer.timer":                     {"name=del;interval=1;mode=1;", "name=now;interval=1;mode=1;"},
		"rtimer.exec":                      {"timer=del;route=SEND_DELETES", "timer=now;route=EVT_NOW"},
		"permissions.address_file":         {"/etc/kamailio/dra-voip/ua.list"},
		"permissions.load_backends":        {"1"},
		"ctl.binrpc":                       {"unix:/run/kamailio/kamailio_ctl"},
		"ctl.mode":                         {"0660"},
	}
	for k, v := range params {
		if _, ok := wantParams[k]; !ok {
			t.Errorf("g2.cfg sets %s to %q; want it unset", k, v)
		}
	}
	for k, w := range wantParams {
		if !slices.Equal(params[k], w) {
			t.Errorf("g2.cfg sets %s to %q, want %q", k, params[k], w)
		}
	}
}

// The gate state must be empty after a restart, so that every set starts
// closed. Kamailio master's fpath and reloadat would load a table at startup.
func TestG2ConfigHtables(t *testing.T) {
	_, params := settings(t, optionsOff(code(kamailio.G2)))
	if v, ok := params["htable.db_url"]; ok {
		t.Errorf("htable has a database: %q", v)
	}
	tables := map[string]string{}
	for _, def := range params["htable.htable"] {
		name, attrs, _ := strings.Cut(def, "=>")
		tables[name] = attrs
		for a := range strings.SplitSeq(attrs, ";") {
			key, _, _ := strings.Cut(a, "=")
			if slices.Contains([]string{"dbtable", "dbmode", "dmqreplicate", "fpath", "reloadat"}, key) {
				t.Errorf("htable %s sets %s: %q", name, key, attrs)
			}
		}
	}
	// A key stays until it is changed on purpose; a missing one reads as $null.
	for _, name := range []string{"cand", "tok", "delp", "dels", "delr", "evo", "evt", "endc"} {
		attrs, ok := tables[name]
		if !ok || strings.Contains(attrs, "autoexpire") || strings.Contains(attrs, "initval") {
			t.Errorf("htable %s is %q (defined %v), want it without autoexpire and initval", name, attrs, ok)
		}
	}
	// The executor creates both keys of a set; an expiry would reset one.
	for _, name := range []string{"admb", "adme"} {
		if tables[name] != "size=8;initval=0;" {
			t.Errorf("htable %s is %q, want size=8;initval=0;", name, tables[name])
		}
	}
	// A callee resends a re-INVITE's final failure for up to 32 s (Timer H),
	// and tm drops a copy that comes once the transaction ended, wt_timer
	// after that reply. The restore's mark must outlive the transaction.
	exp, _ := strings.CutPrefix(tables["rst"], "size=8;autoexpire=")
	s, err := strconv.Atoi(strings.TrimSuffix(exp, ";"))
	if err != nil {
		t.Fatalf("htable rst is %q: %v", tables["rst"], err)
	}
	wt, err := strconv.Atoi(params["tm.wt_timer"][0])
	if err != nil {
		t.Fatalf("tm.wt_timer: %v", err)
	}
	if s*1000 <= wt {
		t.Errorf("htable rst is %q, want an autoexpire above tm.wt_timer, %d ms", tables["rst"], wt)
	}
}

func TestG2ConfigRules(t *testing.T) {
	cfg := code(kamailio.G2)
	// No rtpengine_manage, which deletes on its own, and no set but the
	// database's: never set 0.
	for _, bad := range []string{"rtpengine_manage", "set_rtpengine_set", "setid_default", "rtpengine_sock"} {
		if strings.Contains(cfg, bad) {
			t.Errorf("g2.cfg uses %s", bad)
		}
	}
	// "x == $null" asks whether x is undefined, and a $var never is: it
	// holds 0 for a null.
	if m := regexp.MustCompile(`\$var\([^)]*\) [!=]= \$null`).FindAllString(cfg, -1); m != nil {
		t.Errorf("g2.cfg compares a $var with $null: %q", m)
	}
	// The script's integers are signed 32-bit.
	for _, n := range regexp.MustCompile(`[0-9]+`).FindAllString(cfg, -1) {
		if _, err := strconv.ParseUint(n, 10, 31); err != nil {
			t.Errorf("g2.cfg has the integer %s, which is not below 2^31", n)
		}
	}
}

func TestG2ConfigInitialInvite(t *testing.T) {
	cfg := code(kamailio.G2)
	req := block(t, cfg, "request_route")
	if !strings.HasPrefix(strings.TrimSpace(req), `if (is_method("CANCEL"))`) {
		t.Errorf("request_route does not start with the CANCEL block:\n%s", req[:min(len(req), 200)])
	}
	for _, bad := range []string{"rtpengine_", "loose_route", "$dlg_var"} {
		if strings.Contains(block(t, req, `is_method("CANCEL")`), bad) {
			t.Errorf("the CANCEL block uses %s", bad)
		}
	}
	inOrder(t, "request_route", req, "if (has_totag())", `if (!is_method("INVITE"))`, "route(INITIAL_INVITE)")
	// A caller off the UA address list gets no transaction. The transaction
	// exists before anything else, and no set is chosen before the executor
	// has opened the gate.
	inOrder(t, "route[INITIAL_INVITE]", block(t, cfg, "route[INITIAL_INVITE]"),
		"loose_route()", "t_precheck_trans()", "t_check_trans()", "exit;", "t_check_trans()",
		`if (!allow_address("1", "$si", "$sp"))`, "G2-FORBIDDEN", `sl_send_reply("403"`, "exit;", "t_newtran()",
		"if ($shv(auth_ready) != 1)", `append_to_reply("Retry-After: `, `t_reply("503"`, "exit;", "route(PROFILE)", "route(SELECT_SET)")
}

// The witness read closes a set only when its admb and adme counts are
// equal, so every count that took effect must pair up (decision 8).
func TestG2ConfigAdmit(t *testing.T) {
	cfg := code(kamailio.G2)
	adm := block(t, cfg, "route[ADMIT]")
	for _, c := range []string{"admb=>", "adme=>"} {
		if n, m := strings.Count(cfg, c), strings.Count(adm, c); n != m+1 {
			t.Errorf("%s occurs %d times outside route[ADMIT] and its modparam", c, n-m-1)
		}
	}
	nb, ne := strings.Count(adm, "admb=>"), strings.Count(adm, "adme=>")
	if nb != 1 || ne != 2 || strings.Count(adm, "$shtinc(admb=>") != 1 || strings.Count(adm, "$shtinc(adme=>") != 2 {
		t.Errorf("route[ADMIT] uses admb %d and adme %d times; want one begin and two ends, all $shtinc", nb, ne)
	}
	// The begin comes before the candidate check.
	inOrder(t, "route[ADMIT]", adm, "$var(nb) = 0;", "$var(nb) = $shtinc(admb=>$var(set));", "if ($var(nb) < 1)",
		"$sht(cand=>$var(set))", "$dlg_var(dra) = ", "dlg_manage()", "$var(ne) = $shtinc(adme=>$var(set));", "return 1;")
	fault := block(t, adm, "if ($var(nb) < 1)")
	if strings.Join(strings.Fields(fault), " ") != "$shv(admfault) = 1; return -2;" {
		t.Errorf("a begin below 1 must only set admfault and return -2:\n%s", fault)
	}
	withdraw := block(t, adm, `!= "1")`)
	// Each end counts once: a null end sets admfault and is not retried.
	for where, after := range map[string]string{
		"withdraw": withdraw[strings.Index(withdraw, "$shtinc(adme=>"):],
		"end":      adm[strings.LastIndex(adm, "$shtinc(adme=>"):],
	} {
		inOrder(t, where, strings.Join(strings.Fields(after), " "),
			"$shtinc(adme=>$var(set)); if ($var(ne) < 1) { $shv(admfault) = 1; }", "return")
	}
	// From the begin to the last end, no way out but the two above.
	between := adm[strings.Index(adm, "$shtinc(admb=>"):strings.LastIndex(adm, "$shtinc(adme=>")]
	between = strings.Replace(strings.Replace(between, fault, "", 1), withdraw, "", 1)
	for _, bad := range []string{"exit", "drop", "t_reply", "sl_send_reply", "send_reply", "return"} {
		if strings.Contains(between, bad) {
			t.Errorf("route[ADMIT] has %s between its begin and its end:\n%s", bad, between)
		}
	}

	inv := block(t, cfg, "route[INITIAL_INVITE]")
	inOrder(t, "route[INITIAL_INVITE]", inv, "if ($shv(auth_ready) != 1)", "route(SELECT_SET)", "route(ADMIT)",
		"record_route()", "$avp(setid) = $var(set);", "rtpengine_offer(", "t_relay()")
	_, flags, _ := strings.Cut(inv, `rtpengine_offer("`)
	flags, _, _ = strings.Cut(flags, `")`)
	for _, f := range []string{"dra-proto=2", "dra-claim-uid=$var(claim)", "dra-relay-epoch=$var(epoch)", "dra-request-id=$var(rid)"} {
		if !slices.Contains(strings.Fields(flags), f) {
			t.Errorf("the offer's flags %q have no %s", flags, f)
		}
	}
}

// A failed offer records a delete for its set and tries another set, until
// an offer gets no reply or no candidate is left.
func TestG2ConfigReselect(t *testing.T) {
	cfg := code(kamailio.G2)
	inOrder(t, "route[INITIAL_INVITE]", block(t, cfg, "route[INITIAL_INVITE]"), "$var(offers) = 0;", "while (1)",
		"route(SELECT_SET)", "if ($var(set) == 0)", `t_reply("503"`, "route(ADMIT)", "$avp(rtpinst) = $null;",
		"rtpengine_offer(", "break;", "route(RECORD_DELETE);", "if ($avp(rtpinst) == $null", "$sel(cfg_get.rtpengine.rtpengine_tout_ms)", `t_reply("503"`, "exit;", "t_relay()")
	inOrder(t, "route[SELECT_SET]", block(t, cfg, "route[SELECT_SET]"), "$sht(dels=>$var(dk)) == $null", "$var(set) = $var(s);")
	inOrder(t, "route[RECORD_DELETE]", block(t, cfg, "route[RECORD_DELETE]"), "$var(ci) = $ci;", "$var(ft) = $ft;",
		"$var(cs) = $(cs{s.int});", "route(KEEP_DELETE);")
	rec := block(t, cfg, "route[KEEP_DELETE]")
	inOrder(t, "route[KEEP_DELETE]", rec, `$var(dr) = "d";`, `sht_lock("dels=>$var(dk)")`, "if ($sht(dels=>$var(dk)) == $null)",
		"$sht(delp=>$var(dk)) = ", "$sht(dels=>$var(dk)) = 1;", `sht_unlock("dels=>$var(dk)")`)
	_, params, _ := strings.Cut(rec, "$sht(delp=>$var(dk)) = ")
	params, _, _ = strings.Cut(params, "\n")
	for _, f := range []string{"$var(claim)", "$var(epoch)", "-$var(dr):", "$var(ft)", "$var(ci)"} {
		if !strings.Contains(params, f) {
			t.Errorf("the delete's parameters %s have no %s", params, f)
		}
	}
}

// A call's evidence record is written after its offer and before its
// INVITE goes out, and a Call-ID that has one is offered no more.
func TestG2ConfigCallRecord(t *testing.T) {
	cfg := code(kamailio.G2)
	inOrder(t, "route[INITIAL_INVITE]", block(t, cfg, "route[INITIAL_INVITE]"), "route(PROFILE)",
		"if ($sht(evd=>$(ci{s.md5}):ep) != $null)", `t_reply("400"`, "exit;", "route(SELECT_SET)", "rtpengine_offer(",
		"route(RECORD_CALL)", "if ($rc != 1)", "route(RECORD_DELETE)", `t_reply("500"`, "exit;", "t_relay()")
	// The count comes first: a record always has its count, and the one
	// count that may not have taken effect leaves no record.
	inOrder(t, "route[RECORD_CALL]", block(t, cfg, "route[RECORD_CALL]"), "$var(n) = $shtinc(evo=>", "if ($var(n) < 1)",
		"return -1;", "route(CLEAR_RECORD);", "$sht(evd=>$var(h):ep) = ", "return -1;")
	// The other one counts a call again when a late reply shows a proxy.
	inOrder(t, "route[LATE_REPLY]", block(t, cfg, "route[LATE_REPLY]"), "$sht(evl=>$var(lk)) = $null;", "$var(ln) = $shtinc(evo=>", "G2-EVIDENCE-COUNT-LOST")
	inOrder(t, "route[LATE_KEY]", block(t, cfg, "route[LATE_KEY]"), "$via0(branch)", "{s.select,0,.}", "{s.select,1,.}")
	inOrder(t, "route[INVITE_EVIDENCE]", block(t, cfg, "route[INVITE_EVIDENCE]"), "route(KEEP_FAILURE);", "if ($rc == 1) {", ":ee) = $TV(Sm);")
	inOrder(t, "onreply_route", block(t, cfg, "onreply_route {"), "route(LATE_REPLY);", "G2-DROP reply-no-transaction", "route(INVITE_EVIDENCE);")
	if n := strings.Count(cfg, "$shtinc(evo=>"); n != 2 {
		t.Errorf("g2.cfg counts a call in evo in %d places, want two", n)
	}
	// Every item a record may hold but ep is removed.
	items := map[string]bool{}
	for _, m := range regexp.MustCompile(`\$sht\(evd=>[^\s;]*?:([a-z]+)\)\s*=[^=]`).FindAllStringSubmatch(cfg, -1) {
		items[m[1]] = true
	}
	delete(items, "ep")
	clear := block(t, cfg, "route[CLEAR_RECORD]")
	for item := range items {
		if !strings.Contains(clear, "$sht(evd=>$(ci{s.md5}):"+item+") = $null;") {
			t.Errorf("route[CLEAR_RECORD] does not remove %s", item)
		}
	}
}

// The callee's address is written once, where tm sends the initial INVITE
// of a recorded call, if it is on the UA address list and not the
// caller's; else the INVITE is never sent. Each address has its transport.
func TestG2ConfigCalleeAddress(t *testing.T) {
	cfg := code(kamailio.G2)
	send := block(t, cfg, "onsend_route {")
	inOrder(t, "onsend_route", send, "is_request()", `is_method("INVITE")`, "!has_totag()", "$sht(evd=>$(ci{s.md5}):ep) != $null",
		"$sht(evd=>$(ci{s.md5}):ea) == $null", "$var(bs_ip) = $_s($sndto(sproto):$sndto(ip));",
		"$var(bs_to) = $_s($var(bs_ip):$sndto(port));", "$var(bs_ea) = $var(bs_to);",
		`if (allow_address("2", "$sndto(ip)", "0"))`, "$var(bs_ea) = $var(bs_ip);",
		`if (!allow_address("1", "$sndto(ip)", "$sndto(port)"))`, "} else if ($var(bs_caip) == $var(bs_ip)",
		"} else {", "$sht(evd=>$(ci{s.md5}):ea) = $var(bs_ea);",
		"if ($sht(evd=>$(ci{s.md5}):ea) == $null)", "$sht(evd=>$(ci{s.md5}):ns) = 1;", "drop;")
	// WITH_FORK moves it to the branch that answers (TestG2ConfigFork).
	if off := optionsOff(cfg); strings.Count(off, ":ea) = ")-strings.Count(off, ":ea) = $null;") != 1 {
		t.Errorf("g2.cfg writes ea %d times outside WITH_FORK, want once, in onsend_route", strings.Count(off, ":ea) = "))
	}
	// onsend_route shares $var with the INVITE route that calls t_relay.
	for _, v := range regexp.MustCompile(`\$var\(([^)]*)\)`).FindAllStringSubmatch(send, -1) {
		if !strings.HasPrefix(v[1], "bs_") {
			t.Errorf("onsend_route uses $var(%s), want only bs_ names", v[1])
		}
	}
	if strings.Contains(cfg, "$_s($si:$sp)") || strings.Contains(cfg, "$rd:$rp") {
		t.Error("g2.cfg has an address without its transport, or the R-URI's as the callee's")
	}
}

// Group 1 of the UA address list says who may call or be called, by port;
// group 2 only whether a side is known by its IP alone, so the source of a
// message is compared with a side's address in both forms.
func TestG2ConfigAddressForms(t *testing.T) {
	cfg := code(kamailio.G2)
	asks := map[string]bool{
		`allow_address("1", "$si", "$sp")`:                 true,
		`allow_address("1", "$sndto(ip)", "$sndto(port)")`: true,
		`allow_address("2", "$si", "0")`:                   true,
		`allow_address("2", "$sndto(ip)", "0")`:            true,
	}
	for _, ask := range regexp.MustCompile(`allow_address\("[^"]*", "[^"]*", "[^"]*"\)`).FindAllString(cfg, -1) {
		if !asks[ask] {
			t.Errorf("g2.cfg asks %s, want group 1 with the port or group 2 with port 0", ask)
		}
	}
	inOrder(t, "route[RECORD_CALL]", block(t, cfg, "route[RECORD_CALL]"), `if (allow_address("2", "$si", "0"))`,
		"$sht(evd=>$var(h):ca) = $_s($proto:$si);", "} else {", "$sht(evd=>$var(h):ca) = $_s($proto:$si:$sp);")
	compares := regexp.MustCompile(`(\$_s\(\$proto:\$si(?::\$sp)?\)|\$var\([a-z]+\)) [!=]= \$sht\(evd=>\$var\(h\):(ca|ea)\)`)
	for _, line := range strings.Split(cfg, "\n") {
		forms := map[string]bool{}
		for _, m := range compares.FindAllStringSubmatch(line, -1) {
			forms[m[1]+" "+m[2]] = true
		}
		for _, side := range []string{"ca", "ea"} {
			full := forms["$_s($proto:$si:$sp) "+side] || forms["$var(from) "+side]
			ip := forms["$_s($proto:$si) "+side] || forms["$var(ip) "+side]
			if full != ip {
				t.Errorf("g2.cfg compares a source with %s in one form only: %s", side, strings.TrimSpace(line))
			}
		}
	}
	// A side's BYE and the caller's ACK count only from the side's address.
	for _, c := range []struct{ where, side, item string }{
		{"route[BYE]", "ca", "cb"}, {"route[BYE]", "ea", "eb"}, {"route[IN_DIALOG]", "ca", "ak"},
	} {
		inOrder(t, c.where, block(t, cfg, c.where), "if ($_s($proto:$si:$sp) == $sht(evd=>$var(h):"+c.side+")",
			"$sht(evd=>$var(h):"+c.item+") = ", "} else {", `$var(item) = "`+c.item+`";`, "route(EVIDENCE_SOURCE);")
	}
	if n := strings.Count(cfg, "$var(ip) = $_s($proto:$si);"); n != 1 || !strings.Contains(cfg, "$var(from) = $_s($proto:$si:$sp);") {
		t.Errorf("g2.cfg sets $var(ip) %d times, want once next to $var(from)", n)
	}
}

// An offer every gate would refuse gets 488 before any set is tried, so it
// leaves no count, offer or pending delete behind.
func TestG2ConfigProfile(t *testing.T) {
	cfg := code(kamailio.G2)
	inOrder(t, "route[INITIAL_INVITE]", block(t, cfg, "route[INITIAL_INVITE]"),
		"t_newtran()", "if ($shv(auth_ready) != 1)", "route(PROFILE)", "route(SELECT_SET)")
	prof := strings.Replace(block(t, cfg, "route[PROFILE]"), "route(SDES_KEY);", block(t, cfg, "route[SDES_KEY]"), 1)
	if n := strings.Count(prof, `t_reply("488"`); n != 3 {
		t.Errorf("route[PROFILE] has %d 488 replies, want 3", n)
	}
	for _, bad := range []string{"$sht", "rtpengine_", "route("} {
		if strings.Contains(prof, bad) {
			t.Errorf("route[PROFILE] uses %s", bad)
		}
	}
}

// A call joins the profile of its set's Claim UID and epoch only once that
// set's offer succeeded.
func TestG2ConfigEpochProfile(t *testing.T) {
	cfg := code(kamailio.G2)
	if n := strings.Count(cfg, "set_dlg_profile("); n != 1 {
		t.Errorf("g2.cfg calls set_dlg_profile %d times, want 1", n)
	}
	offered := block(t, block(t, cfg, "route[INITIAL_INVITE]"), "if ($var(offered) == 1)")
	inOrder(t, "the successful offer", offered, `set_dlg_profile("epoch", "$var(claim):$var(epoch)");`, "break;")
}

func TestG2ConfigEarlyAnswer(t *testing.T) {
	reply := block(t, code(kamailio.G2), "onreply_route {")
	inOrder(t, "onreply_route", reply, "$rs >= 101 && $rs <= 199", `is_present_hf("RSeq")`, "drop;",
		"remove_body();", `remove_hf("Content-Type");`, "return;",
		"if ($rs >= 300)", "remove_body();", `remove_hf("Content-Type");`, "return;", "drop;")
	// Every drop says why in the log.
	if n, m := strings.Count(reply, "drop;"), strings.Count(reply, `xlog("L_NOTICE", "G2-DROP `); n != m {
		t.Errorf("onreply_route has %d drops and %d G2-DROP log lines", n, m)
	}
}

// A 2xx gets the relay's answer once its transaction and the call's set are
// found and the call is not being deleted; a first answer that fails
// records the delete.
func TestG2ConfigAnswer(t *testing.T) {
	reply := block(t, code(kamailio.G2), "onreply_route {")
	inOrder(t, "onreply_route", reply, "!t_check_trans() && $sht(ans=>$var(h):$cs:$tt) == $null", "route(NO_ANSWER);", "drop;",
		"route(INVITE_EVIDENCE);")
	inOrder(t, "onreply_route", reply, "if ($rs >= 300)", "return;", "$sht(callset=>$(ci{s.md5})) == $null", "drop;",
		"!t_check_trans() && $sht(ans=>$var(ak)) == $null", "drop;", "$sht(ans=>$var(ak)) != $var(ar)", "drop;",
		"$sht(ans=>$var(ak)) == $null && $sht(dels=>$var(dk)) != $null", "drop;", "$avp(setid) = $var(set);",
		"rtpengine_answer(", "if ($sht(ans=>$var(ak)) == $null)", "route(RECORD_DELETE);", "route(NO_ANSWER);", "drop;", "drop;", "$sht(ans=>$var(ak)) = $var(ar);")
	_, flags, _ := strings.Cut(reply, `rtpengine_answer("`)
	flags, _, _ = strings.Cut(flags, `")`)
	for _, f := range []string{"dra-proto=2", "dra-claim-uid=$var(claim)", "dra-relay-epoch=$var(epoch)", "dra-request-id=$var(rid)"} {
		if !slices.Contains(strings.Fields(flags), f) {
			t.Errorf("the answer's flags %q have no %s", flags, f)
		}
	}
}

// read_sdp_pv makes every offer and answer send $var(sdp), which keeps its
// value from the last message, so each is right after its own assignment.
// write_sdp_pv leaves the relay's SDP in $var(new), for the route to set.
func TestG2ConfigSDPVar(t *testing.T) {
	cfg := code(kamailio.G2)
	calls := regexp.MustCompile(`rtpengine_(offer|answer)\(`)
	for _, head := range regexp.MustCompile(`(?m)^\S.*\{$`).FindAllString(cfg, -1) {
		b := block(t, cfg, head)
		prev := 0
		for _, c := range calls.FindAllStringIndex(b, -1) {
			if !strings.Contains(b[prev:c[0]], "$var(sdp) = ") {
				t.Errorf("%s calls %s without setting $var(sdp) first", head, b[c[0]:c[1]])
			}
			prev = c[1]
		}
	}
	inOrder(t, "route[INITIAL_INVITE]", block(t, cfg, "route[INITIAL_INVITE]"), "rtpengine_offer(", "break;",
		`set_body("$var(new)", "application/sdp");`, "t_relay()")
	inOrder(t, "onreply_route", block(t, cfg, "onreply_route {"), "rtpengine_answer(", "drop;", "drop;",
		`set_body("$var(new)", "application/sdp");`)
}

// A re-INVITE's offer follows its transaction, so tm answers a resent
// re-INVITE with the same 500 instead of offering again.
func TestG2ConfigReinvite(t *testing.T) {
	re := block(t, code(kamailio.G2), "route[REINVITE]")
	inOrder(t, "route[REINVITE]", re, "t_newtran()", "route(PROFILE)", "route(LEG)", "$avp(setid) = $var(set);",
		"rtpengine_offer(", "route(REINVITE_REJECTED);", `t_reply("500"`, "exit;", `set_body("$var(new)", "application/sdp");`,
		`t_on_failure("REINVITE_FAILED")`, "t_relay()")
	if _, after, _ := strings.Cut(re, "route(PROFILE)"); strings.Contains(after, "sl_") {
		t.Errorf("route[REINVITE] replies statelessly once its transaction exists:\n%s", after)
	}
}

// A restore runs once per failed re-INVITE, checks the record before it
// sends anything, and never runs for a dialog that is ending.
func TestG2ConfigRestore(t *testing.T) {
	cfg := code(kamailio.G2)
	// In the core reply route, under the Call-ID's lock, before tm.
	inOrder(t, "onreply_route", block(t, cfg, "onreply_route {"), `if ($rm != "INVITE")`, "return;",
		"if ($rs >= 300 && $T_req($tt) != $null)", "route(REINVITE_REJECTED);", `has_body("application/sdp")`)
	inOrder(t, "route[REINVITE_REJECTED]", block(t, cfg, "route[REINVITE_REJECTED]"),
		"if ($sht(rst=>$var(rk)) != $null)", "return 1;", "$sht(rst=>$var(rk)) = 1;", "$rs == 408 || $rs == 481", "return 1;",
		"$dlg(state)", "$sht(dels=>$var(dk)) != $null", "return 1;", "route(RESTORE)", "$var(r) = $rc;",
		"if ($var(r) == -4 || $var(r) == -5 || $var(r) == -6 || $var(r) == -7)", "$shtinc(resu=>$var(set))", `xlog("L_ERR", "G2-RESTORE-UNKNOWN `,
		"else if ($var(r) < 0)", "$shtinc(resf=>$var(set))", `xlog("L_ERR", "G2-RESTORE-FAILED `)
	inOrder(t, "route[ROLLBACK]", block(t, cfg, "route[ROLLBACK]"), "$avp(setid) = $var(set);", "rtpengine_query(",
		"$shtinc(rbk1=>$var(set))", "return 1;", "return -6;", "$shtinc(rbk0=>$var(set))", "is_request()", "return -7;",
		"route(RESTORE);", "return $rc;")
	inOrder(t, "route[RESTORE]", block(t, cfg, "route[RESTORE]"), "{s.sha256}", "return -1;",
		"$avp(setid) = $var(set);", "rtpengine_offer(", "return -2;", "rtpengine_answer(", "return -3;")
}

// A pending delete is retried at least until a disabled relay is retried
// with 10 s to spare, after two rounds of offers to four sets that time
// out, and one more second.
func TestG2ConfigDelmax(t *testing.T) {
	_, params := settings(t, optionsOff(code(kamailio.G2)))
	n := func(key string) int {
		t.Helper()
		v, err := strconv.Atoi(params[key][0])
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		return v
	}
	low := (n("rtpengine.rtpengine_disable_tout")+10)*1000 + 2*4*n("rtpengine.rtpengine_tout_ms")*n("rtpengine.rtpengine_retr") + 1000
	// A removed delete must mislead no reader: the INVITE transaction may
	// relay a 2xx, which may be resent for 64*T1, an NG request may be
	// out, a revived dialog has 4 s, and two rounds.
	low = max(low, n("tm.max_inv_lifetime")+n("tm.wt_timer")+32000+n("rtpengine.rtpengine_tout_ms")*n("rtpengine.rtpengine_retr")+4000+2000)
	i := slices.IndexFunc(params["pv.shvset"], func(v string) bool { return strings.HasPrefix(v, "delmax=i:") })
	if i < 0 {
		t.Fatal("g2.cfg sets no delmax")
	}
	delmax, err := strconv.Atoi(strings.TrimPrefix(params["pv.shvset"][i], "delmax=i:"))
	if err != nil || delmax < low {
		t.Errorf("delmax %s, want at least %d ms", params["pv.shvset"][i], low)
	}
}

// The delete route takes the keys to send from queues, each loop well
// below max_while_loops, so it reaches every key whatever their number,
// and every new delete, resend and retry is queued. It sends no NG request
// and calls no route under a lock: an NG request may wait seconds.
func TestG2ConfigSendDeletes(t *testing.T) {
	cfg := code(kamailio.G2)
	if strings.Contains(cfg, "sht_iterator_start(") {
		t.Error("g2.cfg walks an htable")
	}
	bound := regexp.MustCompile(`while \(\$var\([a-z]+\) < ([0-9]+)[ )]`)
	for r, want := range map[string]int{"route[SEND_DELETES]": 2, "route[RECLAIM_DELETES]": 1, "route[RECLAIM_DELETE]": 1} {
		loops := strings.Count(block(t, cfg, r), "while (")
		if b := bound.FindAllStringSubmatch(block(t, cfg, r), -1); len(b) != loops || loops != want {
			t.Errorf("%s has %d loops, %d with a bound; want %d with one", r, loops, len(b), want)
		} else if slices.ContainsFunc(b, func(m []string) bool { n, _ := strconv.Atoi(m[1]); return n > 90 }) {
			t.Errorf("%s loops up to %q, want at most 90 each", r, b)
		}
	}
	// mq_size() returns -1 for an empty queue, which a condition reads as false.
	if regexp.MustCompile(`[^$]mq_size\(`).MatchString(cfg) {
		t.Error("g2.cfg calls mq_size(); want $mq_size")
	}
	inOrder(t, "route[KEEP_DELETE]", block(t, cfg, "route[KEEP_DELETE]"), "$sht(dels=>$var(dk)) = 1;", `sht_unlock(`, `mq_add("delnew"`)
	inOrder(t, "route[SEND_DELETE]", block(t, cfg, "route[SEND_DELETE]"), "$var(n) * 8 + 1;", `sht_unlock(`, `mq_add("delretry"`)
	inOrder(t, "route[RESEND_DELETE]", block(t, cfg, "route[RESEND_DELETE]"), "* 8 + 5;", `sht_unlock(`, `mq_add("delnew"`)
	for _, locked := range strings.Split(block(t, cfg, "route[SEND_DELETE]"), "sht_lock(")[1:] {
		locked, _, _ = strings.Cut(locked, "sht_unlock(")
		if strings.Contains(locked, "rtpengine_") || strings.Contains(locked, "route(") {
			t.Errorf("route[SEND_DELETE] sends or calls a route under a lock:\n%s", locked)
		}
	}
}

// Only the executor writes the end-calls marker. The script reads it by the
// call's set, Claim UID and epoch alone, which the key is; the INVITE route
// answers 480 last, and the failure route rewrites only a 487 that the
// caller's own CANCEL did not cause.
func TestG2ConfigEndCalls(t *testing.T) {
	cfg := code(kamailio.G2)
	if regexp.MustCompile(`\$sht\(endc=>[^\n]*\) = |sht_lock\("endc`).MatchString(cfg) {
		t.Error("g2.cfg writes endc")
	}
	for _, m := range regexp.MustCompile(`\$sht\(endc=>(.*?)\) != \$null`).FindAllStringSubmatch(cfg, -1) {
		if m[1] != "$var(set):$var(claim):$var(epoch)" && m[1] != "$var(ek)" {
			t.Errorf("g2.cfg reads endc by %q", m[1])
		}
	}
	inOrder(t, "event_route[dialog:start]", block(t, cfg, "event_route[dialog:start]"),
		"$var(ek) = $_s($(var(t){s.select,0,:}):$(var(t){s.select,1,:}):$(var(t){s.select,2,:}));", "$sht(endc=>$var(ek)) != $null", `dlg_set_timeout("4");`)
	inOrder(t, "route[INITIAL_INVITE]", block(t, cfg, "route[INITIAL_INVITE]"), "$sht(endc=>$var(set):$var(claim):$var(epoch)) != $null",
		"route(RECORD_DELETE);", "route(SETTLE);", "if (!t_is_canceled() && $T(reply_code) < 200)", `t_reply("480", "Temporarily Unavailable");`, "}\n\t\texit;")
	inOrder(t, "failure_route[INVITE_FAILED]", block(t, cfg, "failure_route[INVITE_FAILED]"), "route(RECORD_DELETE);",
		"$T_reply_code == 487 && !t_is_canceled() && $sht(endc=>$var(set):$var(claim):$var(epoch)) != $null", `t_reply("480", "Temporarily Unavailable");`)
}

// A settled call's dialog row becomes 5 by one synchronous UPDATE, in the
// process that settled it and before the count, with no value in the query
// but the row's two numbers. Another query, before a first 2xx and sent
// again once when it failed at once, has no value at all, the startup sweep
// reads the ended rows' dra variables only from the timer, the start looks
// for any call, and an INVITE for one from before the start by the MD5 of
// its Call-ID.
func TestG2ConfigSettledRow(t *testing.T) {
	cfg := code(kamailio.G2)
	for _, bad := range []string{"sql_query_async", "sql_xquery", "sql_pvquery"} {
		if strings.Contains(cfg, bad) {
			t.Errorf("g2.cfg uses %s", bad)
		}
	}
	if n := strings.Count(cfg, "sql_query("); n != 6 {
		t.Errorf("g2.cfg has %d sql_query calls, want 6", n)
	}
	inOrder(t, "worker-one-init", block(t, cfg, "event_route[core:worker-one-init]"),
		`sql_query("dlg", "SELECT 1 FROM dialog WHERE state <> 5 LIMIT 1", "kc")`, "$shv(kept) = 0;", "G2-READY")
	inOrder(t, "route[KEPT_CALL]", block(t, cfg, "route[KEPT_CALL]"), `!sql_query("dlg", "SELECT`, "md5(callid) = '$(ci{s.md5})'",
		`t_reply("500", "No Call Record");`, "$shv(kept) = 0;", `sql_result_free("kc");`, `t_reply("400", "Call-ID In Use");`)
	inOrder(t, "route[SEND_DELETES]", block(t, cfg, "route[SEND_DELETES]"), "if ($shv(swept) == 0)", "route(SWEEP_ENDED);", `mq_fetch("delnew")`)
	inOrder(t, "route[SWEEP_ENDED]", block(t, cfg, "route[SWEEP_ENDED]"), "WHERE d.state = 5 AND v.dialog_key = 'dra'",
		"route(KEEP_DELETE);", "$shv(swept) = 1;", `sql_result_free("swp");`)
	probe := `!sql_query("dlg", "WITH d AS (UPDATE dialog SET state = state WHERE false RETURNING 1) UPDATE dialog_vars SET dialog_value = dialog_value WHERE false")`
	inOrder(t, "onreply_route", block(t, cfg, "onreply_route {"), "$sht(ans=>$var(ak)) == $null && $T_req($tt) == $null) {",
		probe, ") / 1000000 >= 1000", probe, "G2-DROP 2xx-no-database", `t_reply("500", "No Call Record");`, "drop;", "rtpengine_answer(")
	inOrder(t, "route[SETTLE]", block(t, cfg, "route[SETTLE]"), "if ($var(st_won) == 0)", "if ($sht(evd=>$var(st_h):dh) != $null)",
		`sql_query("dlg", "UPDATE dialog SET state=5 WHERE hash_entry=$var(st_a) AND hash_id=$var(st_b)");`, "$var(st_q) = $rc;",
		"if ($var(st_q) < 0)", "G2-DLG-ROW-NOT-ENDED", "$shtdec(evo=>$var(st_t))")
	inOrder(t, "route[RECORD_CALL]", block(t, cfg, "route[RECORD_CALL]"), "$sht(evd=>$var(h):dh) = $_s($dlg(h_entry):$dlg(h_id));")
}

// A delete's parameters and resend time are written and removed only
// under the dels lock of its key, so that no removal of the key, under
// the same lock, leaves one without the other.
func TestG2ConfigDeleteLock(t *testing.T) {
	cfg := code(kamailio.G2)
	for _, w := range regexp.MustCompile(`\$sht\(del[pr]=>\$var\([a-z]+\)\) = `).FindAllStringIndex(cfg, -1) {
		before := cfg[:w[0]]
		lock := strings.LastIndex(before, `sht_lock("dels=>`)
		if lock < 0 || strings.Contains(before[lock:], "sht_unlock(") {
			t.Errorf("g2.cfg writes %q outside the dels lock", cfg[w[0]:w[1]])
		}
	}
	if strings.Contains(cfg, `sht_lock("delp`) || strings.Contains(cfg, `sht_lock("delr`) {
		t.Error("g2.cfg locks delp or delr")
	}
}

// A delete is removed only once it ended, deleted or abandoned, delmax
// after it was recorded or resent, and only under its key's lock. Each
// ending queues it for removal.
func TestG2ConfigReclaim(t *testing.T) {
	cfg := code(kamailio.G2)
	if n := len(regexp.MustCompile(`\$sht\(dels=>[^\n]*\) = \$null`).FindAllString(cfg, -1)); n != 1 {
		t.Errorf("g2.cfg removes dels keys in %d places, want 1", n)
	}
	inOrder(t, "route[RECLAIM_DELETE]", block(t, cfg, "route[RECLAIM_DELETE]"), `sht_lock("dels=>$var(k)");`, "route(DELETE_AGE);",
		"$var(v) mod 8 == 3 || $var(v) mod 8 == 4) && $var(age) >= $shv(delmax)", "$sht(dels=>$var(k)) = $null;",
		"$sht(delp=>$var(k)) = $null;", "$sht(delr=>$var(k)) = $null;", `sht_unlock("dels=>$var(k)");`)
	send := block(t, cfg, "route[SEND_DELETE]")
	if strings.Count(send, "route(QUEUE_RECLAIM);") != 2 || strings.Count(send, "* 8 + 3;") != 1 || strings.Count(send, "* 8 + 4;") != 4 {
		t.Errorf("route[SEND_DELETE] does not queue each delete it ends:\n%s", send)
	}
	inOrder(t, "route[SEND_DELETES]", block(t, cfg, "route[SEND_DELETES]"), `mq_fetch("delretry")`, "route(RECLAIM_DELETES);")
}

// The failure route is armed before the first offer and finds the call's
// set in an AVP, since it sees no $var.
func TestG2ConfigInviteFailure(t *testing.T) {
	cfg := code(kamailio.G2)
	inOrder(t, "route[INITIAL_INVITE]", block(t, cfg, "route[INITIAL_INVITE]"), `t_on_failure("INVITE_FAILED")`,
		"rtpengine_offer(", "$avp(dra) = $var(dra);", "t_relay()")
	inOrder(t, "failure_route[INVITE_FAILED]", block(t, cfg, "failure_route[INVITE_FAILED]"), "$var(t) = $avp(dra);",
		"route(RECORD_DELETE);")
}

// A canceled INVITE is not relayed, and one tm fails to relay is checked
// for a CANCEL again; both record the call's delete.
func TestG2ConfigCanceled(t *testing.T) {
	inOrder(t, "route[INITIAL_INVITE]", block(t, code(kamailio.G2), "route[INITIAL_INVITE]"), "route(RECORD_CALL)",
		"if (t_is_canceled() || $dlg(state) != 1 || $T(reply_code) >= 200", "route(RECORD_DELETE);", "route(SETTLE);", "exit;",
		"if (!t_relay())", "if (t_is_canceled())",
		"}", "route(RECORD_DELETE);", "route(SETTLE);")
}

// A record's evidence must not reach the next record of its Call-ID: the
// routes that write an item the evidence rule reads, or the record itself,
// or settle it, run only under the Call-ID's route lock, which covers the request route
// and the core reply route alone. route_locks_size is pinned above.
func TestG2ConfigEvidenceLock(t *testing.T) {
	cfg := code(kamailio.G2)
	for _, bad := range []string{"async_", "t_suspend", "t_continue"} {
		if strings.Contains(cfg, bad) {
			t.Errorf("g2.cfg uses %s, which runs the rest of a route outside its lock", bad)
		}
	}
	bodies := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^(\S.*?)\s*\{$`).FindAllStringSubmatch(cfg, -1) {
		bodies[m[1]] = block(t, cfg, m[0])
	}
	calls := regexp.MustCompile(`route\(([A-Z_]+)\)`)
	writes := regexp.MustCompile(`\$sht\(evd=>[^\s;]*?:(ns|cf|ee|cb|eb|er|cr|ep)\)\s*=[^=]`)
	// Every entry point but request_route, the core onreply_route and
	// onsend_route, which acts only on an initial INVITE: only the INVITE
	// route's t_relay sends one, never a failure route's.
	var unlocked []string
	for head, b := range bodies {
		if strings.HasPrefix(head, "failure_route[") && strings.Contains(b, "t_relay") {
			t.Errorf("%s relays", head)
		}
		if head != "request_route" && head != "onreply_route" && head != "onsend_route" && !strings.HasPrefix(head, "route[") {
			unlocked = append(unlocked, head)
		}
	}
	for _, m := range regexp.MustCompile(`"timer=[a-z]+;route=([A-Z_]+)"`).FindAllStringSubmatch(cfg, -1) {
		unlocked = append(unlocked, "route["+m[1]+"]")
	}
	for _, entry := range unlocked {
		seen := map[string]bool{entry: true}
		for todo := []string{entry}; len(todo) > 0; todo = todo[1:] {
			b := bodies[todo[0]]
			if todo[0] == "route[SETTLE]" {
				t.Errorf("%s reaches route[SETTLE]", entry)
			}
			if w := writes.FindString(b); w != "" {
				t.Errorf("%s reaches %s, which writes %s", entry, todo[0], w)
			}
			for _, c := range calls.FindAllStringSubmatch(b, -1) {
				if r := "route[" + c[1] + "]"; !seen[r] {
					seen[r] = true
					todo = append(todo, r)
				}
			}
		}
	}
	// The lock is taken on the Call-ID, so each record key starts with its
	// md5, or with a variable set to nothing else.
	keys := regexp.MustCompile(`(\$sht\(|sht_(?:un)?lock\(")evd=>([^:]*):`)
	for _, m := range keys.FindAllStringSubmatch(cfg, -1) {
		if p := m[2]; p != "$(ci{s.md5})" && !mdOnly(cfg, p) {
			t.Errorf("an evd key starts with %s, not the Call-ID's md5", p)
		}
	}
}

// mdOnly reports whether v is a $var that g2.cfg sets to the Call-ID's md5
// alone.
func mdOnly(cfg, v string) bool {
	if !strings.HasPrefix(v, "$var(") {
		return false
	}
	sets := regexp.MustCompile(regexp.QuoteMeta(v)+`\s*=\s*([^=;][^;]*);`).FindAllStringSubmatch(cfg, -1)
	for _, s := range sets {
		if s[1] != "$(ci{s.md5})" {
			return false
		}
	}
	return len(sets) > 0
}

// A record is settled once, by the one process that turns its ep into the
// tombstone under the slot lock, and only after each write of an item the
// evidence rule reads.
func TestG2ConfigSettle(t *testing.T) {
	cfg := code(kamailio.G2)
	settle := block(t, cfg, "route[SETTLE]")
	inOrder(t, "route[SETTLE]", settle, "$var(st_h) = $(ci{s.md5});", "$var(st_ep) = $_s($sht(evd=>$var(st_h):ep));",
		`sht_lock("evd=>$var(st_h):ep");`, "if ($sht(evd=>$var(st_h):ep) == $var(st_ep))", `$sht(evd=>$var(st_h):ep) = "s";`,
		"$var(st_won) = 1;", `sht_unlock("evd=>$var(st_h):ep");`, "if ($var(st_won) == 0)", "return 1;",
		`sql_query("dlg", "UPDATE dialog`, "route(EVT_TOUCH);", "route(EVT_TOUCH);", "$shtdec(evo=>$var(st_t))", "route(CLEAR_RECORD);", "$sht(evd=>$var(st_h):ep) = $null;")
	if n := strings.Count(cfg, "$shtdec(evo=>"); n != 1 {
		t.Errorf("g2.cfg counts a call out of evo %d times, want once", n)
	}
	inOrder(t, "route[EVT_TOUCH]", block(t, cfg, "route[EVT_TOUCH]"), `sht_lock("evt=>$var(st_k)");`,
		"if ($sht(evt=>$var(st_k)) != $null)", "$sht(evt=>$var(st_k)) = ", `sht_unlock("evt=>$var(st_k)");`)
	// The tuples' keys, and now by a timer of its own.
	if n := len(regexp.MustCompile(`\$sht\(evt=>[^\s;]*\)\s*=[^=]`).FindAllString(cfg, -1)); n != 2 {
		t.Errorf("g2.cfg writes evt %d times, want twice", n)
	}
	if b := strings.TrimSpace(block(t, cfg, "route[EVT_NOW]")); b != "$sht(evt=>now) = $_s($TV(Sm):$TV(s));" {
		t.Errorf("route[EVT_NOW] does not only write evt now:\n%s", b)
	}
	if b := strings.TrimSpace(block(t, cfg, "route[SEND_DELETES]")); !strings.HasPrefix(b, "$shv(delround) = $shv(delround) + 1;") {
		t.Errorf("route[SEND_DELETES] does not start by counting the round:\n%s", b)
	}
	// Callers read their own $var after it, also a dialog:failed that runs
	// inside a worker's route.
	for _, r := range []string{"route[SETTLE]", "route[EVT_TOUCH]", "route[CLEAR_RECORD]"} {
		for _, v := range regexp.MustCompile(`\$var\(([a-z_]+)\)`).FindAllStringSubmatch(block(t, cfg, r), -1) {
			if !strings.HasPrefix(v[1], "st_") {
				t.Errorf("%s uses $var(%s), not one of $var(st_*)", r, v[1])
			}
		}
	}
	// A removal by name or value locks every slot of the table.
	if strings.Contains(cfg, "sht_rm") {
		t.Error("g2.cfg removes htable keys with an sht_rm function")
	}
	for r, writes := range map[string][]string{
		"route[INVITE_EVIDENCE]": {"ee) = ", "route(RECORD_DELETE);"},
		"route[BYE]":             {"cb) = ", "eb) = "},
		"route[BYE_EVIDENCE]":    {"er) = ", "cr) = "},
	} {
		for _, w := range writes {
			inOrder(t, r, block(t, cfg, r), w, "route(SETTLE);")
		}
	}
}

// A call that an RPC or a CANCEL ended while its offer was out goes no
// further once the offer is back, and its delete is sent again after the
// offer. A resend changes only the state of a delete that is recorded.
func TestG2ConfigResend(t *testing.T) {
	cfg := code(kamailio.G2)
	inOrder(t, "route[INITIAL_INVITE]", block(t, cfg, "route[INITIAL_INVITE]"), "$var(offered) = 0;", "rtpengine_offer(",
		"$var(offered) = 1;", "}", "if ($dlg(state) != 1 || $T(reply_code) >= 200)", "route(RECORD_DELETE);",
		"route(RESEND_DELETE);", "exit;", "if ($var(offered) == 1)", "set_dlg_profile(", "break;")
	resend := block(t, cfg, "route[RESEND_DELETE]")
	inOrder(t, "route[RESEND_DELETE]", resend, "if ($sht(dels=>$var(dk)) == $null)", "return 1;",
		`sht_lock("dels=>$var(dk)");`, "$sht(delr=>$var(dk)) = $TV(Sm);", "$var(v) mod 8 != 5",
		"$sht(dels=>$var(dk)) = $var(v) / 8 * 8 + 5;", `sht_unlock("dels=>$var(dk)");`, "G2-DELETE-RESENT")
	if strings.Contains(resend, "delp") || strings.Count(resend, "$sht(dels=>") != 4 {
		t.Errorf("route[RESEND_DELETE] does more than set the state of a recorded delete:\n%s", resend)
	}
	// A resend is sent at once, whatever its age, and then retried from
	// the time it was made.
	inOrder(t, "route[SEND_DELETE]", block(t, cfg, "route[SEND_DELETE]"), "route(DELETE_AGE);", `sht_lock("dels=>$var(k)");`,
		"if ($var(v) mod 8 == 5 || $var(age) < $shv(delmax)", "rtpengine_delete(", "route(DELETE_AGE);")
	inOrder(t, "route[DELETE_AGE]", block(t, cfg, "route[DELETE_AGE]"), "$sht(delr=>$var(k)) != $null",
		"> $var(since)", "$var(since) = $(sht(delr=>$var(k)){s.int});")
}

// A call an RPC or a failure ends records its delete in dialog:failed, and
// the delete's key keeps a later 2xx out. An answer that comes back after
// the call ended has the delete resent and a first 2xx dropped, and a
// dialog a 2xx brings back gets 4 s.
func TestG2ConfigEndedCalls(t *testing.T) {
	cfg := code(kamailio.G2)
	if b := strings.Join(strings.Fields(block(t, cfg, "event_route[dialog:failed]")), " "); b != "route(DLG_DELETE);" {
		t.Errorf("event_route[dialog:failed] is %q, want route(DLG_DELETE);", b)
	}
	inOrder(t, "event_route[dialog:start]", block(t, cfg, "event_route[dialog:start]"),
		"if ($sht(dels=>$var(dk)) != $null", `dlg_set_timeout("4");`, "G2-SHORT-TIMEOUT")
	inOrder(t, "onreply_route", block(t, cfg, "onreply_route {"), "rtpengine_answer(", "if ($sht(dels=>$var(dk)) != $null)",
		"route(RESEND_DELETE);", "if ($sht(ans=>$var(ak)) == $null)", "G2-DROP 2xx-ended-during-answer", "drop;",
		`set_body("$var(new)"`, "route(RECORD_ANSWER);", "$sht(ans=>$(ci{s.md5}):tc) = 1;", "$sht(ans=>$var(ak)) = $var(ar);")
	// On tm's own failure reply to the INVITE, dialog:failed runs inside
	// the same worker, and its DLG_DELETE sets $var. So each t_reply of the
	// INVITE's routes is their last step, and after a failed t_relay the
	// route reads only what DLG_DELETE sets to the same values.
	for _, r := range []string{"route[INITIAL_INVITE]", "route[PROFILE]"} {
		for _, m := range regexp.MustCompile(`t_reply\([^;]*\);[\s}]*(\S+)`).FindAllStringSubmatch(block(t, cfg, r), -1) {
			if m[1] != "exit;" {
				t.Errorf("%s: %s is followed by %s, not exit;", r, m[0], m[1])
			}
		}
	}
	path := block(t, block(t, cfg, "route[INITIAL_INVITE]"), "if (!t_relay())") + block(t, cfg, "route[RECORD_DELETE]") +
		block(t, cfg, "route[KEEP_DELETE]")
	read := map[string]bool{}
	for _, v := range regexp.MustCompile(`\$var\(([a-z_]+)\)`).FindAllStringSubmatch(path, -1) {
		read[v[1]] = true
	}
	for _, v := range regexp.MustCompile(`\$var\(([a-z_]+)\) = `).FindAllStringSubmatch(path, -1) {
		delete(read, v[1])
	}
	if want := map[string]bool{"set": true, "claim": true, "epoch": true}; !maps.Equal(read, want) {
		t.Errorf("a failed t_relay reads %v before it sets them, want only set, claim and epoch", slices.Sorted(maps.Keys(read)))
	}
}

// A re-INVITE's offer, or a restore, that comes back after the call was
// ended, or an offer of an ended call that gets no reply, has the delete
// resent, and the re-INVITE goes no further.
func TestG2ConfigReinviteEnded(t *testing.T) {
	cfg := code(kamailio.G2)
	inOrder(t, "route[REINVITE]", block(t, cfg, "route[REINVITE]"), "$avp(rtpinst) = $null;", "rtpengine_offer(",
		"if ($avp(rtpinst) == $null && $sht(dels=>$var(dk)) != $null)", "route(RESEND_DELETE);", `t_reply("500"`, "exit;",
		"if ($sht(dels=>$var(dk)) != $null)", "route(RESEND_DELETE);", `t_reply("500", "Call Ended");`, "exit;", "set_body(", "t_relay()")
	inOrder(t, "route[REINVITE_REJECTED]", block(t, cfg, "route[REINVITE_REJECTED]"), "route(RESTORE);", "$var(r) = $rc;",
		"if ($sht(dels=>$var(dk)) != $null)", "route(RESEND_DELETE);")
}

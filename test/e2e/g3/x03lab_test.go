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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// term is ControlTerm kamailio-0 at term, fenced at ack, at the time at.
func term(term, ack int64, at string) []v1alpha1.ControlTerm {
	return []v1alpha1.ControlTerm{{ObjectMeta: metav1.ObjectMeta{Name: "kamailio-0"}, Spec: v1alpha1.ControlTermSpec{Term: term},
		Status: v1alpha1.ControlTermStatus{FenceAck: v1alpha1.FenceAck{Term: ack, Time: at}}}}
}

// set is SetAuthority name whose revision 5 was applied at term at the time at.
func set(name string, term int64, at string) v1alpha1.SetAuthority {
	return v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1alpha1.SetAuthoritySpec{Term: term, Revision: 5},
		Status: v1alpha1.SetAuthorityStatus{Term: term, Revision: 5, ReadBack: "Matched", Time: at}}
}

// twoSets are set-1 and set-2, applied at term at 10:00:06.
func twoSets(term int64) []v1alpha1.SetAuthority {
	return []v1alpha1.SetAuthority{set("set-1", term, "2026-12-19T10:00:06Z"), set("set-2", term, "2026-12-19T10:00:06Z")}
}

// sets is Kamailio's list of set 1001 as x03lab.sh writes it.
const sets = "{\n\turl: udp:10.77.0.11:16400\n\tset: 1001\n\tdisabled: 0\n}\nlisted\n"

// cands is Kamailio's list of candidates as x03lab.sh writes it, with set
// 1001's value at revision rev, a candidate of claim-1.
func cands(rev int, ids string) string {
	return fmt.Sprintf("{\n\tentry: 3\n\tsize: 2\n\tslot: {\n\t\titem: {\n\t\t\tname: 1001\n\t\t\tvalue: %d:1:claim-1:e1\n\t\t}\n"+
		"\t\titem: {\n\t\t\tname: sets\n\t\t\tvalue: %s\n\t\t}\n\t}\n}\nlisted\n", rev, ids)
}

// labRestart is a restart that raised the term from 1 to 2, fenced at
// 10:00:05, and applied both sets after the fence.
// The new term raised set 1001's revision in Kamailio's cand htable.
func labRestart() LabRestart {
	return LabRestart{TermsBefore: term(1, 1, "2026-12-19T10:00:00Z"), TermsAfter: term(2, 2, "2026-12-19T10:00:05Z"),
		Sets:         twoSets(2),
		KamailioSets: KamailioList{sets, sets}, KamailioCandidates: KamailioList{cands(4, "1001"), cands(5, "1001")}}
}

func TestX03LabObservations(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*LabRestart)
		kind   string
		result string
	}{
		{"term raised", func(*LabRestart) {}, "x03-term-raised", "holds"},
		{"term kept", func(l *LabRestart) { l.TermsAfter = term(1, 1, "2026-12-19T10:00:05Z") }, "x03-term-raised", "fail"},
		{"new term not fenced", func(l *LabRestart) { l.TermsAfter = term(2, 1, "2026-12-19T10:00:05Z") }, "x03-term-raised", "fail"},
		{"no ControlTerm after", func(l *LabRestart) { l.TermsAfter = nil }, "x03-term-raised", "void"},
		{"applied after the fence", func(*LabRestart) {}, "x03-fence-first", "holds"},
		{"applied before the fence", func(l *LabRestart) { l.Sets[0] = set("set-1", 2, "2026-12-19T10:00:04Z") }, "x03-fence-first", "fail"},
		{"applied above the fence", func(l *LabRestart) { l.Sets[1] = set("set-2", 3, "2026-12-19T10:00:06Z") }, "x03-fence-first", "fail"},
		{"applied as the fence", func(l *LabRestart) { l.Sets[0] = set("set-1", 2, "2026-12-19T10:00:05Z") }, "x03-fence-first", "holds"},
		{"fence time unread", func(l *LabRestart) { l.TermsAfter = term(2, 2, "") }, "x03-fence-first", "void"},
		{"no set applied at the fenced term", func(l *LabRestart) { l.Sets = twoSets(1) }, "x03-fence-first", "void"},
		{"both sets at the new term", func(*LabRestart) {}, "x03-sets-current", "holds"},
		{"a set wanted at the old term", func(l *LabRestart) { l.Sets[1].Spec.Term = 1 }, "x03-sets-current", "fail"},
		{"the old term applied after the fence", func(l *LabRestart) { l.Sets[1].Status.Term = 1 }, "x03-sets-current", "fail"},
		{"an old revision applied", func(l *LabRestart) { l.Sets[1].Status.Revision = 4 }, "x03-sets-current", "fail"},
		{"a set that Kamailio does not hold", func(l *LabRestart) { l.Sets[1].Status.ReadBack = "Mismatched" }, "x03-sets-current", "fail"},
		{"a set whose read-back is unknown", func(l *LabRestart) { l.Sets[1].Status.ReadBack = "Unknown" }, "x03-sets-current", "fail"},
		{"no sets", func(l *LabRestart) { l.Sets = nil }, "x03-sets-current", "void"},
		{"Kamailio kept", func(*LabRestart) {}, "x03-kamailio-kept", "holds"},
		{"Kamailio's sets list changed", func(l *LabRestart) { l.KamailioCandidates.After = cands(5, "1001:1002") }, "x03-kamailio-kept", "fail"},
		{"set 1001's claim changed", func(l *LabRestart) {
			l.KamailioCandidates.After = strings.Replace(cands(5, "1001"), "claim-1", "claim-2", 1)
		}, "x03-kamailio-kept", "fail"},
		{"set 1001's flag changed", func(l *LabRestart) {
			l.KamailioCandidates.After = strings.Replace(cands(5, "1001"), "5:1:", "5:0:", 1)
		}, "x03-kamailio-kept", "fail"},
		{"set 1001's epoch changed", func(l *LabRestart) {
			l.KamailioCandidates.After = strings.Replace(cands(5, "1001"), ":e1", ":e2", 1)
		}, "x03-kamailio-kept", "fail"},
		{"rtpengine.show changed", func(l *LabRestart) {
			l.KamailioSets.After = strings.Replace(sets, "disabled: 0", "disabled: 1", 1)
		}, "x03-kamailio-kept", "fail"},
	} {
		l := labRestart()
		tc.change(&l)
		judge := map[string]func(LabRestart) string{
			"x03-term-raised":   func(l LabRestart) string { return string(TermRaised(l, restart()).Result) },
			"x03-fence-first":   func(l LabRestart) string { return string(FenceFirst(l).Result) },
			"x03-sets-current":  func(l LabRestart) string { return string(SetsCurrent(l, restart()).Result) },
			"x03-kamailio-kept": func(l LabRestart) string { return string(KamailioKept(l).Result) },
		}[tc.kind]
		if got := judge(l); got != tc.result {
			t.Errorf("%s: %s = %s, want %s", tc.name, tc.kind, got, tc.result)
		}
	}
}

// KamailioKept judges the sets and the candidates by the same rules, and
// each whatever the other list is.
func TestKamailioKept(t *testing.T) {
	t.Parallel()
	const kamcmdError = "error: 500 - Initializing - try later\nlisted\n"
	blocks := func(list string) string { return strings.TrimSuffix(list, "listed\n") }
	type kind struct {
		what                 string
		before, after, other string // after is before, kept; other is not
		of                   func(*LabRestart) *KamailioList
	}
	kinds := [2]kind{
		{"sets", sets, sets, strings.Replace(sets, "disabled: 0", "disabled: 1", 1), func(l *LabRestart) *KamailioList { return &l.KamailioSets }},
		{"candidates", cands(4, "1001"), cands(5, "1001"), cands(5, "1001:1002"), func(l *LabRestart) *KamailioList { return &l.KamailioCandidates }},
	}
	for i, k := range kinds {
		rest := kinds[1-i]
		judge := func(name, before, after, want string) {
			t.Helper()
			l := labRestart()
			*k.of(&l) = KamailioList{before, after}
			if got := KamailioKept(l); string(got.Result) != want {
				t.Errorf("%s, %s: %+v, want %s", k.what, name, got, want)
			}
			// The other list has gone, whatever this one is.
			rest.of(&l).After = "listed\n"
			if got := KamailioKept(l); got.Result != "fail" {
				t.Errorf("%s, %s, and no %s after: %+v, want fail", k.what, name, rest.what, got)
			}
			// The other list has no file: its half alone is void.
			if want == "holds" {
				want = "void"
			}
			rest.of(&l).After = ""
			if got := KamailioKept(l); string(got.Result) != want {
				t.Errorf("%s, %s, and no file of the %s after: %+v, want %s", k.what, name, rest.what, got, want)
			}
		}
		two := blocks(k.before) + k.other
		for _, tc := range []struct{ name, before, after, want string }{
			{"kept", k.before, k.after, "holds"},
			{"changed", k.before, k.other, "fail"},
			{"one more after", k.before, blocks(k.after) + k.other, "fail"},
			{"one less after", two, k.after, "fail"},
			{"none after", k.before, "listed\n", "fail"},
			{"none before", "listed\n", k.after, "void"},
			{"none before, cut after", "listed\n", blocks(k.after), "void"},
			{"no file before", "", k.after, "void"},
			{"no file after", k.before, "", "void"},
			{"an error before", kamcmdError, k.after, "void"},
			{"an error after", k.before, kamcmdError, "void"},
			{"an error before and after", kamcmdError, kamcmdError, "void"},
			{"another line first", k.before, "a warning\n" + k.after, "void"},
			{"another line last", k.before, blocks(k.after) + "a warning\nlisted\n", "void"},
			{"CRLF", k.before, strings.ReplaceAll(k.after, "\n", "\r\n"), "void"},
			{"another in a list cut after", k.before, blocks(k.other), "fail"},
			{"another in a list cut before", blocks(k.other), k.after, "fail"},
			{"the same twice in a list cut after", k.before, blocks(k.after) + blocks(k.after), "fail"},
			{"the same twice in a list cut before", blocks(k.before) + blocks(k.before), k.after, "fail"},
			{"another beside another line after", k.before, "a warning\n" + k.other, "fail"},
			{"another beside another line before", blocks(k.other) + "a warning\nlisted\n", k.after, "fail"},
			{"another in one of two cut lists", blocks(k.before), blocks(k.other), "void"},
		} {
			judge(tc.name, tc.before, tc.after, tc.want)
		}
		after := blocks(k.after) + k.other
		for n := range after {
			judge(fmt.Sprintf("cut after %d bytes after", n), two, after[:n], "void")
		}
		for n := range two {
			judge(fmt.Sprintf("cut after %d bytes before", n), two[:n], after, "void")
		}
	}
	l := labRestart()
	l.KamailioSets.After = blocks(kinds[0].other)
	o := KamailioKept(l)
	if len(o.Reasons) != 2 || !strings.Contains(string(o.Reasons[0]), "Kamailio listed the sets") ||
		!strings.Contains(string(o.Reasons[1]), "kamailio-sets-after.txt is not a whole list") {
		t.Errorf("KamailioKept() = %+v, want the change and then the list that is not whole", o)
	}
}

// writeLabRestart writes the files that x03lab.sh adds for l in dir.
func writeLabRestart(t *testing.T, dir string, l LabRestart) {
	t.Helper()
	for name, v := range map[string]any{"controlterms-before.json": v1alpha1.ControlTermList{Items: l.TermsBefore},
		"controlterms-after.json": v1alpha1.ControlTermList{Items: l.TermsAfter}, "setauthorities-after.json": v1alpha1.SetAuthorityList{Items: l.Sets},
		"kamailio-sets-before.txt": l.KamailioSets.Before, "kamailio-sets-after.txt": l.KamailioSets.After,
		"kamailio-candidates-before.txt": l.KamailioCandidates.Before, "kamailio-candidates-after.txt": l.KamailioCandidates.After} {
		b, err := json.Marshal(v)
		if s, ok := v.(string); ok {
			b = []byte(s)
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, name), b, 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// A lab run of X03, a g0b call or a formal lab call, is judged with the
// lab's four observations too, from the files x03lab.sh writes.
func TestX03Lab(t *testing.T) {
	t.Parallel()
	r := restart()
	r.Call.Directions = []runjson.Direction{{From: "ua-a", To: "ua-b", Loss: runjson.DirectionLoss{EndToEnd: runjson.LossResult{Denominator: 3000}}},
		{From: "ua-b", To: "ua-a", Loss: runjson.DirectionLoss{EndToEnd: runjson.LossResult{Denominator: 3000}}}}
	for _, tc := range []struct {
		name   string
		env    runjson.Environment
		change func(*LabRestart)
		want   string
	}{
		{"g0b", "g0b", func(*LabRestart) {}, "PASS"},
		{"a set applied before the fence", "g0b", func(l *LabRestart) { l.Sets[0] = set("set-1", 2, "2026-12-19T10:00:04Z") }, "FAIL"},
		{"a set at the old term", "g0b", func(l *LabRestart) { l.Sets[1] = set("set-2", 1, "2026-12-19T10:00:00Z") }, "FAIL"},
		{"Kamailio's sets changed", "g0b", func(l *LabRestart) { l.KamailioCandidates.After = cands(5, "") }, "FAIL"},
	} {
		r.Call.Environment = tc.env
		l := labRestart()
		tc.change(&l)
		dir := writeX03(t, r)
		writeLabRestart(t, dir, l)
		obs, err := X03(dir)
		if err != nil || len(obs) != 9 || verdict(obs) != tc.want {
			t.Errorf("%s: X03() = %d observations, %s, %v; want 9, %s", tc.name, len(obs), verdict(obs), err, tc.want)
		}
	}
	// The run's files show a lab run when run.json cannot be read.
	r.Call.Environment = "g0b"
	l := labRestart()
	l.KamailioCandidates.After = cands(5, "")
	dir := writeX03(t, r)
	writeLabRestart(t, dir, l)
	withoutLost(t, filepath.Join(dir, "call", "run.json"))
	if obs, err := X03(dir); err != nil || len(obs) != 9 || verdict(obs) != "FAIL" {
		t.Errorf("X03() without the call's losses, with Kamailio's sets changed = %d observations, %s, %v; want 9, FAIL", len(obs), verdict(obs), err)
	}
	// A formal call, which has no smoke checks.
	formal, err := os.ReadFile("../../media/runjson/testdata/lab-formal.json")
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "call", "run.json"), formal, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	if obs, err := X03(dir); err != nil || len(obs) != 9 || verdict(obs) != "FAIL" {
		t.Errorf("X03() of a formal call, with Kamailio's sets changed = %d observations, %s, %v; want 9, FAIL", len(obs), verdict(obs), err)
	}
	// Neither the fence, Kamailio's sets nor the term depend on when the
	// restart came.
	r.Marks["restart"] = r.Call.End.Add(time.Second)
	for i, want := range []string{"INVALID", "FAIL", "FAIL", "FAIL"} {
		l := labRestart()
		switch i {
		case 1:
			l.Sets[0] = set("set-1", 2, "2026-12-19T10:00:04Z")
		case 2:
			l.KamailioCandidates.After = cands(5, "")
		case 3:
			l.TermsAfter = l.TermsBefore
			l.Sets = twoSets(1)
		}
		dir := writeX03(t, r)
		writeLabRestart(t, dir, l)
		if obs, err := X03(dir); err != nil || verdict(obs) != want {
			t.Errorf("X03() %d of a restart after the call = %s %v, %v, want %s", i, verdict(obs), obs, err, want)
		}
	}
	// sigterm makes a new Pod, whose containers did not restart.
	again := r
	again.Variant, again.After.Controllers = "sigterm", []corev1.Pod{controllerPod("d", 0)}
	l = labRestart()
	l.TermsAfter = l.TermsBefore
	l.Sets = twoSets(1)
	dir = writeX03(t, again)
	writeLabRestart(t, dir, l)
	if obs, err := X03(dir); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("X03() of a new Pod that raised no term = %s %v, %v, want FAIL", verdict(obs), obs, err)
	}
	// voip-controller that did not restart raises no term.
	same := r
	same.After.Controllers = r.Before.Controllers
	l = labRestart()
	l.TermsAfter = l.TermsBefore
	l.Sets = twoSets(1)
	dir = writeX03(t, same)
	writeLabRestart(t, dir, l)
	if obs, err := X03(dir); err != nil || verdict(obs) != "INVALID" {
		t.Errorf("X03() without a restart = %s %v, %v, want INVALID", verdict(obs), obs, err)
	}
	// Nor is a new term due from one that is not Ready, or from two Pods,
	// but a lower term still fails.
	looping, _ := neverReady()
	looping.Call = r.Call
	away, _ := neverReady()
	away.Call, away.Return.Nodes[0].Status.Conditions[0].Status = r.Call, corev1.ConditionUnknown
	two := again
	two.After.Controllers = append(two.After.Controllers, controllerPod("e", 0))
	for _, tc := range []struct {
		name      string
		run       Restart
		term, ack int64
		want      runjson.JudgmentResult
		all       string
	}{
		{"not Ready, term kept", looping, 1, 1, "void", "FAIL"},
		{"not Ready, term lowered", looping, 0, 0, "fail", "FAIL"},
		{"not Ready on a node that may be why, term kept", away, 1, 1, "void", "INVALID"},
		{"not Ready on a node that may be why, term lowered", away, 0, 0, "fail", "FAIL"},
		{"two Pods, term kept", two, 1, 1, "void", "INVALID"},
		{"two Pods, new term not acknowledged", two, 2, 1, "void", "INVALID"},
		{"no restart, term kept", same, 1, 1, "void", "INVALID"},
	} {
		l.TermsAfter = term(tc.term, tc.ack, "2026-12-19T10:00:00Z")
		dir := writeX03(t, tc.run)
		writeLabRestart(t, dir, l)
		obs, err := X03(dir)
		if i := slices.IndexFunc(obs, func(o g1.Observation) bool { return o.Kind == "x03-term-raised" }); err != nil || i < 0 || obs[i].Result != tc.want || verdict(obs) != tc.all {
			t.Errorf("%s: X03() = %s %v, %v, want %s with x03-term-raised %s", tc.name, verdict(obs), obs, err, tc.all, tc.want)
		}
	}
	// Without a Ready one, only a set at the new term that Kamailio does
	// not hold fails.
	for _, tc := range []struct {
		term           int64
		readBack, want string
	}{{2, "Mismatched", "FAIL"}, {2, "Unknown", "INVALID"}, {1, "Mismatched", "INVALID"}} {
		l := labRestart()
		l.Sets[0] = set("set-1", tc.term, "2026-12-19T10:00:06Z")
		l.Sets[0].Status.ReadBack = tc.readBack
		dir := writeX03(t, away)
		writeLabRestart(t, dir, l)
		if obs, err := X03(dir); err != nil || verdict(obs) != tc.want {
			t.Errorf("X03() of a set at term %d, %s, not Ready on a node that may be why = %s %v, %v, want %s", tc.term, tc.readBack, verdict(obs), obs, err, tc.want)
		}
	}
	l = labRestart()
	l.KamailioCandidates.After = cands(5, "")
	dir = writeX03(t, r)
	writeLabRestart(t, dir, l)
	if err := os.Remove(filepath.Join(dir, "controlterms-after.json")); err != nil {
		t.Fatal(err)
	}
	if obs, err := X03(dir); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("X03() with Kamailio's sets changed, without controlterms-after.json = %s, %v, want FAIL", verdict(obs), err)
	}
}

// A file that cannot be read voids what is judged from it, and no more.
func TestX03Unread(t *testing.T) {
	t.Parallel()
	r := restart()
	r.Call.Environment = "g0b"
	r.Call.Directions = []runjson.Direction{{From: "ua-a", To: "ua-b", Loss: runjson.DirectionLoss{EndToEnd: runjson.LossResult{Denominator: 3000}}},
		{From: "ua-b", To: "ua-a", Loss: runjson.DirectionLoss{EndToEnd: runjson.LossResult{Denominator: 3000}}}}
	for file, want := range map[string][]string{
		"variant":                        {"x03-precondition"},
		"marks.tsv":                      {"x03-precondition"},
		"controller-before.json":         {"x03-precondition", "x03-term-raised"},
		"controller-after.json":          {"x03-precondition", "x03-controller-works", "x03-term-raised", "x03-sets-current"},
		"leases-before.json":             nil,
		"leases-after.json":              {"x03-controller-works"},
		"controller-after.log":           {"x03-controller-works"},
		"relays-before.json":             {"x03-relays-kept"},
		"relays-after.json":              {"x03-relays-kept"},
		"ledgers-before.json":            {"x03-relays-kept"},
		"ledgers-after.json":             {"x03-relays-kept"},
		"relayepochs-before.json":        {"x03-blocks-kept"},
		"relayepochs-after.json":         {"x03-blocks-kept"},
		"resourceslices-before.json":     {"x03-blocks-kept"},
		"resourceslices-after.json":      {"x03-blocks-kept"},
		"blockquarantines-before.json":   {"x03-blocks-kept"},
		"blockquarantines-after.json":    {"x03-blocks-kept"},
		"controlterms-before.json":       {"x03-term-raised"},
		"controlterms-after.json":        {"x03-term-raised", "x03-fence-first", "x03-sets-current"},
		"setauthorities-after.json":      {"x03-fence-first", "x03-sets-current"},
		"kamailio-sets-before.txt":       {"x03-kamailio-kept"},
		"kamailio-sets-after.txt":        {"x03-kamailio-kept"},
		"kamailio-candidates-before.txt": {"x03-kamailio-kept"},
		"kamailio-candidates-after.txt":  {"x03-kamailio-kept"},
	} {
		dir := writeX03(t, r)
		writeLabRestart(t, dir, labRestart())
		if err := os.Remove(filepath.Join(dir, file)); err != nil {
			t.Fatal(err)
		}
		obs, err := X03(dir)
		var got []string
		for _, o := range obs {
			if o.Result != "holds" {
				got = append(got, o.Kind)
				if !strings.Contains(fmt.Sprint(o.Reasons), file+": ") {
					t.Errorf("X03() without %s: %s does not name it: %q", file, o.Kind, o.Reasons)
				}
			}
		}
		if err != nil || len(obs) != 9 || !slices.Equal(got, want) || slices.ContainsFunc(obs, func(o g1.Observation) bool { return o.Result == "fail" }) {
			t.Errorf("X03() without %s = %v, %v, want only %v void", file, obs, err, want)
		}
	}
}

// A violation that the other files show fails the run beside the void.
func TestX03UnreadBesideFail(t *testing.T) {
	t.Parallel()
	remade := func(r *Restart, _ *LabRestart) { r.After.Relays[0].UID = "remade" }
	for _, tc := range []struct {
		file, kind string
		change     func(*Restart, *LabRestart)
	}{
		{"ledgers-after.json", "x03-relays-kept", remade},
		{"ledgers-before.json", "x03-relays-kept", remade},
		{"relays-before.json", "x03-relays-kept", func(r *Restart, _ *LabRestart) { r.After.Ledgers[0].Data = map[string]string{"k": "changed"} }},
		{"relays-before.json", "x03-relays-kept", func(r *Restart, _ *LabRestart) { r.After.Relays = nil }},
		{"relayepochs-after.json", "x03-blocks-kept", func(r *Restart, _ *LabRestart) { r.After.Slices = nil }},
		{"resourceslices-before.json", "x03-blocks-kept", func(r *Restart, _ *LabRestart) { r.After.Epochs = nil }},
		{"blockquarantines-before.json", "x03-blocks-kept", func(r *Restart, _ *LabRestart) { r.After.Epochs = nil }},
		{"leases-after.json", "x03-controller-works", func(r *Restart, _ *LabRestart) {
			r.After.Controllers[0].Status.Conditions[0].Status = corev1.ConditionFalse
		}},
		{"controller-before.json", "x03-term-raised", func(_ *Restart, l *LabRestart) { l.TermsAfter = term(0, 0, "2026-12-19T10:00:05Z") }},
		{"controller-after.json", "x03-sets-current", func(_ *Restart, l *LabRestart) { l.Sets[0].Status.ReadBack = "Mismatched" }},
		{"controller-after.json", "x03-term-raised", func(_ *Restart, l *LabRestart) { l.TermsAfter = term(0, 0, "2026-12-19T10:00:05Z") }},
		{"controller-before.json", "x03-term-raised", func(_ *Restart, l *LabRestart) { l.TermsAfter = term(2, 1, "2026-12-19T10:00:05Z") }},
		{"controlterms-before.json", "x03-term-raised", func(_ *Restart, l *LabRestart) { l.TermsAfter = term(2, 1, "2026-12-19T10:00:05Z") }},
	} {
		r, l := restart(), labRestart()
		r.Call.Environment = "g0b"
		tc.change(&r, &l)
		dir := writeX03(t, r)
		writeLabRestart(t, dir, l)
		if err := os.Remove(filepath.Join(dir, tc.file)); err != nil {
			t.Fatal(err)
		}
		obs, err := X03(dir)
		i := slices.IndexFunc(obs, func(o g1.Observation) bool { return o.Kind == tc.kind })
		if err != nil || i < 0 || obs[i].Result != "fail" || !strings.Contains(fmt.Sprint(obs[i].Reasons), tc.file+": ") {
			t.Errorf("X03() without %s = %v, %v, want %s to fail and name the file", tc.file, obs, err, tc.kind)
		}
	}
}

// Any of the lab's files says that x03lab.sh ran.
func TestX03LabFiles(t *testing.T) {
	r, l := restart(), labRestart()
	l.KamailioCandidates.After = cands(5, "1001:1002")
	dir := writeX03(t, r)
	writeLabRestart(t, dir, l)
	for _, name := range []string{"call/run.json", "controlterms-before.json"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if obs, err := X03(dir); err != nil || verdict(obs) != "FAIL" {
		t.Errorf("X03() = %s %v, %v, want FAIL", verdict(obs), obs, err)
	}
}

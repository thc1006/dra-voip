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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// term is ControlTerm kamailio-0 at term, fenced at ack, at the time at.
func term(term, ack int64, at string) []v1alpha1.ControlTerm {
	return []v1alpha1.ControlTerm{{ObjectMeta: metav1.ObjectMeta{Name: "kamailio-0"}, Spec: v1alpha1.ControlTermSpec{Term: term},
		Status: v1alpha1.ControlTermStatus{FenceAck: v1alpha1.FenceAck{Term: ack, Time: at}}}}
}

// set is SetAuthority name applied at term at the time at.
func set(name string, term int64, at string) v1alpha1.SetAuthority {
	return v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: v1alpha1.SetAuthorityStatus{Term: term, Time: at}}
}

// kamailio is what kamcmd lists: rtpengine.show all, then htable.dump
// cand with set 1001's value at revision rev, a candidate of claim-1.
func kamailio(rev int, sets string) string {
	return fmt.Sprintf("{\n\turl: udp:10.77.0.11:16400\n\tset: 1001\n\tdisabled: 0\n}\n"+
		"{\n\tentry: 3\n\tsize: 2\n\tslot: {\n\t\titem: {\n\t\t\tname: 1001\n\t\t\tvalue: %d:1:claim-1:e1\n\t\t}\n"+
		"\t\titem: {\n\t\t\tname: sets\n\t\t\tvalue: %s\n\t\t}\n\t}\n}\n", rev, sets)
}

// labRestart is a restart that raised the term from 1 to 2, fenced at
// 10:00:05, and applied set-1 after the fence; set-2 kept its term 1.
// The new term raised set 1001's revision in Kamailio's cand htable.
func labRestart() LabRestart {
	return LabRestart{TermsBefore: term(1, 1, "2026-12-19T10:00:00Z"), TermsAfter: term(2, 2, "2026-12-19T10:00:05Z"),
		Sets:           []v1alpha1.SetAuthority{set("set-1", 2, "2026-12-19T10:00:06Z"), set("set-2", 1, "2026-12-19T10:00:00Z")},
		KamailioBefore: kamailio(4, "1001"), KamailioAfter: kamailio(5, "1001")}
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
		{"no set applied at the fenced term", func(l *LabRestart) { l.Sets = l.Sets[1:] }, "x03-fence-first", "void"},
		{"Kamailio kept", func(*LabRestart) {}, "x03-kamailio-kept", "holds"},
		{"Kamailio's sets list changed", func(l *LabRestart) { l.KamailioAfter = kamailio(5, "1001:1002") }, "x03-kamailio-kept", "fail"},
		{"set 1001's claim changed", func(l *LabRestart) { l.KamailioAfter = strings.Replace(l.KamailioAfter, "claim-1", "claim-2", 1) },
			"x03-kamailio-kept", "fail"},
		{"set 1001's flag changed", func(l *LabRestart) { l.KamailioAfter = strings.Replace(l.KamailioAfter, "5:1:", "5:0:", 1) },
			"x03-kamailio-kept", "fail"},
		{"set 1001's epoch changed", func(l *LabRestart) { l.KamailioAfter = strings.Replace(l.KamailioAfter, ":e1", ":e2", 1) },
			"x03-kamailio-kept", "fail"},
		{"rtpengine.show changed", func(l *LabRestart) {
			l.KamailioAfter = strings.Replace(l.KamailioAfter, "disabled: 0", "disabled: 1", 1)
		},
			"x03-kamailio-kept", "fail"},
		{"Kamailio unread", func(l *LabRestart) { l.KamailioBefore, l.KamailioAfter = "", "" }, "x03-kamailio-kept", "void"},
	} {
		l := labRestart()
		tc.change(&l)
		judge := map[string]func(LabRestart) string{
			"x03-term-raised":   func(l LabRestart) string { return string(TermRaised(l).Result) },
			"x03-fence-first":   func(l LabRestart) string { return string(FenceFirst(l).Result) },
			"x03-kamailio-kept": func(l LabRestart) string { return string(KamailioKept(l).Result) },
		}[tc.kind]
		if got := judge(l); got != tc.result {
			t.Errorf("%s: %s = %s, want %s", tc.name, tc.kind, got, tc.result)
		}
	}
}

// writeLabRestart writes the files that x03lab.sh adds for l in dir.
func writeLabRestart(t *testing.T, dir string, l LabRestart) {
	t.Helper()
	for name, v := range map[string]any{"controlterms-before.json": v1alpha1.ControlTermList{Items: l.TermsBefore},
		"controlterms-after.json": v1alpha1.ControlTermList{Items: l.TermsAfter}, "setauthorities-after.json": v1alpha1.SetAuthorityList{Items: l.Sets},
		"kamailio-before.txt": l.KamailioBefore, "kamailio-after.txt": l.KamailioAfter} {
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
// lab's three observations too, from the files x03lab.sh writes.
func TestX03Lab(t *testing.T) {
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
		{"lab", "lab", func(*LabRestart) {}, "PASS"},
		{"a set applied before the fence", "lab", func(l *LabRestart) { l.Sets[0] = set("set-1", 2, "2026-12-19T10:00:04Z") }, "FAIL"},
		{"Kamailio's sets changed", "lab", func(l *LabRestart) { l.KamailioAfter = kamailio(5, "") }, "FAIL"},
	} {
		r.Call.Environment = tc.env
		l := labRestart()
		tc.change(&l)
		dir := writeX03(t, r)
		writeLabRestart(t, dir, l)
		obs, err := X03(dir)
		if err != nil || len(obs) != 7 || verdict(obs) != tc.want {
			t.Errorf("%s: X03() = %d observations, %s, %v; want 7, %s", tc.name, len(obs), verdict(obs), err, tc.want)
		}
	}
	dir := writeX03(t, r)
	writeLabRestart(t, dir, labRestart())
	if err := os.Remove(filepath.Join(dir, "controlterms-after.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := X03(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("X03() of a lab run without controlterms-after.json = %v, want %v", err, fs.ErrNotExist)
	}
}

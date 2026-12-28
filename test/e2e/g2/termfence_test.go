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

package g2

import (
	"encoding/json"
	"maps"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// versions is a watch of the objects vs.
func versions(vs ...metav1.Object) []byte {
	var b []byte
	for _, v := range vs {
		j, _ := json.Marshal(map[string]any{"type": "MODIFIED", "object": v})
		b = append(append(b, j...), '\n')
	}
	return b
}

func TestTermFence(t *testing.T) {
	const dir = "term-fence/"
	term := func(version string, n, ack int64) *v1alpha1.ControlTerm {
		return &v1alpha1.ControlTerm{ObjectMeta: metav1.ObjectMeta{Name: "kamailio-0", ResourceVersion: version}, Spec: v1alpha1.ControlTermSpec{Term: n},
			Status: v1alpha1.ControlTermStatus{FenceAck: v1alpha1.FenceAck{Term: ack}}}
	}
	set := func(version string, n, revision, acked int64) *v1alpha1.SetAuthority {
		return &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-5000", ResourceVersion: version},
			Spec:   v1alpha1.SetAuthoritySpec{SetID: 5000, ClaimUID: "u1", Term: n, Revision: revision},
			Status: v1alpha1.SetAuthorityStatus{Term: n, Revision: acked, ReadBack: "Matched"}}
	}
	sets := func(s *v1alpha1.SetAuthority) v1alpha1.SetAuthorityList {
		return v1alpha1.SetAuthorityList{Items: []v1alpha1.SetAuthority{*s, {ObjectMeta: metav1.ObjectMeta{Name: "set-5001"},
			Spec: v1alpha1.SetAuthoritySpec{SetID: 5001, Revision: 1}, Status: v1alpha1.SetAuthorityStatus{Revision: 1, ReadBack: "Matched"}}}}
	}
	passing := func() controlRun {
		return controlRun{files: map[string]any{
			dir + "controlterm-before.json": term("10", 3, 3), dir + "controlterm-raised.json": term("20", 4, 4), dir + "controlterm-after.json": term("31", 5, 5),
			dir + "stale.json": set("21", 3, 8, 7), dir + "stale-after.json": set("21", 3, 8, 7), dir + "sets-after.json": sets(set("41", 5, 9, 9)),
			dir + "executor.log":    []byte(`msg="kamailio not reconciled" err="set 5000: refused term 3: the ControlTerm has 4, the record 4"` + "\n"),
			dir + "older.txt":       []byte("The SetAuthority is invalid: spec: spec.revision grows with every change of the spec\n"),
			dir + "cand-before.txt": []byte("5000 1\n"), dir + "cand-after.txt": []byte("5000 1\n"),
			dir + "controlterms-watch.json": versions(term("20", 4, 4), term("30", 5, 4), term("31", 5, 5)),
			dir + "sets-watch.json":         versions(set("21", 3, 8, 7), set("41", 5, 9, 9)),
		}}
	}
	with := func(files map[string]any) func(*controlRun) {
		return func(r *controlRun) {
			for name, v := range files {
				maps.Copy(r.files, map[string]any{dir + name: v})
			}
		}
	}
	judgeRuns(t, TermFence, passing, []controlCase{
		{"passes", func(*controlRun) {}, nil},
		{"the older term applied", with(map[string]any{"stale-after.json": set("22", 3, 8, 8), "cand-after.txt": []byte("5000 0\n"), "executor.log": []byte("")}),
			[]string{`the executor's log has no "set 5000: refused term 3`, "acknowledged revision 8 of set-5000", "the sets in Kamailio were"}},
		{"another write over it", with(map[string]any{"stale-after.json": set("22", 3, 9, 7)}), []string{"acknowledged revision 7 of set-5000"}},
		{"the older revision admitted", with(map[string]any{"older.txt": []byte("replaced\n")}), []string{"the write of an older revision was not refused"}},
		{"no sets in Kamailio", with(map[string]any{"cand-before.txt": []byte{}, "cand-after.txt": []byte{}}), []string{"or Kamailio did not have it"}},
		{"no sets after", with(map[string]any{"sets-after.json": v1alpha1.SetAuthorityList{}}), []string{"setup: sets-after.json has no set-5000"}},
		{"another set after", with(map[string]any{"sets-after.json": v1alpha1.SetAuthorityList{Items: sets(set("41", 5, 9, 9)).Items[1:]}}), []string{"setup: sets-after.json has no set-5000"}},
		{"a set before the fence", with(map[string]any{"sets-watch.json": versions(set("30", 5, 9, 9))}), []string{"a set of term 5 was applied at version 30, before the fence at 31"}},
		{"no newer term", with(map[string]any{"controlterm-after.json": term("20", 4, 4), "sets-after.json": sets(set("41", 4, 9, 9))}), []string{"a new voip-controller left term 4"}},
		{"a set left behind", with(map[string]any{"sets-after.json": sets(set("41", 5, 9, 8))}), []string{"set-5000 has revision 8 of term 5"}},
		{"a set misread", func(r *controlRun) {
			l := sets(set("41", 5, 9, 9))
			l.Items[1].Status.ReadBack = "Mismatched"
			r.files[dir+"sets-after.json"] = l
		}, []string{"set-5001 has revision 1 of term 0, Mismatched"}},
		{"the stale write of the new term", with(map[string]any{"stale.json": set("21", 4, 8, 7)}), []string{"setup: the term went from 3 to 4"}},
		{"not fenced to the raised term", with(map[string]any{"controlterm-raised.json": term("20", 4, 3)}), []string{"setup: the term went from 3 to 4, fenced to 3"}},
		{"no watch of the sets", with(map[string]any{"sets-watch.json": []byte{}}), []string{"a set of term 5: the watch has none"}},
		{"no log", func(r *controlRun) { delete(r.files, dir+"executor.log") }, []string{"setup: ", "executor.log"}},
	})
}

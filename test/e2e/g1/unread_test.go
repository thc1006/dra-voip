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

package g1

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestUnreadJudge(t *testing.T) {
	table := map[string]Files{"x-row": {Needs: []string{"pod.json"}, Reads: []string{"node.log"}}}
	fail := NewObservation("x-row", []string{"it ran"}, []string{"the watch was cut"})
	void := NewObservation("x-row", nil, []string{"the watch was cut"})
	holds := NewObservation("x-row", nil, nil)
	const ran, cut = "acceptance-limit/x-row: it ran", "observation-requirement/x-row: the watch was cut"
	const pod, log = "observation-requirement/x-row: pod.json: gone", "observation-requirement/x-row: node.log: gone"
	for _, tc := range []struct {
		name    string
		obs     Observation
		unread  string
		want    runjson.JudgmentResult
		reasons []runjson.Reason
	}{
		{"holds with every file", holds, "", "holds", nil},
		{"holds without another observation's file", holds, "claim.json", "holds", nil},
		{"holds without a file it reads", holds, "node.log", "void", []runjson.Reason{log}},
		{"holds without a file it needs", holds, "pod.json", "void", []runjson.Reason{pod}},
		{"void without a file it reads", void, "node.log", "void", []runjson.Reason{cut, log}},
		{"fails with every file", fail, "", "fail", []runjson.Reason{ran, cut}},
		{"fails without a file it reads", fail, "node.log", "fail", []runjson.Reason{ran, cut, log}},
		{"fails without a file it needs", fail, "pod.json", "void", []runjson.Reason{pod}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := Unread{}
			u.Note("ok.json", nil)
			if tc.unread != "" {
				u.Note(tc.unread, errors.New("gone"))
			}
			got := u.Judge(table, tc.obs)
			if len(got) != 1 || got[0].Kind != "x-row" || got[0].Result != tc.want || !slices.Equal(got[0].Reasons, tc.reasons) {
				t.Errorf("Judge() = %q, want %s %q", got, tc.want, tc.reasons)
			}
		})
	}
	unknown := Observation{Kind: "x-row", Result: "failed", Reasons: []runjson.Reason{"it ran"}}
	if got := (Unread{"claim.json": errors.New("gone")}).Judge(table, unknown); !reflect.DeepEqual(got, []Observation{unknown}) {
		t.Errorf("Judge() with every file of an unknown result = %q, want it unchanged", got)
	}
	other := NewObservation("x-other", []string{"it ran"}, nil)
	if got := (Unread{"node.log": errors.New("gone")}).Judge(table, other); got[0].Result != "void" {
		t.Errorf("Judge() of an observation that the table lacks = %q, want void", got)
	}
	if got := (Unread{}).Judge(table, other); got[0].Result != "fail" {
		t.Errorf("Judge() of it with every file = %q, want fail", got)
	}
}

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

package x04

import (
	"fmt"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// set returns set id read back at term 1, revision 2, a candidate of
// claim and epoch unless claim is "".
func set(id int32, claim, epoch string) v1alpha1.SetAuthority {
	return v1alpha1.SetAuthority{
		Spec:   v1alpha1.SetAuthoritySpec{SetID: id, Term: 1, Revision: 2, ClaimUID: claim, Epoch: epoch, Candidate: claim != ""},
		Status: v1alpha1.SetAuthorityStatus{Term: 1, Revision: 2, ReadBack: "Matched"},
	}
}

func TestGuard(t *testing.T) {
	stale := func(sa v1alpha1.SetAuthority, change func(*v1alpha1.SetAuthorityStatus)) v1alpha1.SetAuthority {
		change(&sa.Status)
		return sa
	}
	for _, tc := range []struct {
		name string
		sets []v1alpha1.SetAuthority
		want string
	}{
		{"held", []v1alpha1.SetAuthority{set(1, "c", "e1"), set(2, "", "")}, "<nil>"},
		{"another claim", []v1alpha1.SetAuthority{set(1, "c", "e1"), set(2, "b", "e1")}, "set 2 is a candidate of claim b, epoch e1"},
		{"an old epoch", []v1alpha1.SetAuthority{set(1, "c", "e0"), set(2, "", "")},
			"set 1 is a candidate of claim c, epoch e0\n0 sets are candidates of claim c, epoch e1; want 1"},
		{"no candidate", []v1alpha1.SetAuthority{set(1, "", ""), set(2, "", "")}, "0 sets are candidates of claim c, epoch e1; want 1"},
		{"two candidates of the claim", []v1alpha1.SetAuthority{set(1, "c", "e1"), set(2, "c", "e1")}, "2 sets are candidates of claim c, epoch e1; want 1"},
		{"revision not applied", []v1alpha1.SetAuthority{set(1, "c", "e1"), stale(set(2, "", ""), func(s *v1alpha1.SetAuthorityStatus) { s.Revision = 1 })},
			"set 2 read back \"Matched\" at term 1, revision 1; want Matched at 1, 2"},
		{"term not applied", []v1alpha1.SetAuthority{stale(set(1, "c", "e1"), func(s *v1alpha1.SetAuthorityStatus) { s.Term = 0 }), set(2, "", "")},
			"set 1 read back \"Matched\" at term 0, revision 2; want Matched at 1, 2"},
		{"read back differs", []v1alpha1.SetAuthority{set(1, "c", "e1"), stale(set(2, "", ""), func(s *v1alpha1.SetAuthorityStatus) { s.ReadBack = "Mismatch" })},
			"set 2 read back \"Mismatch\" at term 1, revision 2; want Matched at 1, 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := fmt.Sprint(Guard(tc.sets, "c", "e1")); got != tc.want {
				t.Errorf("Guard() = %q, want %q", got, tc.want)
			}
		})
	}
}

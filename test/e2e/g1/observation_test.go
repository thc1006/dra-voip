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
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestCheckDone(t *testing.T) {
	for _, tc := range []struct {
		name        string
		fail, void  bool
		want        runjson.JudgmentResult
		wantReasons []runjson.Reason
	}{
		{"nothing wrong", false, false, "holds", nil},
		{"void", false, true, "void", []runjson.Reason{"precondition/k01-x: v"}},
		{"fail keeps the void", true, true, "fail", []runjson.Reason{"acceptance-limit/k01-x: f", "precondition/k01-x: v"}},
	} {
		c := check{kind: "k01-x"}
		if tc.fail {
			c.fail("f")
		}
		if tc.void {
			c.voidf("precondition", "v")
		}
		o := c.done("snapshot-1")
		if o.Result != tc.want || !slices.Equal(o.Reasons, tc.wantReasons) || !slices.Equal(o.Evidence, []runjson.ID{"snapshot-1"}) {
			t.Errorf("%s: got %+v, want %s with %q", tc.name, o, tc.want, tc.wantReasons)
		}
	}
}

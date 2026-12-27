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
	"strings"
	"testing"
)

// M13 and NG13 each have their own judge, which voids every row of a run
// without its evidence.
func TestSIPCaseJudges(t *testing.T) {
	for id, want := range map[string]string{
		"M13":  "m13-sip m13-ng m13-media m13-query m13-block",
		"NG13": "ng13-sip ng13-ng ng13-media ng13-block",
	} {
		obs, err := Judges[id](t.TempDir())
		var got []string
		for _, o := range obs {
			got = append(got, o.Kind)
			if o.Result != "void" {
				t.Errorf("%s of an empty directory: %s %s %q, want it void", id, o.Kind, o.Result, o.Reasons)
			}
		}
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("%s of an empty directory: rows %q, %v; want %s", id, got, err, want)
		}
	}
}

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
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

func TestMissed(t *testing.T) {
	const resume = "call a-caller resume: call a was not resumed within 120 s\n"
	step := func(result string) string {
		return `{"id": "hold", "result": "SIP/2.0 500 x"}` + "\n" + `{"id": "resume", "result": "` + result + `"}` + "\n"
	}
	for _, tc := range []struct{ name, missed, steps, want string }{
		{"no block for C", "cluster: relay-c has no block within 120 s\n", "", "fail relay-c has no block"},
		{"cut within the reason", "cluster: relay-c has no bl", "", "fail relay-c has no bl"},
		{"cut before the reason", "cluster", "", "void missed.txt is empty or ends within a line"},
		{"empty", "", "", "void missed.txt is empty"},
		{"an unknown line", "x: y\n", "", `void missed.txt: "x: y\n" names nothing known`},
		{"the resume refused", resume, step("SIP/2.0 481 Call/Transaction Does Not Exist"), "fail call a was not resumed within 120 s: SIP/2.0 481"},
		{"the resume not answered", resume, step("SIP/2.0 408 Request Timeout"), "fail call a was not resumed within 120 s: SIP/2.0 408"},
		{"the resume accepted late", resume, step("SIP/2.0 200 OK"), "void call a was not resumed within 120 s"},
		{"the resume not sent", resume, step("no call"), "void call a was not resumed within 120 s"},
		{"no record of the resume", resume, `{"id": "hold", "result": "SIP/2.0 500 x"}` + "\n", "void call a was not resumed within 120 s"},
		{"no record of the UA", resume, "", "void call a was not resumed within 120 s"},
		{"a broken record before it", resume, "{\n" + step("SIP/2.0 481 x"), "fail call a was not resumed within 120 s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{filepath.Join(dir, "missed.txt"): tc.missed}
			if tc.steps != "" {
				files[filepath.Join(dir, "ua", "a-caller", "steps.jsonl")] = tc.steps
			}
			labfake.WriteFiles(t, files)
			if o, ok, err := Missed(dir); err != nil || !ok || !first(o, "x04-missed", tc.want) {
				t.Errorf("Missed() = %+v, %t, %v; want %q", o, ok, err, tc.want)
			}
		})
	}
	if o, ok, err := Missed(t.TempDir()); ok || err != nil {
		t.Errorf("Missed() without missed.txt = %+v, %t, %v; want none", o, ok, err)
	}
}

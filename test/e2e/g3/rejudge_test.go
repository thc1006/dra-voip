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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// TestRunnerGuards judges again the runs that the runner made.
func TestRejudge(t *testing.T) {
	const driven = `{"kind":"g3-driver","result":"holds"}`
	for _, tc := range []struct {
		name, run    string // "" leaves no run.json
		files        string // names of more files, or directories that end in /
		want, reason string
	}{
		{name: "a script's run on kind", files: "modules-before.txt", want: "PASS"},
		{name: "nothing shows kind", want: "INVALID", reason: "run.json: no such file"},
		{name: "the runner stopped before run.json", files: "modules-before.txt driver.log", want: "INVALID", reason: "run.json: no such file"},
		{name: "record without run.json", files: "modules-before.txt record/", want: "INVALID", reason: "run.json: no such file"},
		{name: "run.json cut", run: `{"observations":[`, files: "modules-before.txt", want: "INVALID", reason: "run.json: unexpected end of JSON input"},
		{name: "run.json without rows", run: `{"environment":"kind"}`, want: "INVALID", reason: "has no observations"},
		{name: "run.json null", run: `null`, want: "INVALID", reason: "has no observations"},
		{name: "run.json of kind, not the runner's", run: `{"variant":"one","environment":"kind","observations":[{"kind":"t00-seen","result":"holds"}]}`, want: "PASS"},
		{name: "a lab run without a driver row", run: `{"environment":"lab","observations":[{"kind":"t00-seen","result":"holds"}]}`,
			want: "INVALID", reason: "does not say how the driver ended"},
		{name: "no driver row beside driver.log", run: `{"environment":"kind","observations":[{"kind":"t00-seen","result":"holds"}]}`, files: "driver.log",
			want: "INVALID", reason: "does not say how the driver ended"},
		{name: "no driver row beside record", run: `{"environment":"kind","observations":[{"kind":"t00-seen","result":"holds"}]}`, files: "record/",
			want: "INVALID", reason: "does not say how the driver ended"},
		{name: "the runner's rows hold", run: `{"variant":"one","observations":[` + driven + `]}`, want: "PASS"},
		{name: "the driver failed", run: `{"observations":[{"kind":"g3-driver","result":"void","reasons":["execution/g3-driver: exit status 3"]}]}`,
			want: "INVALID", reason: "[execution/g3-driver: exit status 3]"},
		{name: "the setup failed", run: `{"observations":[{"kind":"g3-setup","result":"void","reasons":["execution/g3-setup: x"]}]}`,
			files: "driver.log", want: "INVALID", reason: "[execution/g3-setup: x]"},
		{name: "the setup alone", run: `{"observations":[{"kind":"g3-setup","result":"holds"}]}`, files: "driver.log",
			want: "INVALID", reason: "does not say how the driver ended"},
		{name: "the case's rows are judged anew", run: `{"observations":[` + driven + `,{"kind":"t00-seen","result":"fail","reasons":["content/t00-seen: x"]}]}`, want: "PASS"},
		{name: "the guards are judged anew", run: `{"g2":{"guardLines":{},"replies403":0},"observations":[` + driven + `,{"kind":"g3-kamailio-guards","result":"fail","reasons":["x"]}]}`,
			files: "record/g2/", want: "PASS"},
		{name: "the guards' row without counts", run: `{"observations":[` + driven + `,{"kind":"g3-kamailio-guards","result":"fail","reasons":["x"]}]}`, want: "FAIL", reason: "[x]"},
		{name: "counts without record", run: `{"g2":{"guardLines":{},"replies403":1},"observations":[` + driven + `]}`, want: "FAIL", reason: "G2-FORBIDDEN"},
		{name: "G2, no counts", run: `{"observations":[` + driven + `]}`, files: "record/g2/", want: "INVALID", reason: "were not counted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeCase(t, t.TempDir())
			dir := filepath.Join(t.TempDir(), "one")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			edit(t, dir, "seen", "one")
			if tc.run != "" {
				edit(t, dir, "run.json", tc.run)
			}
			for f := range strings.FieldsSeq(tc.files) {
				if !strings.HasSuffix(f, "/") {
					edit(t, dir, f, "x\n")
				} else if err := os.MkdirAll(filepath.Join(dir, f), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Chdir(dir)
			r, err := Rejudge("T00", ".")
			if err != nil || r.Verdict.Value != runjson.VerdictValue(tc.want) || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), tc.reason) {
				t.Errorf("Rejudge() = %+v, %v; want %s with %q", r.Verdict, err, tc.want, tc.reason)
			}
		})
	}
}

// A judge may choose the variant by the directory's name.
func TestRejudgeRenamed(t *testing.T) {
	fakeCase(t, t.TempDir())
	dir := t.TempDir()
	edit(t, dir, "seen", "one")
	edit(t, dir, "run.json", `{"variant":"one","observations":[{"kind":"g3-driver","result":"holds"}]}`)
	if _, err := Rejudge("T00", dir); err == nil || !strings.Contains(err.Error(), `variant "one"`) {
		t.Errorf("Rejudge() of variant one in %s = %v, want an error that names it", dir, err)
	}
}

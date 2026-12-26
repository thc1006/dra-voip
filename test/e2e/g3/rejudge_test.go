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
	for _, tc := range []struct {
		name, run    string // "" leaves no run.json
		g2, log      bool   // the run has record/g2, driver.log
		want, reason string
	}{
		{name: "a script's run", want: "PASS"},
		{name: "the runner stopped before run.json", log: true, want: "INVALID", reason: "run.json: no such file"},
		{name: "the runner's rows hold", run: `{"observations":[{"kind":"g3-driver","result":"holds"}]}`, want: "PASS"},
		{name: "the driver failed", run: `{"observations":[{"kind":"g3-driver","result":"void","reasons":["execution/g3-driver: exit status 3"]}]}`,
			want: "INVALID", reason: "exit status 3"},
		{name: "the case's rows are judged anew", run: `{"observations":[{"kind":"t00-seen","result":"fail","reasons":["content/t00-seen: x"]}]}`, want: "PASS"},
		{name: "the guards are judged anew", run: `{"g2":{"guardLines":{},"replies403":0},"observations":[{"kind":"g3-kamailio-guards","result":"fail","reasons":["x"]}]}`,
			g2: true, want: "PASS"},
		{name: "G2, no run.json", g2: true, want: "INVALID", reason: "were not counted"},
		{name: "G2, no record in run.json", run: `{"observations":[]}`, g2: true, want: "INVALID", reason: "were not counted"},
		{name: "run.json cut", run: `{"observations":[`, want: "INVALID", reason: "run.json: unexpected end of JSON input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeCase(t, t.TempDir())
			dir := filepath.Join(t.TempDir(), "one")
			if err := os.MkdirAll(filepath.Join(dir, "record"), 0o755); err != nil {
				t.Fatal(err)
			}
			edit(t, dir, "seen", "one")
			if tc.run != "" {
				edit(t, dir, "run.json", tc.run)
			}
			if tc.log {
				edit(t, dir, "driver.log", "driving\n")
			}
			if tc.g2 {
				if err := os.Mkdir(filepath.Join(dir, "record", "g2"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			r, err := Rejudge("T00", dir)
			if err != nil || r.Verdict.Value != runjson.VerdictValue(tc.want) || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), tc.reason) {
				t.Errorf("Rejudge() = %+v, %v; want %s with %q", r.Verdict, err, tc.want, tc.reason)
			}
		})
	}
}

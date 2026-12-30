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
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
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

// A run holds only when its files, and those of its calls, are as their
// run.json lists them.
func TestRejudgeFiles(t *testing.T) {
	list := func(path, content string) string {
		return fmt.Sprintf(`"files":[{"path":%q,"sha256":"%x"}]`, path, sha256.Sum256([]byte(content)))
	}
	for _, tc := range []struct{ file, content, want, reason string }{
		{"driver.log", "log\n", "PASS", ""},
		{"driver.log", "", "INVALID", "driver.log has SHA-256 "},
		{"call/capture/bridge.pcap", "part", "INVALID", "call/run.json: capture/bridge.pcap has SHA-256 "},
		{"call/run.json", "{", "INVALID", "call/run.json: unexpected end of JSON input"},
		{"call/run.json", "{" + list("ua-a/out/rec.wav", "x") + "}", "INVALID", "call/run.json: open call/ua-a/out/rec.wav: no such file"},
	} {
		fakeCase(t, t.TempDir())
		dir := filepath.Join(t.TempDir(), "one")
		for name, content := range map[string]string{"seen": "one", "driver.log": "log\n", "call/capture/bridge.pcap": "whole",
			"call/run.json": "{" + list("capture/bridge.pcap", "whole") + "}",
			"run.json":      `{"observations":[{"kind":"g3-driver","result":"holds"}],` + list("driver.log", "log\n") + "}"} {
			writeFile(t, filepath.Join(dir, name), content)
		}
		writeFile(t, filepath.Join(dir, tc.file), tc.content)
		r, err := Rejudge("T00", dir)
		if err != nil || r.Verdict.Value != runjson.VerdictValue(tc.want) || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), tc.reason) {
			t.Errorf("%s as %q: %+v, %v; want %s with %q", tc.file, tc.content, r.Verdict, err, tc.want, tc.reason)
		}
	}
}

// A run that plans no call holds without one, and a run that lacks its
// planned call is void.
func TestRejudgeNoCall(t *testing.T) {
	r := refused(t)
	failed := r.Pods[0]
	failed.Status.Phase = corev1.PodFailed
	r.Pods = append(r.Pods, failed, relayY("relay-y-claim", true))
	planned := writeD12(t, r)
	writeFile(t, filepath.Join(planned, "install.txt"), "g2 blocks=1 seed=7\n")
	for _, tc := range []struct{ name, id, dir, want, reason string }{
		{"D12 without G2", "D12", writeD12(t, r), "PASS", ""},
		{"D13", "D13", writeD13(t), "PASS", ""},
		{"D14 before the grant", "D14", writeD14(t, ""), "PASS", ""},
		{"D12 with G2, its call missing", "D12", planned, "INVALID", "call/run.json: no such file"},
	} {
		edit(t, tc.dir, "run.json", `{"observations":[{"kind":"g3-driver","result":"holds"}]}`)
		r, err := Rejudge(tc.id, tc.dir)
		if err != nil || r.Verdict.Value != runjson.VerdictValue(tc.want) || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), tc.reason) {
			t.Errorf("%s: %+v, %v; want %s with %q", tc.name, r.Verdict, err, tc.want, tc.reason)
		}
	}
}

// A run in also/ is judged again from the files of its variant, into its own
// verdict.json, and as strictly.
func TestRejudgeAlso(t *testing.T) {
	for _, tc := range []struct{ file, content, want, reason string }{
		{"driver.log", "driven\n", "PASS", ""},
		{"driver.log", "", "INVALID", "driver.log has SHA-256 "},
		{"x-1/run.json", `{"files":[{"path":"rec.wav"}]}`, "INVALID", "x-1/run.json: open x-1/rec.wav: no such file"},
		{"seen", "two", "FAIL", "acceptance-limit/t00-seen: two"},
	} {
		root, dir := t.TempDir(), filepath.Join(t.TempDir(), "T00")
		c := fakeCase(t, root)
		c.Variants[0].Also = []string{"T98"}
		Judges["T98"] = Judges["T00"]
		t.Cleanup(func() { delete(Judges, "T98") })
		a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one"}, Purpose: "check", Environment: "kind"}
		if _, err := (&Runner{Root: root, Head: "c0ffee", Look: recordAll}).Run(t.Context(), c, a, 5, dir); err != nil {
			t.Fatal(err)
		}
		also, own := filepath.Join(dir, "also", "T98", "one"), filepath.Join(dir, "one", "verdict.json")
		if err := errors.Join(os.Remove(filepath.Join(also, "verdict.json")), os.Remove(own)); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "one", tc.file), tc.content)
		r, err := Rejudge("T98", also)
		if err != nil || r.Verdict.Value != runjson.VerdictValue(tc.want) || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), tc.reason) {
			t.Errorf("%s as %q: %+v, %v; want %s with %q", tc.file, tc.content, r.Verdict, err, tc.want, tc.reason)
		}
		if !exists(also, "verdict.json") || exists(own) {
			t.Errorf("%s as %q: verdict.json is not in %s alone", tc.file, tc.content, also)
		}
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

// The missing variant is one void with one reason, beside what the case's
// judge finds.
func TestRejudgeNoVariant(t *testing.T) {
	old := Judges["M12"]
	t.Cleanup(func() { Judges["M12"] = old })
	for _, tc := range []struct {
		id    string
		found g1.Observation // by M12's judge
		want  runjson.VerdictValue
	}{
		{"M12", g1.Observation{Kind: "call", Result: "fail", Reasons: []runjson.Reason{"acceptance-limit/call: silent"}}, "FAIL"},
		{"M12", g1.Observation{Kind: "call", Result: "holds"}, "INVALID"},
		{"X04", g1.Observation{}, "INVALID"},
	} {
		Judges["M12"] = func(string) ([]g1.Observation, error) { return []g1.Observation{tc.found}, nil }
		dir := t.TempDir()
		edit(t, dir, "run.json", `{"observations":[{"kind":"g3-driver","result":"holds"}]}`)
		r, err := Rejudge(tc.id, dir)
		kind := strings.ToLower(tc.id) + "-evidence"
		why := fmt.Sprintf("observation-requirement/%s: no variant %q", kind, filepath.Base(dir))
		void := slices.ContainsFunc(r.Observations, func(o g1.Observation) bool {
			return o.Kind == kind && o.Result == "void" && slices.Equal(o.Reasons, []runjson.Reason{runjson.Reason(why)})
		})
		if err != nil || r.Verdict.Value != tc.want || !void {
			t.Errorf("Rejudge() of %s with %+v = %+v of %+v, %v; want %s and %q", tc.id, tc.found, r.Verdict, r.Observations, err, tc.want, why)
		}
	}
}

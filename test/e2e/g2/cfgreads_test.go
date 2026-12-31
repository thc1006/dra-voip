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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// path-cfg-reads holds when each setting of g2.cfg was read back at the
// start and at the end, and voids when one or cfg-reads.json is missing.
func TestJudgmentsCfgReads(t *testing.T) {
	t.Parallel()
	const (
		start = "record/g2-start/kamailio/"
		end   = "record/g2/kamailio/"
	)
	for _, tc := range []struct {
		name           string
		file, old, new string // an edit after the reads; no old removes file
		again          bool   // whether cfg-reads.json is written after it
		want           string // in the reason; "" for holds
	}{
		{name: "read back"},
		{name: "no cfg-reads.json", file: cfgReads, want: "cfg-reads.json: no such file"},
		{name: "not read at the start", file: start + "cfg-get.txt", again: true, want: "g2-start/kamailio/cfg-get.txt: no such file"},
		{name: "a readable setting refused", file: end + "cfg-get.txt", old: "core.debug\t2 ", new: "core.debug\terror: 400 - Failed to get the variable", again: true,
			want: "cfg.get core.debug at the end answered"},
		{name: "a setting left out", file: cfgReads, old: `"debug"`, new: `"other"`, want: "is not what Kamailio answered"},
		{name: "an empty g2.cfg", file: end + "g2.cfg", old: "*", again: true, want: "lacks core.debug at the end"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := passing().write(t)
			for _, d := range []string{start, end} {
				if err := os.CopyFS(filepath.Join(dir, d), os.DirFS("../g1/testdata/g2record/record/g2/kamailio")); err != nil {
					t.Fatal(err)
				}
			}
			if err := WriteCfgReads(dir); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, tc.file)
			var err error
			switch tc.old {
			case "":
				if tc.file != "" {
					err = os.Remove(file)
				}
			case "*":
				err = os.Truncate(file, 0)
			default:
				var b []byte
				b, err = os.ReadFile(file)
				if s := strings.Replace(string(b), tc.old, tc.new, 1); err == nil {
					err = os.WriteFile(file, []byte(s), 0o644)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.again {
				_ = WriteCfgReads(dir)
			}
			js, files, err := Judgments(dir, filepath.Join(dir, "call"), time.Time{}, time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(js, func(j runjson.Judgment) bool { return j.ID == "path-cfg-reads" })
			if i < 0 {
				t.Fatal("no judgment path-cfg-reads")
			}
			if j := js[i]; tc.want == "" && j.Result != "holds" ||
				tc.want != "" && (j.Result != "void" || len(j.Reasons) != 1 || !strings.Contains(string(j.Reasons[0]), tc.want)) {
				t.Errorf("%s, reasons %q; want %q", j.Result, j.Reasons, tc.want)
			}
			kept := slices.ContainsFunc(files, func(f runjson.File) bool { return f.ID == "g2-cfg-reads" })
			if kept != (tc.file != cfgReads || tc.old != "") {
				t.Errorf("cfg-reads.json kept beside the call: %v", kept)
			}
		})
	}
}

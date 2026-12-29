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
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// flagFiles returns what upgradelab.sh keeps of the media flags when strict
// is kamailio.strictSource before the first step and after each.
func flagFiles(strict ...bool) map[string]string {
	offers := map[bool]string{false: "replace-origin", true: "replace-origin strict-source"}
	files := map[string]string{}
	for i, step := range []string{"before", "upgrade", "rollback", "upgrade-2", "relay-4"} {
		on := strict[min(i, 3)]
		files["media-"+step+"/offer-flags.txt"] = "k1 0 c1 -\n{\n\tname: ngf\n\ttype: string\n\tvalue: " + offers[on] + "\n}\n"
		if step != "relay-4" {
			files["values-"+step+".json"] = fmt.Sprintf(`{"kamailio": {"strictSource": %v}}`+"\n", on)
		}
	}
	return files
}

func TestOfferFlags(t *testing.T) {
	const on, off = "origin strict-source", "origin"
	always, never, switched := []bool{true, true, true, true}, []bool{false, false, false, false}, []bool{false, true, false, true}
	for _, tc := range []struct {
		name, variant  string
		strict         []bool
		file, old, new string // an edit of one file
		want           runjson.JudgmentResult
	}{
		{name: "on throughout", variant: "run", strict: always, want: "holds"},
		{name: "off, on, off, on", variant: "strict-source", strict: switched, want: "holds"},
		{name: "never off", variant: "strict-source", strict: always, want: "void"},
		{name: "never on", variant: "strict-source", strict: never, want: "void"},
		{"in the offers after the rollback", "strict-source", switched, "media-rollback/offer-flags.txt", off, on, "fail"},
		{"not in the offers after the upgrade", "strict-source", switched, "media-upgrade/offer-flags.txt", on, off, "fail"},
		{"not in the offers with relay-4", "run", always, "media-relay-4/offer-flags.txt", on, off, "fail"},
		{"never off, and not in the offers", "strict-source", always, "media-rollback/offer-flags.txt", on, off, "fail"},
		{"no value in the chart", "run", always, "values-upgrade.json", "strictSource", "strict", "void"},
		{"no flags of g2.cfg", "run", never, "media-upgrade/offer-flags.txt", "replace-origin", "", "void"},
	} {
		dir, files := filepath.Join(t.TempDir(), tc.variant), flagFiles(tc.strict...)
		if tc.file != "" {
			if strings.Count(files[tc.file], tc.old) != 1 {
				t.Fatalf("%s: %s does not have %q once", tc.name, tc.file, tc.old)
			}
			files[tc.file] = strings.Replace(files[tc.file], tc.old, tc.new, 1)
		}
		for name, s := range files {
			writeFile(t, filepath.Join(dir, name), s)
		}
		if o := offerFlags(dir); o.Result != tc.want {
			t.Errorf("%s: offerFlags() = %+v, want %s", tc.name, o, tc.want)
		}
	}
}

// A file that is missing, empty or cut voids what it would show, and hides
// no wrong flag of another step.
func TestOfferFlagsUnread(t *testing.T) {
	const wrong = "media-rollback/offer-flags.txt"
	for name, s := range flagFiles(true, true, true, true) {
		if strings.Contains(name, "rollback") {
			continue
		}
		// The cut takes the last flag, or the value.
		for how, left := range map[string]string{"missing": "", "empty": "", "cut": s[:strings.LastIndex(s, " ")]} {
			dir, files := t.TempDir(), flagFiles(true, true, true, true)
			if files[name] = left; how == "missing" {
				delete(files, name)
			}
			for file, s := range files {
				writeFile(t, filepath.Join(dir, file), s)
			}
			if o := offerFlags(dir); o.Result != "void" {
				t.Errorf("%s %s: offerFlags() = %+v, want void", name, how, o)
			}
			writeFile(t, filepath.Join(dir, wrong), strings.Replace(files[wrong], " strict-source", "", 1))
			if o := offerFlags(dir); o.Result != "fail" || len(o.Reasons) != 2 {
				t.Errorf("%s %s, and no strict-source after the rollback: offerFlags() = %+v, want fail with both reasons", name, how, o)
			}
		}
	}
}

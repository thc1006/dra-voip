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

func TestGuards(t *testing.T) {
	t.Parallel()
	const (
		ready  = "1(7) NOTICE: <script>: G2-READY\n"
		unread = `failed to open log file "/var/log/pods/kamailio/0.log": no such file or directory`
	)
	for _, tc := range []struct {
		name, log string // "" leaves no log
		result    runjson.JudgmentResult
		reason    string
	}{
		{"none", ready, "holds", ""},
		{"a shared address", ready + "1(7) WARNING: <script>: G2-SHARED-ADDRESS ea=10.89.0.3 ci=c1\n",
			"fail", "content/path-kamailio-guards: the log has 1 G2-SHARED-ADDRESS lines"},
		{"a 403", ready + "1(7) WARNING: <script>: G2-FORBIDDEN src=udp:10.77.0.23:5060 ci=c3\n",
			"fail", "content/path-kamailio-guards: the log has 1 G2-FORBIDDEN lines"},
		{"an empty log", " ", "void", "observation-requirement/path-kamailio-guards: the log has no G2-READY line"},
		{"a log not read whole", ready + unread, "void", "observation-requirement/path-kamailio-guards: kubelet did not read all of the log"},
		{"a shared address in a log not read whole", ready + "1(7) WARNING: <script>: G2-SHARED-ADDRESS ea=10.89.0.3 ci=c1\n" + unread,
			"fail", "content/path-kamailio-guards: the log has 1 G2-SHARED-ADDRESS lines"},
		{"a 403 and no G2-READY", "1(7) WARNING: <script>: G2-FORBIDDEN src=udp:10.77.0.23:5060 ci=c3\n",
			"fail", "content/path-kamailio-guards: the log has 1 G2-FORBIDDEN lines"},
		{"no log", "", "void", "observation-requirement/path-kamailio-guards: open "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := passing().write(t)
			if tc.log != "" {
				if err := os.WriteFile(filepath.Join(dir, "summary", "kamailio-kamailio.log"), []byte(tc.log), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			js, files, err := Judgments(dir, filepath.Join(dir, "call"), time.Time{}, time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(js, func(j runjson.Judgment) bool { return j.ID == "path-kamailio-guards" })
			if i < 0 {
				t.Fatal("no judgment path-kamailio-guards")
			}
			j := js[i]
			if j.Result != tc.result || len(j.Reasons) != min(len(tc.reason), 1) || tc.reason != "" && !strings.HasPrefix(string(j.Reasons[0]), tc.reason) {
				t.Errorf("result %s, reasons %q; want %s and %q", j.Result, j.Reasons, tc.result, tc.reason)
			}
			kept := slices.ContainsFunc(files, func(f runjson.File) bool { return f.ID == "g2-kamailio-log" })
			if kept != (tc.log != "") || kept != slices.Contains(j.Evidence, "g2-kamailio-log") {
				t.Errorf("log kept %v, evidence %v; want the log kept and named when there is one", kept, j.Evidence)
			}
		})
	}
}

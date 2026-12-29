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

package sip

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReadHold(t *testing.T) {
	log, err := os.ReadFile(filepath.Join("testdata", "m13", "ua-a", "sip.log"))
	if err != nil {
		t.Fatal(err)
	}
	const pod = `{"spec": {"containers": [{"name": "postgres", "args": ["x"]}, {"name": "kamailio", "args": ["-A", "HASH_TABLE_TOUT=300"]}, {"name": "executor", "args": ["y"]}]},
		"status": {"containerStatuses": [{"name": "postgres", "restartCount": 1}, {"name": "kamailio", "restartCount": 0}]}}`
	for _, tc := range []struct {
		name, pods, before string
		want               M06HoldRun
	}{
		{"as it should", `{"items": [` + pod + `]}`, "1\n",
			M06HoldRun{Args: []string{"-A", "HASH_TABLE_TOUT=300"}, Second: "c2", Totals: [2]int{1, 0}}},
		{"two Pods", `{"items": [` + pod + `, ` + pod + `]}`, "1\n",
			M06HoldRun{Second: "c2", Totals: [2]int{1, 0}, SceneUnread: []string{"kamailio-pods.json: 2 Pods of Kamailio, want one"}}},
		{"Kamailio restarted", `{"items": [` + strings.NewReplacer(`"restartCount": 0`, `"restartCount": 1`, `"restartCount": 1`, `"restartCount": 0`).Replace(pod) + `]}`, "1\n",
			M06HoldRun{Args: []string{"-A", "HASH_TABLE_TOUT=300"}, Second: "c2", Totals: [2]int{1, 0},
				SceneUnread: []string{"kamailio-pods.json: does not show that Kamailio did not restart, which empties its table"}}},
		// kamcmd exits with 0 for a command that Kamailio does not know.
		{"no count", `{"items": [` + pod + `]}`, "error: 500 - command not found\n",
			M06HoldRun{Args: []string{"-A", "HASH_TABLE_TOUT=300"}, Second: "c2",
				SceneUnread: []string{`total-before.txt: strconv.Atoi: parsing "error: 500 - command not found": invalid syntax`}}},
	} {
		dir := t.TempDir()
		for name, b := range map[string]string{
			"kamailio-pods.json": tc.pods, "total-before.txt": tc.before, "total-after.txt": "0\n",
			"second/ua-c/out/steps.jsonl": `{"id": "call", "callID": "c2"}` + "\n",
			"second/ua-c/out/sip.log":     string(log), "second/ua-c/out/exit-status": "0\n",
			"second/ua-d/out/sip.log": string(log), "second/ua-d/out/exit-status": "0\n",
		} {
			path := filepath.Join(dir, name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(b), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		if got := readHold(dir, Run{}); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
	if got := readHold(t.TempDir(), Run{}); len(got.SceneUnread) != 8 || !strings.Contains(got.SceneUnread[3], "missing or empty") {
		t.Errorf("an empty run: unread %q, want each of the eight files", got.SceneUnread)
	}
}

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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// Every exit reads the clocks a second time, after all it has kept.
func TestX04LastClocks(t *testing.T) {
	const on = `on() { echo "on $*" >>"$calls"; date +%s%N; }; `
	for name, tc := range map[string]struct {
		rows string
		want []string
	}{
		"a whole run": {"row_0; x04_whole=1", []string{"on 10.78.0.22 date", "on 10.78.0.22 date"}},
		"a cut run":   {"steps=(7); row_0; row_1; row_3", []string{"/journal/u-relay-b/ng.journal\n", "on 10.78.0.22 date"}},
	} {
		calls, out, ok := driver(t, journalSh+on+tc.rows)
		clocks, _ := os.ReadFile(filepath.Join(out, "clocks.txt"))
		if !ok || strings.Count(string(clocks), "\n") != 4 || !labfake.InOrder(calls, tc.want) {
			t.Errorf("%s: ok %t, clocks.txt %q, calls\n%s\nwant four lines and in order %q", name, ok, clocks, calls, tc.want)
		}
	}
}

// Calls a and b talk for 10 s once they are set up and resumed.
func TestX04Talks(t *testing.T) {
	for row, want := range map[string]string{"row_6": "sipcase b invite\n", "row_9": "sipcase a resume\n"} {
		calls, _, ok := driver(t, identSh+logSleep+`steps=(7); row_1; row_2; row_3; row_7; row_8; echo begin >>"$calls"; `+row+`; echo end >>"$calls"`)
		if !ok || !labfake.InOrder(calls, []string{"begin\n", want, "sleep 10\nend\n"}) {
			t.Errorf("%s: ok %t, calls\n%s\nwant %q and then the talk at its end", row, ok, calls, want)
		}
	}
}

// A sample keeps no state.db of which no two copies agreed.
func TestX04SampleTorn(t *testing.T) {
	const node = `node_sh() { [[ $2 == cut* ]] || printf 'false\nfalse\n'; echo 12.34; }; c_waits=u-c; `
	for on, want := range map[string]bool{"echo db": true, "date +%s%N": false} {
		_, out, ok := driver(t, node+`on() { `+on+`; }; node_sample held`)
		_, err := os.Stat(filepath.Join(out, "refused/held.db"))
		_, errJSON := os.Stat(filepath.Join(out, "refused/held.json"))
		if !ok || (err == nil) != want || errJSON != nil {
			t.Errorf("copies by %q: ok %t, held.db kept %t, held.json %v; want %t and a held.json", on, ok, err == nil, errJSON, want)
		}
	}
}

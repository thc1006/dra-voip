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
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// driver runs script in bash after sourcing workerdrv.sh on the fake lab
// and x04lib.sh, and returns the fake lab's log of calls, OUT_DIR and
// whether the script succeeded.
func driver(t *testing.T, script string) (calls, out string, ok bool) {
	t.Helper()
	env, calls := labfake.Lab(t, `case "$*" in
  *"get resourceclaims,setauthorities -A -o json") [ -z "${FAKE_FAIL:-}" ] || exit 1; echo '{"items": []}' ;;
esac`)
	out = t.TempDir()
	cmd := exec.Command("bash", "-c", `set -o errexit -o nounset -o pipefail
. test/e2e/g2/workerdrv.sh "$1"
. test/e2e/g2/x04lib.sh
drv_up
`+script, "x04", out)
	cmd.Dir = "../../../.."
	cmd.Env = append(os.Environ(), env...)
	b, err := cmd.CombinedOutput()
	t.Logf("%s", b)
	c, _ := os.ReadFile(calls)
	return string(c), out, err == nil
}

func TestX04List(t *testing.T) {
	_, out, ok := driver(t, "x04_list; FAKE_FAIL=1 x04_list; x04_list")
	lists, _ := os.ReadFile(filepath.Join(out, "lists.jsonl"))
	beats, _ := os.ReadFile(filepath.Join(out, "heartbeat.txt"))
	if !ok || string(lists) != "{\"items\":[]}\n{\"items\":[]}\n" || strings.Count(string(beats), "\n") != 2 {
		t.Errorf("x04_list three times, the second failing: ok %t, lists %q, beats %q; want two of each", ok, lists, beats)
	}
}

func TestX04Watch(t *testing.T) {
	// The lists go on in the background.
	calls, _, ok := driver(t, `x04_watch; try_await 30 test -s "$out/heartbeat.txt"; end_watches`)
	if !ok {
		t.Errorf("x04_watch failed, calls\n%s", calls)
	}
	// The watches start in the background, in any order.
	for _, w := range []string{"resourceclaims -A", "pods -n voip-ns1", "pods -n voip-ns2", "setauthorities", "relayepochs",
		"relaydrains", "blockquarantines", "events -A"} {
		if want := "get " + w + " --watch --output-watch-events -o json\n"; !strings.Contains(calls, want) {
			t.Errorf("x04_watch calls\n%s\nwant %q", calls, want)
		}
	}
}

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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// q04Reuse is reuse.json of a run where stale packets reached a reused port.
const q04Reuse = `{"firstCall": "c1", "old": "10.77.0.22:4000", "oldPort": "10.77.0.11:20000", "reuse": {}, "stale": 40, "forwarded": 0}`

// q04Kamailio is Kamailio's one Pod with args as its container's.
func q04Kamailio(args string) string {
	return `{"items": [{"spec": {"containers": [{"name": "kamailio", "args": [` + args + `]}]}}]}`
}

func TestQ04(t *testing.T) {
	const marked, strict = "ended\t1025\ndeleted\t1030\ngone\t1040\nread\t1200\n", `"-A", "WITH_STRICT_SOURCE"`
	quarantined, available := blockLog(1020, "Cleaning", "Cleaning", "Quarantined"), blockLog(1020, "Cleaning", "Cooling", "Available")
	none := `{"notCovered": "no later call got the old sender's relay port", "stale": 0}`
	for _, tc := range []struct {
		name, variant, args, reuse, log string
		dropped, off                    int64
		want                            [2]runjson.JudgmentResult
	}{
		{"reused", "strict-source", strict, q04Reuse, quarantined, 5, 1030, [2]runjson.JudgmentResult{"holds", "holds"}},
		{"reused from any source", "any-source", "", q04Reuse, quarantined, 5, 1030, [2]runjson.JudgmentResult{"holds", "holds"}},
		{"strict-source still on", "any-source", strict, q04Reuse, quarantined, 5, 1030, [2]runjson.JudgmentResult{"void", "holds"}},
		{"strict-source off", "strict-source", "", q04Reuse, quarantined, 5, 1030, [2]runjson.JudgmentResult{"void", "holds"}},
		{"no reuse", "strict-source", strict, none, quarantined, 5, 1030, [2]runjson.JudgmentResult{"void", "holds"}},
		{"no old packet", "strict-source", strict, strings.Replace(q04Reuse, `"stale": 40`, `"stale": 0`, 1), quarantined, 5, 1030, [2]runjson.JudgmentResult{"void", "holds"}},
		{"no BYE dropped", "strict-source", strict, q04Reuse, quarantined, 0, 1030, [2]runjson.JudgmentResult{"void", "holds"}},
		{"the cut ended early", "strict-source", strict, q04Reuse, quarantined, 5, 1020, [2]runjson.JudgmentResult{"void", "holds"}},
		{"available", "strict-source", strict, none, available, 0, 1030, [2]runjson.JudgmentResult{"void", "fail"}},
		{"no end", "strict-source", strict, q04Reuse, blockLog(1020, "Cleaning"), 5, 1030, [2]runjson.JudgmentResult{"holds", "void"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), tc.variant)
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "marks.tsv"): marked, filepath.Join(dir, "block"): "b1\n",
				filepath.Join(dir, "node-worker-a.log"): tc.log, filepath.Join(dir, "reuse.json"): tc.reuse,
				filepath.Join(dir, "kamailio-pods.json"): q04Kamailio(tc.args), filepath.Join(dir, "blockquarantines.json"): blockQuarantine("CleaningEvidenceConflict"),
				filepath.Join(dir, "cut", "injections", "faults.json"): q02Drops(t, tc.dropped, tc.off)})
			writeCaptures(t, filepath.Join(dir, "call"), 1025, false)
			obs, err := Q04(dir)
			if err != nil || len(obs) != 2 || obs[0].Kind != "q04-reuse" || obs[1].Kind != "q04-block-end" || obs[0].Result != tc.want[0] || obs[1].Result != tc.want[1] {
				t.Errorf("Q04() = %+v, %v; want %q", obs, err, tc.want)
			}
		})
	}
}

// Files that cannot be read do not hide an Available after Quarantined.
func TestQ04Unread(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "any-source")
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "marks.tsv"): "ended\t1025\ndeleted\t1030\ngone\t1040\nread\t1200\n", filepath.Join(dir, "block"): "b1\n",
		filepath.Join(dir, "node-worker-a.log"): blockLog(1020, "Cleaning", "Quarantined", "Available"), filepath.Join(dir, "kamailio-pods.json"): ""})
	for range 2 {
		if obs, err := Q04(dir); err != nil || len(obs) != 2 || obs[0].Result != "void" || obs[1].Result != "fail" {
			t.Errorf("Q04() = %+v, %v; want a void reuse and a failed block end", obs, err)
		}
		// Then without marks.tsv.
		_ = os.Remove(filepath.Join(dir, "marks.tsv"))
	}
}

// q04lab.sh drops ua-b's BYEs once relay-1 has the first call's media,
// reads the reuse when the calls have ended, and deletes relay-1 last.
func TestQ04Lab(t *testing.T) {
	fake := t.TempDir()
	env, calls := cutLab(t, fake, "1025\n1030\n1040\n1200\n")
	labfake.WriteFiles(t, map[string]string{filepath.Join(fake, "reuse"): q04Reuse, filepath.Join(fake, "pods"): q04Kamailio(`"WITH_STRICT_SOURCE"`)})
	out := filepath.Join(t.TempDir(), "strict-source")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "q04lab.sh"), out)
	cmd.Env = append(os.Environ(), env...)
	b, err := cmd.CombinedOutput()
	c, _ := os.ReadFile(calls)
	want := []string{"create -f -", "g0run faults -cut ua-b -off 180s", "g0run faults -plan", "g0run reuse -dir " + out + "/call -g2 " + out, "delete -n voip-ns1 pod/relay-1",
		"wait -n voip-ns1 --for=delete pod/relay-1", "logs -n dra-voip-system pod/node-a", "get blockquarantines"}
	if err != nil || !labfake.InOrder(string(c), want) || !strings.Contains(string(c), "-duration 20s -later 10 -hold 120s") || strings.Contains(string(c), "-media") {
		t.Errorf("q04lab.sh: %v\n%s\ncalls:\n%s\nwant %q in order, the calls and no media cut", err, b, c, want)
	}
	if obs, err := Q04(out); err != nil || len(obs) != 2 || obs[0].Result != "holds" || obs[1].Result != "holds" {
		t.Errorf("Q04() of q04lab.sh's run = %+v, %v; want it to hold", obs, err)
	}
}

func TestQ04LabFailed(t *testing.T) {
	failSteps(t, "q04lab.sh", "strict-source", map[string]string{"reuse": q04Reuse, "pods": q04Kamailio(`"WITH_STRICT_SOURCE"`)}, Q04, "pair", "reuse", "wait", "cut")
}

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
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// A lab run is judged by its waits and its last call too, whatever is
// missing of them, and a kind run is not.
func TestJudgeUpgradeWaits(t *testing.T) {
	t.Parallel()
	digests := strings.Join(baseImages[:], "\n") + "\nrelay@sha256:b\n"
	call := upgraded(baseImages, headImages).Calls["upgrade-2"]
	whole := string(wholeRun(t, call))
	call.Directions[0].Loss.EndToEnd.Lost = 3
	lossy := string(wholeRun(t, call))
	const (
		no   = "-" // no such file
		node = `{"type": "ADDED", "object": {"metadata": {"name": "worker-a"}, "status": {"conditions": [{"type": "Ready", "status": "%s"}]}}}`
	)
	ready := map[string]string{"late.txt": "relay-4-ready\n", "last-call": no, "image-nodes.txt": "worker-a\n", "nodes-watch.json": fmt.Sprintf(node, "True"), "nodes-whole": ""}
	readyBut := func(name, content string) map[string]string {
		files := maps.Clone(ready)
		files[name] = content
		return files
	}
	for _, tc := range []struct {
		name       string
		files      map[string]string
		unset      []string // the steps without the mark that each relay was set
		schemas    [2]uint32
		set, relay runjson.JudgmentResult
		want       string
	}{
		{name: "a call through relay-4", set: "holds", relay: "holds", want: "PASS"},
		{name: "packets lost", files: map[string]string{"call-last-2/run.json": lossy}, set: "holds", relay: "fail", want: "FAIL"},
		{name: "the call cut", files: map[string]string{"call-last-2/run.json": whole[:100]}, set: "holds", relay: "void", want: "INVALID"},
		{name: "last-call empty", files: map[string]string{"last-call": ""}, set: "holds", relay: "void", want: "INVALID"},
		{name: "no last call", files: map[string]string{"last-call": no}, set: "holds", relay: "void", want: "INVALID"},
		{name: "relay-4 not Ready", files: ready, set: "holds", relay: "fail", want: "FAIL"},
		{name: "relay-4 and worker-a not Ready", files: readyBut("nodes-watch.json", fmt.Sprintf(node, "False")), set: "holds", relay: "void", want: "INVALID"},
		{name: "relay-4 not Ready, no image", files: readyBut("image-nodes.txt", "worker-b\n"), set: "holds", relay: "void", want: "INVALID"},
		{name: "relay-4 not Ready, no watch", files: readyBut("image-nodes.txt", no), set: "holds", relay: "void", want: "INVALID"},
		{name: "relay-4 no candidate", files: map[string]string{"late.txt": "relay-4-candidate\n", "last-call": no}, set: "holds", relay: "fail", want: "FAIL"},
		{name: "no call through relay-4", files: map[string]string{"late.txt": "relay-4-calls\n", "last-call": no}, set: "holds", relay: "fail", want: "FAIL"},
		{name: "late.txt cut", files: map[string]string{"late.txt": "relay-4-ca", "last-call": no}, set: "holds", relay: "void", want: "INVALID"},
		{name: "a relay not set", files: map[string]string{"late.txt": "set-upgrade\n", "last-call": no}, unset: []string{"upgrade", "rollback", "upgrade-2"},
			set: "fail", relay: "void", want: "FAIL"},
		{name: "a relay not set after a refused rollback", files: map[string]string{"late.txt": "set-rollback\n", "last-call": no}, unset: []string{"rollback", "upgrade-2"},
			schemas: [2]uint32{1, 2}, set: "void", relay: "void", want: "FAIL"}, // helm of the rollback passed
		{name: "strict-source not in Kamailio's flags", files: map[string]string{"media-upgrade/offer-flags.txt": flagFiles(false, false, false, false)["media-upgrade/offer-flags.txt"]},
			set: "holds", relay: "holds", want: "FAIL"},
		{name: "relay-1's arguments changed", files: map[string]string{"media-upgrade/argv.txt": strings.Replace(argvFiles()["media-upgrade/argv.txt"], "--port-max=1003", "--port-max=1007", 1)},
			set: "holds", relay: "holds", want: "FAIL"},
		{name: "no image of the base's executor", files: map[string]string{"digests-base.txt": digests}, set: "holds", relay: "holds", want: "INVALID"},
		{name: "a step without the mark", unset: []string{"upgrade-2"}, set: "void", relay: "holds", want: "INVALID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := upgraded(baseImages, headImages)
			if tc.schemas != [2]uint32{} {
				u.Schemas = tc.schemas
			}
			for _, s := range upgradeSteps {
				if !slices.Contains(tc.unset, s.name) {
					u.Marks[s.name+"-set"] = u.Marks[s.name+"-done"]
				}
			}
			dir := writeUpgrade(t, u)
			files := flagFiles(true, true, true, true)
			maps.Copy(files, argvFiles())
			maps.Copy(files, map[string]string{"base-values.yaml": "{}\n", "digests-base.txt": digests + "executor@sha256:b\n", "last-call": "last-2\n", "call-last-2/run.json": whole})
			maps.Copy(files, tc.files)
			for name, b := range files {
				if b != no {
					writeFile(t, filepath.Join(dir, name), b)
				}
			}
			obs, err := JudgeUpgrade(dir)
			if err != nil || verdict(obs) != tc.want {
				t.Errorf("JudgeUpgrade() = %s %+v, %v, want %s", verdict(obs), obs, err, tc.want)
			}
			got := map[string]runjson.JudgmentResult{}
			for _, o := range obs {
				got[o.Kind] = o.Result
			}
			if got[upgradeSet] != tc.set || got[upgradeRelay] != tc.relay {
				t.Errorf("%s = %q and %s = %q, want %q and %q", upgradeSet, got[upgradeSet], upgradeRelay, got[upgradeRelay], tc.set, tc.relay)
			}
		})
	}
}

// Each file that only upgradelab.sh writes tells its run from one on kind.
func TestJudgeUpgradeLabRun(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"base-values.yaml", "values-before.json", "media-before/argv.txt", "kamailio-pods/k0.log", "kamailio-pods.txt", "last-call", "late.txt"} {
		dir := writeUpgrade(t, upgraded(baseImages, headImages))
		writeFile(t, filepath.Join(dir, name), "")
		if obs, err := JudgeUpgrade(dir); err != nil || verdict(obs) != "INVALID" {
			t.Errorf("with %s: JudgeUpgrade() = %s %+v, %v, want INVALID", name, verdict(obs), obs, err)
		}
	}
}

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
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// q02Drops are the records of ua-b's cut, each drop of n packets and
// ended at second off, or not seen to end with off 0.
func q02Drops(t *testing.T, n, off int64) string {
	t.Helper()
	var end *time.Time
	if off != 0 {
		at := time.Unix(off, 0)
		end = &at
	}
	var ins []runjson.Injection
	for _, id := range []runjson.ID{"bye-to-ua-b", "bye-from-ua-b", "media-ua-b"} {
		ins = append(ins, runjson.Injection{ID: id, Observed: true, NFTCounter: &runjson.NFTCounter{After: n}},
			runjson.Injection{ID: id + "-off", Observed: true, EMin: end})
	}
	b, err := json.Marshal(ins)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestQ02(t *testing.T) {
	const marked = "deleted\t1030\ngone\t1040\nread\t1330\n"
	quarantined := blockLog(1020, "Cleaning", "Cleaning", "Cleaning", "Quarantined")
	late := strings.Replace(quarantined, "1050000000000", "1200000000000", 1)
	for _, tc := range []struct {
		name, log, marks string
		dropped, off     int64
		last             int64
		rtpOnly          bool
		want             runjson.JudgmentResult
	}{
		{"quarantined", quarantined, marked, 5, 1320, 1290, false, "holds"},
		{"available, and ua-b silent", blockLog(1020, "Cleaning", "Cooling", "Available"), marked, 0, 1320, 1010, false, "fail"},
		{"the node restarted", blockLog(1041, "Cleaning", "Quarantined"), marked, 5, 1320, 1290, false, "void"},
		{"nothing dropped", quarantined, marked, 0, 1320, 1290, false, "void"},
		{"the cut's end not observed", quarantined, marked, 5, 0, 1290, false, "void"},
		{"the cut ended early", quarantined, marked, 5, 1100, 1290, false, "void"},
		{"quarantined late", late, marked, 5, 1320, 1290, false, "holds"},
		{"the cut ended before the block", late, marked, 5, 1150, 1290, false, "void"},
		{"ua-b ended early", quarantined, marked, 5, 1320, 1045, false, "void"},
		{"no RTCP", quarantined, marked, 5, 1320, 1290, true, "void"},
		{"the log read early", quarantined, "deleted\t1030\ngone\t1040\nread\t1100\n", 5, 1320, 1290, false, "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeCaptures(t, filepath.Join(dir, "call"), tc.last, tc.rtpOnly)
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "marks.tsv"): tc.marks, filepath.Join(dir, "block"): "b1\n",
				filepath.Join(dir, "node-worker-a.log"): tc.log, filepath.Join(dir, "blockquarantines.json"): blockQuarantine("CleaningDeadline"),
				filepath.Join(dir, "cut", "injections", "faults.json"): q02Drops(t, tc.dropped, tc.off)})
			obs, err := Q02(dir)
			if err != nil || len(obs) != 1 || obs[0].Kind != "q02-block-end" || obs[0].Result != tc.want {
				t.Errorf("Q02() = %+v, %v; want q02-block-end %s", obs, err, tc.want)
			}
		})
	}
}

// A drop record that cannot be read, and captures that are missing, do not
// hide an Available after Quarantined.
func TestQ02Unread(t *testing.T) {
	dir := t.TempDir()
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "marks.tsv"): "deleted\t1030\ngone\t1040\nread\t1330\n", filepath.Join(dir, "block"): "b1\n",
		filepath.Join(dir, "node-worker-a.log"):                blockLog(1020, "Cleaning", "Quarantined", "Available"),
		filepath.Join(dir, "cut", "injections", "faults.json"): ""})
	if obs, err := Q02(dir); err != nil || len(obs) != 1 || obs[0].Result != "fail" {
		t.Errorf("Q02() = %+v, %v; want a fail", obs, err)
	}
}

// A marks.tsv that is missing or cut hides no failure in the node's log.
func TestQ02Unmarked(t *testing.T) {
	for _, marks := range []string{"", "deleted\t1030\ngo"} {
		dir := t.TempDir()
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "marks.tsv"): marks, filepath.Join(dir, "block"): "b1\n",
			filepath.Join(dir, "node-worker-a.log"): blockLog(1020, "Cleaning", "Quarantined", "Available")})
		if marks == "" {
			if err := os.Remove(filepath.Join(dir, "marks.tsv")); err != nil {
				t.Fatal(err)
			}
		}
		if obs, err := Q02(dir); err != nil || obs[0].Result != "fail" {
			t.Errorf("Q02() with marks.tsv %q = %+v, %v; want a fail", marks, obs, err)
		}
	}
}

// cutLab is a fake lab whose relay-1 has block b1 and media at once, and
// got the call's delete once ua-b's cut started. dra-voip-node logs b1's
// Quarantined, the fake date prints times, one a call, and g0run copies
// what is in fake. A step whose fail- file is in fake fails.
func cutLab(t *testing.T, fake, times string) (env []string, calls string) {
	t.Helper()
	env, calls = labfake.Lab(t, `case "$*" in
*"create -f -"*) cat >/dev/null ;;
*"pod relay-1 -o jsonpath"*) echo claim-1 ;;
*"resourceclaim -o json claim-1"*) echo '{"metadata": {"uid": "u1"}, "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}' ;;
*"get setauthorities"*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*"relay-1 -c relay"*)
  for i in 1 2 3 4; do echo "Confirmed peer address"; done
  [ ! -e `+fake+`/cut ] || echo "Received command 'delete'" ;;
*"get pod -n dra-voip-system"*) echo pod/node-a ;;
*"logs -n dra-voip-system pod/node-a"*) cat `+fake+`/node.log ;;
*"get pods -n kamailio"*) cat `+fake+`/pods ;;
*"wait -n voip-ns1 --for=delete"*) [ ! -e `+fake+`/fail-wait ] ;;
*"get blockquarantines"*) cat `+fake+`/quarantines ;;
*) echo '{}' ;;
esac
`)
	bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
	stage := strings.TrimPrefix(env[2], "STAGE=")
	writeCaptures(t, filepath.Join(fake, "call"), 1290, false)
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(fake, "node.log"):                           blockLog(1020, "Cleaning", "Cleaning", "Cleaning", "Quarantined"),
		filepath.Join(fake, "quarantines"):                        blockQuarantine("CleaningDeadline"),
		filepath.Join(fake, "times"):                              times,
		filepath.Join(fake, "drops", "injections", "faults.json"): q02Drops(t, 5, 1320),
		filepath.Join(bin, "date"): `#!/bin/sh
[ "$1" = +%s.%N ] || exec /bin/date "$@"
head -n 1 ` + fake + `/times && sed -i 1d ` + fake + `/times
`,
		filepath.Join(stage, "bin", "g0run"): `#!/bin/sh
echo "g0run $*" >>` + calls + `
while [ "$1" != -out ] && [ "$1" != -cut ] && [ "$1" != -dir ]; do sub=${sub:-$1}; shift; done
case "$sub $1" in
"lab-pair -out") cp -r ` + fake + `/call "$2" && [ ! -e ` + fake + `/fail-pair ] ;;
"reuse -dir") cat ` + fake + `/reuse && [ ! -e ` + fake + `/fail-reuse ] ;;
"faults -cut") echo '{"steps": []}' ;;
"faults -out") touch ` + fake + `/cut && cp -r ` + fake + `/drops "$2" && [ ! -e ` + fake + `/fail-cut ] ;;
esac
`,
	})
	return env, calls
}

// q02lab.sh cuts ua-b off once relay-1 has the call's media, deletes
// relay-1 once it got the call's delete, and reads the node's log after
// the drops ended.
func TestQ02Lab(t *testing.T) {
	t.Parallel()
	env, calls := cutLab(t, t.TempDir(), "1030\n1040\n1330\n")
	out := t.TempDir()
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "q02lab.sh"), out)
	cmd.Env = append(os.Environ(), env...)
	b, err := cmd.CombinedOutput()
	c, _ := os.ReadFile(calls)
	want := []string{"create -f -", "g0run faults -cut ua-b -off 320s -media", "g0run faults -plan", "delete -n voip-ns1 pod/relay-1", "wait -n voip-ns1 --for=delete pod/relay-1",
		"logs -n dra-voip-system pod/node-a", "get blockquarantines"}
	if err != nil || !labfake.InOrder(string(c), want) || !strings.Contains(string(c), "-duration 30s -hold 290s") {
		t.Errorf("q02lab.sh: %v\n%s\ncalls:\n%s\nwant %q in order and the pair", err, b, c, want)
	}
	if obs, err := Q02(out); err != nil || len(obs) != 1 || obs[0].Result != "holds" {
		t.Errorf("Q02() of q02lab.sh's run = %+v, %v; want it to hold", obs, err)
	}
}

// failSteps runs driver in run directory variant once for each of steps,
// which fails, with what files has in fake. The driver must fail, and
// judge still fail the block, which was Available after Quarantined.
func failSteps(t *testing.T, driver, variant string, files map[string]string, judge func(string) ([]g1.Observation, error), steps ...string) {
	for _, step := range steps {
		t.Run(step, func(t *testing.T) {
			fake, out := t.TempDir(), filepath.Join(t.TempDir(), variant)
			env, _ := cutLab(t, fake, "1025\n1030\n1040\n1330\n")
			in := map[string]string{filepath.Join(fake, "node.log"): blockLog(1020, "Cleaning", "Cleaning", "Cleaning", "Quarantined", "Available"),
				filepath.Join(fake, "fail-"+step): "", filepath.Join(out, "driver.log"): ""}
			for name, content := range files {
				in[filepath.Join(fake, name)] = content
			}
			labfake.WriteFiles(t, in)
			cmd := exec.Command("./"+driver, out)
			cmd.Env = append(os.Environ(), env...)
			b, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(b), "done") {
				t.Errorf("%s: %v, want it to go on and fail\n%s", driver, err, b)
			}
			obs, err := judge(out)
			if err != nil || len(obs) == 0 || obs[len(obs)-1].Result != "fail" {
				t.Errorf("the judge = %+v, %v; want a failed block end", obs, err)
			}
		})
	}
}

func TestQ02LabFailed(t *testing.T) {
	t.Parallel()
	failSteps(t, "q02lab.sh", "one-sided", nil, Q02, "wait", "pair", "cut")
}

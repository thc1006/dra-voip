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
	"path/filepath"
	"strings"
	"testing"
	"time"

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

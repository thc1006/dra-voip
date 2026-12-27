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
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// blockLog is dra-voip-node's log of block b1 moving through states, 10 s
// apart from second from on.
func blockLog(from int64, states ...string) string {
	var b strings.Builder
	last := "Assigned"
	for i, to := range states {
		fmt.Fprintf(&b, `dravoip-event {"seq":%d,"process":"p","realtime":%d,"kind":"block-state","data":{"block":"b1","from":%q,"to":%q}}`+"\n",
			i+1, (from+int64(i)*10)*1e9, last, to)
		last = to
	}
	return b.String()
}

// blockQuarantine is the list with block b1's BlockQuarantine for reason.
func blockQuarantine(reason string) string {
	return fmt.Sprintf(`{"items": [{"spec": {"block": "b1", "reason": %q}}]}`, reason)
}

// writeCaptures writes the captures of a call under run directory call: from
// second 1000 to last ua-b sends RTP and, without rtpOnly, RTCP, and
// Kamailio's BYE to it is lost at 1029. more are further packets at ua-b.
func writeCaptures(t *testing.T, call string, last int64, rtpOnly bool, more ...capture.UDP) {
	t.Helper()
	var udps []capture.UDP
	for s := int64(1000); s <= last; s++ {
		udps = append(udps, udpAt(s, "10.77.0.22:4000", "10.77.0.11:20000", "x"))
		if !rtpOnly {
			udps = append(udps, udpAt(s, "10.77.0.22:4001", "10.77.0.11:20001", "x"))
		}
	}
	writeTap(t, call, "lm-cp", cleanStop, udpAt(1029, kamSIP, uaSIP, bye))
	writeTap(t, call, "lm-ua-2", cleanStop, append(udps, more...)...)
}

func TestBlockEnd(t *testing.T) {
	const marked = "deleted\t1030\ngone\t1040\nread\t1330\n"
	quarantined, deadline := blockLog(1020, "Cleaning", "Cleaning", "Quarantined"), blockQuarantine("CleaningDeadline")
	for _, tc := range []struct {
		name, log, marks, quarantines string
		more                          []capture.UDP
		want                          runjson.JudgmentResult
	}{
		{"quarantined", quarantined, marked, deadline, nil, "holds"},
		{"available", blockLog(1020, "Cleaning", "Cooling", "Available"), marked, `{"items": []}`, nil, "fail"},
		{"available, and the BYE answered", blockLog(1020, "Cleaning", "Cooling", "Available"), marked, `{"items": []}`,
			[]capture.UDP{udpAt(1029, kamSIP, uaSIP, bye), udpAt(1029, uaSIP, kamSIP, byeOK)}, "void"},
		{"available, and no captures", blockLog(1020, "Cleaning", "Cooling", "Available"), marked, `{"items": []}`, nil, "void"},
		{"quarantined, then available, and no captures", blockLog(1020, "Cleaning", "Quarantined", "Available"), "", "", nil, "fail"},
		{"quarantined, then cooled, then available, and no captures", blockLog(1020, "Cleaning", "Quarantined", "Cooling", "Available"), marked, deadline, nil, "fail"},
		{"available from a Quarantined that the log lost, and no captures", strings.Replace(blockLog(1020, "Cleaning", "Quarantined", "Available"), `"to":"Quarantined"}}`, "", 1), "", "", nil, "fail"},
		{"quarantined before the delete", blockLog(1010, "Quarantined"), marked, deadline, nil, "void"},
		{"available, and no BlockQuarantines read", blockLog(1020, "Cleaning", "Available", "Quarantined"), marked, "", nil, "fail"},
		{"no BlockQuarantines read", quarantined, marked, "", nil, "void"},
		{"available, then quarantined", blockLog(1020, "Cleaning", "Available", "Quarantined"), marked, deadline, nil, "fail"},
		{"available before the delete", blockLog(1000, "Available", "Assigned", "Cleaning", "Cleaning", "Quarantined"), marked, deadline, nil, "holds"},
		{"available while relay-1 has it", blockLog(980, "Assigned", "Cleaning", "Cooling", "Available"), marked, `{"items": []}`, nil, "fail"},
		{"available, and the line after it is lost", blockLog(980, "Available") + "dravoip-event {\n" + quarantined, marked, deadline, nil, "void"},
		{"available, and the line that gave it to relay-1 is lost", blockLog(980, "Available") + "dravoip-event {\n" + blockLog(1035, "Cleaning", "Quarantined"), marked, deadline, nil, "void"},
		{"no end", blockLog(1020, "Cleaning"), marked, deadline, nil, "void"},
		{"an event lost", strings.Replace(quarantined, `"seq":2`, `"seq":3`, 1), marked, deadline, nil, "void"},
		{"available, then the log is cut", strings.TrimSuffix(blockLog(1020, "Cleaning", "Available", "Quarantined"), "\"}}\n"), marked, deadline, nil, "fail"},
		{"available, and a bad line after each event", strings.ReplaceAll(blockLog(1020, "Cleaning", "Available", "Quarantined"), "\n", "\ndravoip-event {\n"), marked, deadline, nil, "fail"},
		{"quarantined, and a bad line", quarantined + "dravoip-event {\n", marked, deadline, nil, "void"},
		{"quarantined, then the log is cut", quarantined + "dravoip-event {", marked, deadline, nil, "void"},
		{"quarantined, and kubelet's error", quarantined + `failed to read log file "/var/log/pods/x/0.log": input/output error` + "\n", marked, deadline, nil, "void"},
		{"available, and the driver did not delete", blockLog(1020, "Cleaning", "Available"), "", deadline, nil, "void"},
		{"the node restarted", blockLog(1035, "Cleaning", "Quarantined"), marked, deadline, nil, "void"},
		{"no log", "", marked, deadline, nil, "void"},
		{"another reason", quarantined, marked, blockQuarantine("ForcedStop"), nil, "void"},
		{"no BlockQuarantine", quarantined, marked, `{"items": []}`, nil, "void"},
		{"the driver stopped", quarantined, "deleted\t1030\n", deadline, nil, "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "marks.tsv"): tc.marks, filepath.Join(dir, "block"): "b1\n",
				filepath.Join(dir, "node-worker-a.log"): tc.log, filepath.Join(dir, "blockquarantines.json"): tc.quarantines})
			if !strings.HasSuffix(tc.name, "no captures") {
				writeCaptures(t, filepath.Join(dir, "call"), 1010, false, tc.more...)
			}
			at, err := marks(filepath.Join(dir, "marks.tsv"))
			if err != nil {
				t.Fatal(err)
			}
			fails, voids, end, err := blockEnd(dir, at, "CleaningDeadline")
			if got := g1.NewObservation("end", fails, voids).Result; err != nil || got != tc.want || tc.want == "holds" && !end.Equal(time.Unix(1040, 0)) {
				t.Errorf("blockEnd() = %q, %q, %s, %v; want %s", fails, voids, end, err, tc.want)
			}
		})
	}
}

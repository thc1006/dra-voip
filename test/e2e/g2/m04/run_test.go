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

package m04

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

func TestAddPlan(t *testing.T) {
	var eos v1alpha1.EndpointOwnershipList
	if err := g2.ReadJSON("testdata/pass/before", "endpointownerships.json", &eos); err != nil {
		t.Fatal(err)
	}
	p, err := AddPlan(eos.Items, "demo.10.89.0.3")
	if err != nil {
		t.Fatal(err)
	}
	if r := p.Records; p.Kind != "Plan" || len(r) != 1 || r[0].NodeName != "w1" || len(r[0].Blocks) != 2 || r[0].Blocks[0].Name != "b1" ||
		r[0].Blocks[1].MediaFirst != 1356 || r[0].Blocks[1].KamailioSetID != 5004 {
		t.Errorf("AddPlan() = %+v; want record demo.10.89.0.3 of w1 with b1 and a block from port 1356 in set 5004", p)
	}
	if _, err := AddPlan(eos.Items, "demo.10.89.0.4"); err == nil || !strings.Contains(err.Error(), "no owned EndpointOwnership demo.10.89.0.4") {
		t.Errorf("AddPlan of a record without owners: %v", err)
	}
}

func TestJudgeSetup(t *testing.T) {
	result, reasons := Judge(passing(t))
	if result != Invalid || len(reasons) != 1 || !strings.HasPrefix(reasons[0], "setup: ") || !strings.Contains(reasons[0], "after/endpointownerships.json") {
		t.Errorf("Judge of a run without the files after the addition = %s, %q; want INVALID for the setup", result, reasons)
	}
}

// records rewrites DIR/endpointownerships.json in dir with change of the
// record of block 1 of testdata/run.
func records(t *testing.T, dir, when string, change func(*v1alpha1.EndpointOwnership)) {
	t.Helper()
	var eos v1alpha1.EndpointOwnershipList
	if err := g2.ReadJSON(filepath.Join(dir, when), "endpointownerships.json", &eos); err != nil {
		t.Fatal(err)
	}
	for i := range eos.Items {
		if eos.Items[i].Spec.Blocks[0].Name == "ep-902432758676033840c9ab3f" {
			change(&eos.Items[i])
		}
	}
	b, err := json.Marshal(eos)
	if err != nil || os.WriteFile(filepath.Join(dir, when, "endpointownerships.json"), b, 0o644) != nil {
		t.Fatal(err)
	}
}

func TestJudge(t *testing.T) {
	// edit rewrites file name of dir with change.
	edit := func(t *testing.T, dir, name string, change func(string) string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(change(string(b))), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, dir string)
		result Result
		reason string // what the first reason starts with
		more   bool   // more reasons follow the first
	}{
		{name: "passes", change: func(*testing.T, string) {}, result: Pass},
		{name: "A ends before the addition", change: func(t *testing.T, dir string) {
			edit(t, dir, "add-time.txt", func(string) string { return "1797795200000000000\n" })
		}, result: Invalid, reason: "m04-precondition: "},
		{name: "no answer to the addition's request", change: func(t *testing.T, dir string) {
			edit(t, dir, "eo-watch.jsonl", func(s string) string {
				return strings.ReplaceAll(s, `"nonce":"cc9c98d3c7a63d877967e28d8f882fa9","readTime"`, `"nonce":"x","readTime"`)
			})
		}, result: Fail, reason: "m04-witness: "},
		{name: "block 1 quarantined", change: func(t *testing.T, dir string) {
			edit(t, dir, "blockquarantines.json", func(string) string {
				return `{"items": [{"metadata": {"name": "q1"}, "spec": {"block": "ep-902432758676033840c9ab3f"}}]}`
			})
		}, result: Fail, reason: "m04-not-held: "},
		{name: "no new device", change: func(t *testing.T, dir string) {
			b, err := os.ReadFile(filepath.Join(dir, "before", "resourceslices.json"))
			if err != nil || os.WriteFile(filepath.Join(dir, "after", "resourceslices.json"), b, 0o644) != nil {
				t.Fatal(err)
			}
		}, result: Fail, reason: "m04-available: "},
		{name: "N1 in no journal", change: func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "ng-relay-3.journal")); err != nil {
				t.Fatal(err)
			}
			offers(t, filepath.Join(dir, "ng-relay-3.journal"))
		}, result: Fail, reason: "m04-new-call: "},
		{name: "endpoint.json changed in the step", change: func(t *testing.T, dir string) {
			edit(t, dir, "samples.jsonl", func(s string) string {
				i := strings.Index(s, `{"at":1797794964.`)
				return s[:i] + strings.Replace(s[i:], `"endpointSHA":"`, `"endpointSHA":"0`, 1)
			})
		}, result: Fail, reason: "m04-kept: "},
		{name: "two blocks added", change: func(t *testing.T, dir string) {
			records(t, dir, "after", func(eo *v1alpha1.EndpointOwnership) {
				extra := eo.Spec.Blocks[len(eo.Spec.Blocks)-1]
				extra.Name = "ep-000000000000000000000000"
				eo.Spec.Blocks = append(eo.Spec.Blocks, extra)
			})
		}, result: Fail, reason: "m04-witness: ", more: true},
		{name: "held back on block 1", change: func(t *testing.T, dir string) {
			r, err := Read(dir)
			if err != nil {
				t.Fatal(err)
			}
			edit(t, dir, "summary/node-dravoip-g1-g2-m04-worker.log", func(s string) string {
				return s + r.Add.Add(time.Second).Format("2006/01/02 15:04:05") +
					` WARN periodic round failed err="the witness shows dialogs on block ep-902432758676033840c9ab3f"` + "\n"
			})
		}, result: Fail, reason: "m04-not-held: "},
		{name: "A not heard", change: func(t *testing.T, dir string) {
			// ua-a records its own tone.
			record(t, filepath.Join(dir, "call-a"), g0a.Call{Caller: CallA.Caller, Callee: CallA.Caller, Duration: CallA.Duration})
		}, result: Invalid, reason: "m04-precondition: "},
		{name: "A outside block 1", change: func(t *testing.T, dir string) {
			records(t, dir, "before", func(eo *v1alpha1.EndpointOwnership) {
				eo.Spec.Blocks[0].MediaFirst, eo.Spec.Blocks[0].MediaLast = 1024, 1027
			})
		}, result: Invalid, reason: "m04-precondition: "},
		{name: "A re-INVITEd to 10.89.0.99:9999", change: func(t *testing.T, dir string) {
			sdp := "v=0\r\no=- 1 2 IN IP4 10.89.0.99\r\ns=-\r\nc=IN IP4 10.89.0.99\r\nt=0 0\r\nm=audio 9999 RTP/AVP 0\r\n"
			edit(t, dir, "call-a/ua-a/out/pjsua.log", func(s string) string {
				return s + fmt.Sprintf("19:30:00.000 %22s  TX 400 bytes msg:\nINVITE sip:ua-b@10.89.0.222 SIP/2.0\r\nCall-ID: %s\r\nCSeq: 99 INVITE\r\n"+
					"From: <sip:ua-a@10.89.0.221>;tag=f\r\nTo: <sip:ua-b@10.89.0.222>;tag=t\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s\n--end msg--\n",
					"pjsua_core.c", runA, len(sdp), sdp)
			})
		}, result: Fail, reason: "m04-kept: "},
		{name: "no Available event", change: func(t *testing.T, dir string) {
			edit(t, dir, "summary/node-dravoip-g1-g2-m04-worker-events.jsonl", func(s string) string {
				var keep []string
				for _, l := range strings.SplitAfter(s, "\n") {
					if !strings.Contains(l, `"to":"Available"`) || !strings.Contains(l, runBlock2) {
						keep = append(keep, l)
					}
				}
				return strings.Join(keep, "")
			})
		}, result: Fail, reason: "m04-available: "},
		{name: "counts stop in the step", change: func(t *testing.T, dir string) {
			edit(t, dir, "counts.txt", func(s string) string { return s[:strings.Index(s, "179779496")] })
		}, result: Fail, reason: "m04-media: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fullRun(t)
			tc.change(t, dir)
			result, reasons := Judge(dir)
			if result != tc.result || tc.reason == "" && len(reasons) > 0 || tc.reason != "" && (len(reasons) > 1 != tc.more || !strings.HasPrefix(reasons[0], tc.reason)) {
				t.Errorf("Judge() = %s, %q; want %s with a first reason starting %q, more %v", result, reasons, tc.result, tc.reason, tc.more)
			}
		})
	}
}

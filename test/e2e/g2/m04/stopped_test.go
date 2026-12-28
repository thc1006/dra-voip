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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJudgeStopped(t *testing.T) {
	const (
		nodes = `{"items": [{"metadata": {"name": "worker-a"}, "status": {"conditions": [{"type": "DiskPressure", "status": "False"},
			{"type": "Ready", "status": "True", "lastTransitionTime": "2026-12-25T09:59:59Z"}]}}]}`
		relays  = `{"items": [{"metadata": {"name": "relay-3", "creationTimestamp": "2026-12-25T09:59:59Z"}, "status": {}}]}`
		ready   = `{"items": [{"metadata": {"name": "relay-1", "creationTimestamp": "2026-12-25T10:00:00Z"}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}}]}`
		creates = `{"items": [{"metadata": {"name": "relay-3", "creationTimestamp": "2026-12-25T10:00:00Z"}, "status": {"conditions": [{"type": "Ready", "status": "False"}],
			"containerStatuses": [{"name": "relay", "state": {"waiting": {"reason": "CreateContainerError"}}}]}}]}`
		unscheduled = `{"items": [{"metadata": {"name": "relay-3", "creationTimestamp": "2026-12-25T10:00:00Z"},
			"status": {"conditions": [{"type": "PodScheduled", "status": "False", "message": "cannot allocate all claims"}]}}]}`
		relay3 = `{"at": "2026-12-25T10:05:01Z", "why": "relay-3 did not come up", "relay": "relay-3"}`
	)
	for _, tc := range []struct {
		name   string
		files  map[string]string // over a healthy Node, relay-3 without a Pod
		result Result
		reason string
	}{
		{"relay-3's container does not start", map[string]string{"stopped.json": relay3, "pods.json": creates}, Fail,
			"m04-stopped: relay-3 did not come up: its Pod is not Ready 5m1s after its creation; relay: CreateContainerError"},
		{"relay-3 not scheduled", map[string]string{"stopped.json": relay3, "pods.json": unscheduled}, Fail,
			"m04-stopped: relay-3 did not come up: its Pod is not Ready 5m1s after its creation; cannot allocate all claims"},
		{"kubectl failed 10 s after the Pod's creation", map[string]string{"stopped.json": strings.Replace(relay3, "10:05:01", "10:00:10", 1), "pods.json": creates}, Invalid,
			"m04-stopped: relay-3 did not come up"},
		{"relay-3's image missing", map[string]string{"stopped.json": relay3, "pods.json": strings.Replace(creates, "CreateContainerError", "ErrImagePull", 1)}, Invalid,
			"m04-stopped: relay-3 did not come up: its Pod is not Ready 5m1s after its creation; relay: ErrImagePull"},
		{"relay-3 without a Pod", map[string]string{"stopped.json": relay3}, Fail, "m04-stopped: relay-3 did not come up: it has no Pod 5m2s after its creation"},
		{"kubectl failed 10 s after relay-3's creation", map[string]string{"stopped.json": strings.Replace(relay3, "10:05:01", "10:00:09", 1)}, Invalid, "m04-stopped: relay-3 did not come up"},
		{"relay-3 not created", map[string]string{"stopped.json": relay3, "relays.json": `{"items": []}`}, Invalid, "m04-stopped: relay-3 did not come up"},
		{"relay-3's Pod aborted", map[string]string{"stopped.json": relay3, "relays.json": strings.Replace(relays, `"status": {}`, `"status": {"abortedPodUIDs": ["u1"]}`, 1)}, Fail,
			"m04-stopped: relay-3 did not come up: voip-controller aborted 1 of its Pods"},
		{"relay-3's Pod aborted and the Pods not read", map[string]string{"stopped.json": relay3, "relays.json": strings.Replace(relays, `"status": {}`, `"status": {"abortedPodUIDs": ["u1"]}`, 1), "pods.json": ""}, Fail,
			"m04-stopped: relay-3 did not come up: voip-controller aborted 1 of its Pods"},
		{"another stop and the Relays not read", map[string]string{"stopped.json": `{"at": "2026-12-25T10:05:01Z", "why": "stopped after: relay-3"}`, "relays.json": ""}, Invalid,
			"m04-stopped: stopped after: relay-3: void"},
		{"the Relays not read", map[string]string{"stopped.json": relay3, "relays.json": ""}, Invalid, "m04-stopped: relay-3 did not come up: relays.json: "},
		{"a Node not Ready", map[string]string{"stopped.json": relay3, "pods.json": creates, "nodes.json": strings.Replace(nodes, "True", "Unknown", 1)}, Invalid,
			"m04-stopped: relay-3 did not come up: node worker-a was not Ready all the time from 09:59:59"},
		{"a Node not Ready for a while", map[string]string{"stopped.json": relay3, "pods.json": creates, "nodes.json": strings.Replace(nodes, "09:59:59", "10:02:00", 1)}, Invalid,
			"m04-stopped: relay-3 did not come up: node worker-a was not Ready all the time from 09:59:59"},
		{"a Node under pressure", map[string]string{"stopped.json": relay3, "pods.json": creates, "nodes.json": strings.Replace(nodes, "False", "True", 1)}, Invalid,
			"m04-stopped: relay-3 did not come up: node worker-a has DiskPressure"},
		{"the Pods not read", map[string]string{"stopped.json": relay3, "pods.json": ""}, Invalid, "m04-stopped: relay-3 did not come up: pods.json: "},
		{"another stop while relay-3's container starts", map[string]string{"stopped.json": `{"at": "2026-12-25T10:05:01Z", "why": "stopped after: relay-3"}`, "pods.json": creates}, Invalid,
			"m04-stopped: stopped after: relay-3"},
		{"no Node read", map[string]string{"stopped.json": relay3, "pods.json": creates, "nodes.json": `{"items": []}`}, Invalid,
			"m04-stopped: relay-3 did not come up: nodes.json has no Node"},
		{"stopped.json cut short", map[string]string{"stopped.json": "{"}, Invalid, "m04-stopped: stopped.json: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, map[string]string{"nodes.json": nodes, "relays.json": relays, "pods.json": ready})
			write(t, dir, tc.files)
			result, reasons := Judge(dir)
			if result != tc.result || len(reasons) != 1 || !strings.HasPrefix(reasons[0], tc.reason) {
				t.Errorf("Judge() = %s, %q; want %s with one reason starting %q", result, reasons, tc.result, tc.reason)
			}
		})
	}
}

// A run that stopped after the addition also fails on what its other files
// show, but not on call A's end, which the driver made.
func TestJudgeStoppedAfterAdd(t *testing.T) {
	const events = nodeA + "-events.jsonl"
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, dir string)
		lacks  []string // files that the driver had not written, or lost
		result Result
		reason string // what the first reason starts with
	}{
		{"kubectl failed at relay-3", nil, nil, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"kubectl failed at relay-3, A's endpoint.json changed", rewritten, nil, Fail, "m04-kept: "},
		{"the same without the node's events", rewritten, []string{events}, Fail, "m04-kept: "},
		{"add-block failed", nil, []string{"after", events}, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"add-block failed, A's endpoint.json changed", rewritten, []string{"after"}, Fail, "m04-kept: "},
		{"stopped 1 s after block 2 became Available", func(t *testing.T, dir string) {
			r, err := Read(dir)
			if err != nil {
				t.Fatal(err)
			}
			av, _ := r.Available(runBlock2)
			rewritten(t, dir)
			edit(t, dir, "samples.jsonl", func(s string) string {
				return s[:strings.Index(s, fmt.Sprintf(`{"at":%d.`, av.Unix()+1))]
			})
		}, nil, Fail, "m04-kept: "},
		{"held back, add-block failed", heldBack, []string{"after"}, Fail, "m04-not-held: "},
		{"the same without the samples", heldBack, []string{"after", "samples.jsonl"}, Fail, "m04-not-held: "},
		{"block 1 quarantined", func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"blockquarantines.json": `{"items": [{"metadata": {"name": "q1"}, "spec": {"block": "ep-902432758676033840c9ab3f"}}]}`})
		}, []string{"after"}, Fail, "m04-not-held: "},
		{"relay-1 not Registrable before the addition", func(t *testing.T, dir string) {
			rewritten(t, dir)
			edit(t, dir, "before/relayepoch-1.json", func(s string) string { return strings.Replace(s, `"Registrable"`, `"Draining"`, 1) })
		}, nil, Invalid, "m04-precondition: "},
	} {
		dir := fullRun(t)
		if tc.change != nil {
			tc.change(t, dir)
		}
		for _, name := range append(tc.lacks, "ng-relay-1.journal", "ng-relay-3.journal", "relayepoch-3.json", "call-n1", "call-a/ua-b") {
			if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
		write(t, dir, map[string]string{"stopped.json": `{"at": "2026-12-20T19:30:00Z", "why": "relay-3 did not come up", "relay": "relay-3"}`})
		if result, reasons := Judge(dir); result != tc.result || !strings.HasPrefix(reasons[0], tc.reason) {
			t.Errorf("%s: Judge() = %s, %q; want %s with a first reason starting %q", tc.name, result, reasons, tc.result, tc.reason)
		}
	}
	dir := fullRun(t)
	rewritten(t, dir)
	write(t, dir, map[string]string{"stopped.json": "{"})
	if result, reasons := Judge(dir); result != Fail || !strings.HasPrefix(reasons[0], "m04-kept: ") {
		t.Errorf("a stopped.json cut short, A's endpoint.json changed: %s, %q; want FAIL for m04-kept", result, reasons)
	}
}

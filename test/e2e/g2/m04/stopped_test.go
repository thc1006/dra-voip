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

	"github.com/thc1006/dra-voip/test/media/g0a"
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
		// relay-3's Pod became Ready, and the driver waited for its set.
		up = `{"items": [{"metadata": {"name": "relay-3", "creationTimestamp": "2026-12-25T10:00:00Z"},
			"status": {"conditions": [{"type": "Ready", "status": "True", "lastTransitionTime": "2026-12-25T10:00:30Z"}]}}]}`
		late = `{"at": "2026-12-25T10:10:40Z", "why": "relay-3 did not come up", "relay": "relay-3", "claim": "c3"}`
	)
	sets := func(claim string, candidate bool, applied int, readBack string) string {
		return fmt.Sprintf(`{"items": [{"spec": {"claimUID": %q, "candidate": %t, "revision": 4}, "status": {"revision": %d, "readBack": %q}}]}`, claim, candidate, applied, readBack)
	}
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
		{"relay-3 no candidate", map[string]string{"stopped.json": late, "pods.json": up, "setauthorities.json": sets("c3", false, 4, "Matched")}, Fail,
			`m04-stopped: relay-3 did not come up: its SetAuthority has candidate false, revision 4 of 4 applied and readBack "Matched"`},
		{"relay-3 no candidate and the RelayEpochs not read", map[string]string{"stopped.json": late, "pods.json": up, "setauthorities.json": sets("c3", false, 4, "Matched"), "relayepochs.json": ""}, Fail,
			`m04-stopped: relay-3 did not come up: its SetAuthority has candidate false, `},
		{"relay-3 without a SetAuthority and the RelayEpochs not read", map[string]string{"stopped.json": late, "pods.json": up, "setauthorities.json": `{"items": []}`, "relayepochs.json": ""}, Invalid,
			"m04-stopped: relay-3 did not come up: relayepochs.json: "},
		{"relay-3's candidate set not applied", map[string]string{"stopped.json": late, "pods.json": up, "setauthorities.json": sets("c3", true, 3, "Matched")}, Fail,
			`m04-stopped: relay-3 did not come up: its SetAuthority has candidate true, revision 3 of 4 applied and readBack "Matched"`},
		{"relay-3's candidate set not matched", map[string]string{"stopped.json": late, "pods.json": up, "setauthorities.json": sets("c3", true, 4, "Unknown")}, Fail,
			`m04-stopped: relay-3 did not come up: its SetAuthority has candidate true, revision 4 of 4 applied and readBack "Unknown"`},
		{"relay-3 without a SetAuthority", map[string]string{"stopped.json": late, "pods.json": up, "setauthorities.json": sets("c1", true, 4, "Matched")}, Fail,
			"m04-stopped: relay-3 did not come up: it has a RelayEpoch, but no SetAuthority has its claim"},
		{"relay-3 without a SetAuthority or RelayEpoch", map[string]string{"stopped.json": late, "pods.json": up, "setauthorities.json": `{"items": []}`, "relayepochs.json": `{"items": [{"spec": {"claimUID": "c1"}}]}`}, Invalid,
			"m04-stopped: relay-3 did not come up: no RelayEpoch and no SetAuthority has its claim"},
		{"relay-3's claim not read", map[string]string{"stopped.json": strings.Replace(late, `"c3"`, `""`, 1), "pods.json": up, "setauthorities.json": sets("c3", false, 4, "Matched")}, Invalid,
			"m04-stopped: relay-3 did not come up: stopped.json lacks its claim"},
		{"relay-3 a candidate after the wait", map[string]string{"stopped.json": late, "pods.json": up, "setauthorities.json": sets("c3", true, 4, "Matched")}, Invalid,
			"m04-stopped: relay-3 did not come up: its set became a candidate after the wait"},
		{"relay-3 not Ready in between", map[string]string{"stopped.json": late, "pods.json": strings.Replace(up, "10:00:30", "10:05:00", 1), "setauthorities.json": sets("c3", false, 4, "Matched")}, Invalid,
			"m04-stopped: relay-3 did not come up: its Pod was Ready for 5m40s only"},
		{"the SetAuthorities not read", map[string]string{"stopped.json": late, "pods.json": up, "setauthorities.json": ""}, Invalid,
			"m04-stopped: relay-3 did not come up: setauthorities.json: "},
		{"no Node read", map[string]string{"stopped.json": relay3, "pods.json": creates, "nodes.json": `{"items": []}`}, Invalid,
			"m04-stopped: relay-3 did not come up: nodes.json has no Node"},
		{"stopped.json cut short", map[string]string{"stopped.json": "{"}, Invalid, "m04-stopped: stopped.json: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "before"), 0o755); err != nil {
				t.Fatal(err)
			}
			write(t, dir, map[string]string{"nodes.json": nodes, "relays.json": relays, "pods.json": ready, "relayepochs.json": `{"items": [{"spec": {"claimUID": "c3"}}]}`})
			write(t, dir, tc.files)
			result, reasons := Judge(dir)
			if result != tc.result || len(reasons) != 1 || !strings.HasPrefix(reasons[0], tc.reason) {
				t.Errorf("Judge() = %s, %q; want %s with one reason starting %q", result, reasons, tc.result, tc.reason)
			}
		})
	}
}

// crashedLater ends ua-b 100 s into call A: its log stops, and ua-a hears
// nothing from then on.
func crashedLater(t *testing.T, dir string) {
	edit(t, dir, "call-a/ua-b/out/pjsua.log", func(s string) string {
		before, _, _ := strings.Cut(s, "\n19:31:")
		return before + "\n"
	})
	recorded(t, dir, "call-a", CallA.Caller, func(s []int16) []int16 {
		clear(s[100*8000:])
		return s
	})
}

// A run that stopped after the addition also fails on what its other files
// show, of a call A that the driver ended only up to the last sample.
func TestJudgeStoppedAfterAdd(t *testing.T) {
	const events = nodeA + "-events.jsonl"
	ended := func(change func(*testing.T, string)) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			change(t, dir)
			write(t, dir, map[string]string{"call-a.exit": "0\n"})
		}
	}
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, dir string)
		lacks  []string // files that the driver had not written, or lost
		result Result
		reason string // what the first reason starts with
	}{
		{"kubectl failed at relay-3", nil, []string{"call-a/ua-b"}, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"the same after A ended", ended(func(*testing.T, string) {}), nil, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"A re-INVITEd, after A ended", ended(reinvited), nil, Fail, "m04-sdp: "},
		{"A re-INVITEd, A ended by the driver", reinvited, nil, Fail, "m04-sdp: "},
		{"an echo, A ended by the driver", leaked("call-a", CallA.Callee, g0a.ToneAmplitude/8), nil, Fail, "m04-carried: ua-b hears itself"},
		{"A dropped before the stop", func(t *testing.T, dir string) {
			hungUpAfterRead(t, dir)
			dropped(t, dir)
		}, nil, Fail, "m04-dropped: "},
		{"the same without the samples", func(t *testing.T, dir string) {
			hungUpAfterRead(t, dir)
			dropped(t, dir)
		}, []string{"samples.jsonl"}, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"A dropped at the stop", func(t *testing.T, dir string) {
			hungUpAfterRead(t, dir)
			dropped(t, dir)
			edit(t, dir, "samples.jsonl", func(s string) string { return s[:strings.Index(s, `{"at":1797794975.`)] })
		}, nil, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"no dialog counted after A hung up, without call-a.exit", func(t *testing.T, dir string) {
			hungUp(t, dir)
			noDialog(t, dir)
		}, nil, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"counts stop, after A ended", ended(countsStop), nil, Fail, "m04-media: "},
		{"counts stop, A ended by the driver", countsStop, nil, Fail, "m04-media: 0 packets a second"},
		{"counts stop, add-block failed", countsStop, []string{"after", events}, Fail, "m04-media: 0 packets a second"},
		{"counts stop after A hung up early", func(t *testing.T, dir string) {
			hungUp(t, dir)
			countsStopAt(t, dir, "1797794966")
		}, nil, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"A hears a gap, A ended by the driver", silent, nil, Fail, "m04-media: ua-b does not hear ua-a throughout: "},
		{"A hears a gap after the last sample", func(t *testing.T, dir string) {
			silent(t, dir)
			edit(t, dir, "samples.jsonl", func(s string) string { return s[:strings.Index(s, `{"at":1797794971.`)] })
		}, nil, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"no dialog counted, A ended by the driver", noDialog, []string{"call-a/ua-b"}, Fail, "m04-witness: "},
		{"no dialog counted, without ua-a's log", noDialog, []string{"call-a/ua-a/out/pjsua.log"}, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"counts stop, without ua-a's log", countsStop, []string{"call-a/ua-a/out/pjsua.log"}, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"counts stop, without ua-b's log", countsStop, []string{"call-a/ua-b/out/pjsua.log"}, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"ua-b's log lacks its playback start", func(t *testing.T, dir string) {
			edit(t, dir, "call-a/ua-b/out/pjsua.log", func(s string) string { return strings.Replace(s, "playback start", "playb", 1) })
		}, nil, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"counts stop once ua-b crashed", func(t *testing.T, dir string) {
			crashed(t, dir)
			edit(t, dir, "call-a/ua-b/out/pjsua.log", func(s string) string {
				before, _, _ := strings.Cut(s, "\n19:29:33.")
				return before + "\n19:29:27.500     strm0x7ffbf4022ba8  Frame lost, recovered!\n"
			})
			countsStopAt(t, dir, "1797794968")
		}, nil, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"A hears a gap before ua-b crashed", func(t *testing.T, dir string) {
			silent(t, dir)
			crashedLater(t, dir)
		}, nil, Fail, "m04-media: ua-b does not hear ua-a throughout: "},
		{"ua-a hears nothing once ua-b crashed", crashedLater, nil, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"no dialog counted, after A hung up early", ended(func(t *testing.T, dir string) {
			hungUp(t, dir)
			noDialog(t, dir)
		}), nil, Invalid, "m04-stopped: relay-3 did not come up: "},
		{"A outside block 1, after A ended", ended(func(t *testing.T, dir string) { records(t, dir, "before", outside) }), nil, Invalid,
			"m04-stopped: relay-3 did not come up: "},
		{"A outside block 1 hears a gap, A ended by the driver", func(t *testing.T, dir string) {
			records(t, dir, "before", outside)
			silent(t, dir)
		}, nil, Invalid, "m04-stopped: relay-3 did not come up: "},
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
			write(t, dir, map[string]string{"blockquarantines.json": `{"kind": "List", "items": [{"metadata": {"name": "q1"}, "spec": {"block": "ep-902432758676033840c9ab3f"}}]}`})
		}, []string{"after"}, Fail, "m04-not-held: "},
		{"relay-1 not Registrable before the addition", func(t *testing.T, dir string) {
			rewritten(t, dir)
			edit(t, dir, "before/relayepoch-1.json", func(s string) string { return strings.Replace(s, `"Registrable"`, `"Draining"`, 1) })
		}, nil, Invalid, "m04-precondition: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := fullRun(t)
			if tc.change != nil {
				tc.change(t, dir)
			}
			for _, name := range append(tc.lacks, "ng-relay-1.journal", "ng-relay-3.journal", "relayepoch-3.json", "call-n1") {
				if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			write(t, dir, map[string]string{"stopped.json": `{"at": "2026-12-20T19:30:00Z", "why": "relay-3 did not come up", "relay": "relay-3"}`})
			if result, reasons := Judge(dir); result != tc.result || !strings.HasPrefix(reasons[0], tc.reason) {
				t.Errorf("Judge() = %s, %q; want %s with a first reason starting %q", result, reasons, tc.result, tc.reason)
			}
		})
	}
	dir := fullRun(t)
	rewritten(t, dir)
	write(t, dir, map[string]string{"stopped.json": "{"})
	if result, reasons := Judge(dir); result != Fail || !strings.HasPrefix(reasons[0], "m04-kept: ") {
		t.Errorf("a stopped.json cut short, A's endpoint.json changed: %s, %q; want FAIL for m04-kept", result, reasons)
	}
}

// A block that did not become Available fails the run only when the node's
// whole log and the ResourceSlices after the stop both lack it.
func TestJudgeStoppedAtBlock(t *testing.T) {
	t.Parallel()
	const nodes = `{"items": [{"metadata": {"name": "worker"}, "status": {"conditions": [{"type": "Ready", "status": "True", "lastTransitionTime": "2026-12-20T00:00:00Z"}]}}]}`
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, dir string)
		slices string // which of the run's ResourceSlices are resourceslices.json
		result Result
		reason string
	}{
		{"not Available", noAvailable, "before", Fail, "dra-voip-node has no Available event of it, and the ResourceSlices lack it"},
		{"Available after the wait", func(*testing.T, string) {}, "after", Invalid, "it became Available at "},
		{"in a ResourceSlice, without an event", noAvailable, "after", Invalid, "the ResourceSlices have it"},
		{"no ResourceSlice", func(t *testing.T, dir string) {
			noAvailable(t, dir)
			write(t, dir, map[string]string{"before/resourceslices.json": `{"items": []}`})
		}, "before", Invalid, "the ResourceSlices lack block ep-902432758676033840c9ab3f too"},
		{"the node's log cut", func(t *testing.T, dir string) {
			noAvailable(t, dir)
			edit(t, dir, nodeA+".log", func(s string) string { return s[:len(s)-1] })
		}, "before", Invalid, "without a newline"},
	} {
		dir := fullRun(t)
		tc.change(t, dir)
		b, err := os.ReadFile(filepath.Join(dir, tc.slices, "resourceslices.json"))
		if err != nil || os.RemoveAll(filepath.Join(dir, "after")) != nil {
			t.Fatal(err)
		}
		write(t, dir, map[string]string{"resourceslices.json": string(b), "nodes.json": nodes,
			"stopped.json": fmt.Sprintf(`{"at": "2026-12-20T19:30:00Z", "why": "block 2 did not become Available", "block": %q}`, runBlock2)})
		if result, reasons := Judge(dir); result != tc.result || !strings.HasPrefix(reasons[0], "m04-stopped: ") || !strings.Contains(reasons[0], tc.reason) {
			t.Errorf("%s: Judge() = %s, %q; want %s with %q", tc.name, result, reasons, tc.result, tc.reason)
		}
	}
}

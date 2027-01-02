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

package soak

import (
	"fmt"
	"strings"
	"testing"
)

func drainFiles(_ *testing.T, f files) {
	f["blockquarantines.json"] = `{"kind":"List","items":[]}`
	f["relays/u1.log"] = "time=2026-12-17T12:00:07.000Z level=INFO msg=drained epoch=e-u1 seq=5\n"
	f["relays/u2.log"] = "time=2026-12-17T12:00:47.000Z level=INFO msg=drained epoch=e-u2 seq=1\n"
}

func TestDrains(t *testing.T) {
	for _, tc := range []runCase{
		{name: "a call open at the seal", change: func(f files) { f["relays/u1.journal"] = journalOf(t, "e-u1", "query") }, kind: "soak-drains", result: "fail", want: `sealed its journal with calls ["c1"] open`},
		{name: "drained in the call", change: replace("relays/u1.log", "12:00:07", "12:00:05"),
			kind: "soak-drains", result: "fail", want: "reported its drain complete at 2026-12-17T12:00:05Z, before call c1 ended at 2026-12-17T12:00:06Z"},
		{name: "drained during a call it refused", change: func(f files) {
			f["relays/u1.journal"], f["relays/u2.journal"] = sealed(t, "e-u1", refused), journalOf(t, "e-u2", "delete")
			f["relays/u1.log"] = strings.Replace(f["relays/u1.log"], "12:00:07", "12:00:05", 1)
			f["relays/u2.log"] = strings.Replace(f["relays/u2.log"], "seq=1", "seq=5", 1)
		}},
		{name: "cleaning before the barrier", change: replace("relays/u1.log", "12:00:07.000", "12:00:08.500"),
			kind: "soak-drains", result: "fail", want: "block b1 went to Cleaning at 12:00:08, not after the drain complete"},
		{name: "an unplanned end", change: replace("epochs-watch.json", "PlannedEnd", "UnplannedEnd"), kind: "soak-drains", result: "fail", want: "ended with UnplannedEnd"},
		{name: "an end after a conflict", change: replace("epochs-watch.json", "PlannedEnd", "DrainReportConflict"), kind: "soak-drains", result: "fail", want: "ended with DrainReportConflict"},
		{name: "a relay's log missing", change: remove("relays/u1.log"), kind: "soak-drains", result: "void", want: "u1.log"},
	} {
		t.Run(tc.name, tc.run)
	}
}

// TestDrainsWithoutRecord has the node's log missing, and a phase that went back.
func TestDrainsWithoutRecord(t *testing.T) {
	f := goodRun(t)
	delete(f, "node-logs/w1.last.log")
	f["epochs-watch.json"] = strings.Replace(f["epochs-watch.json"], epochEvent("u1", "Draining", ""), epochEvent("u1", "Serving", ""), 1)
	var got findings
	drains(f.write(t), &got)
	if want := "RelayEpoch re-u1 went from Registrable back to Serving"; !strings.Contains(strings.Join(got.fails, "\n"), want) {
		t.Errorf("fails %q, want %q", got.fails, want)
	}
}

// unproven is the event of u1's RelayEpoch whose evidence has n calls
// without an end.
func unproven(n int) string {
	return strings.Replace(epochEvent("u1", "Ended", "PlannedEnd"), `"status":{`,
		fmt.Sprintf(`"status":{"kamailio":{"evidence":{"nonce":"n","tokenStable":true,"outOfCandidates":true,"unterminated":%d}},`, n), 1)
}

// loseCallee has call 001 lose ua-b, which then leaves nothing.
func loseCallee(f files) {
	f["epochs-watch.json"] += unproven(0) + unproven(1) // the last one counts
	f["calls/001/call.json"] = strings.Replace(f["calls/001/call.json"], `"settled":true`, `"settled":true,"lost":true`, 1)
	delete(f, "calls/001/ua-b/out/pjsua.log")
	delete(f, "calls/001/ua-b/out/rec.wav")
}

func TestEvidenceOfLostCallee(t *testing.T) {
	for _, tc := range []struct{ name, old, new string }{
		{"no call without an end", `"unterminated":1`, `"unterminated":0`},
		{"another call without an end", `"unterminated":1`, `"unterminated":2`},
		{"a dialog left", `"unterminated":1`, `"unterminated":1,"profiles":1`},
		{"a token that changed", `"tokenStable":true`, `"tokenStable":false`},
		{"a set still a candidate", `"outOfCandidates":true`, `"outOfCandidates":false`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := goodRun(t)
			loseCallee(f)
			f["epochs-watch.json"] = strings.ReplaceAll(f["epochs-watch.json"], tc.old, tc.new)
			f["blockquarantines.json"] = quarantine("CleaningDeadline")
			var got findings
			quarantines(f.write(t), &got)
			if len(got.fails) != 1 || len(got.voids) > 0 || !strings.HasPrefix(got.fails[0], `epoch e-u1, whose calls ["001"] lost their callee, has the evidence`) {
				t.Errorf("quarantines() fails %q and voids %q, want the evidence alone to fail", got.fails, got.voids)
			}
		})
	}
}

// TestLostCalleeOfSecondEpoch has claim u1 with an epoch before the one that
// its journal was sealed under.
func TestLostCalleeOfSecondEpoch(t *testing.T) {
	f := goodRun(t)
	loseCallee(f)
	f["epochs-watch.json"] = strings.NewReplacer("re-u1", "re-u0", "e-u1", "e-u0").Replace(epochEvent("u1", "Registrable", "")) + f["epochs-watch.json"]
	f["blockquarantines.json"] = quarantine("CleaningDeadline")
	var got findings
	quarantines(f.write(t), &got)
	if len(got.fails)+len(got.voids) > 0 {
		t.Errorf("quarantines() fails %q and voids %q, want none", got.fails, got.voids)
	}
}

// TestLostCalleeUnread has one file of a good run with a lost callee missing or unreadable.
func TestLostCalleeUnread(t *testing.T) {
	for _, tc := range []struct{ name, text string }{
		{name: "calls/001/call.json"},
		{name: "calls/001/call.json", text: "{"},
		{name: "calls/001/ua-a/out/pjsua.log"},
		{name: "calls/001/ua-a/out/pjsua.log", text: "\n"},
		{name: "relays/u1.journal"},
		{name: "epochs-watch.json"},
		{name: "blockquarantines.json"},
	} {
		t.Run(tc.name+tc.text, func(t *testing.T) {
			f := goodRun(t)
			loseCallee(f)
			f["blockquarantines.json"] = quarantine("CleaningDeadline")
			if f[tc.name] = tc.text; tc.text == "" {
				delete(f, tc.name)
			}
			var got findings
			quarantines(f.write(t), &got)
			if len(got.fails) > 0 || len(got.voids) == 0 {
				t.Errorf("quarantines() fails %q and voids %q, want only voids", got.fails, got.voids)
			}
		})
	}
}

// quarantine lists b1's, of relay u1, for reason.
func quarantine(reason string) string {
	return `{"kind":"List","items":[{"spec":{"node":"w1","block":"b1","reason":"` + reason + `","observedAt":"2026-12-17T12:00:09Z","epochs":["e-u1"]}}]}`
}

func TestQuarantines(t *testing.T) {
	for _, tc := range []runCase{
		{name: "a quarantine without a restart", change: func(f files) { f["blockquarantines.json"] = quarantine("KamailioDistrusted") },
			kind: "soak-quarantines", result: "fail", want: "to Quarantined for KamailioDistrusted"},
		{name: "a quarantine after a restart", change: func(f files) {
			f["blockquarantines.json"] = quarantine("KamailioDistrusted")
			f["rounds.jsonl"] = strings.Replace(f["rounds.jsonl"], "pod-delete", "kamailio-restart", 1)
		}},
		{name: "a quarantine after a restart before the relay", change: func(f files) {
			f["blockquarantines.json"] = quarantine("KamailioDistrusted")
			f["rounds.jsonl"] = `{"round":1,"fault":"kamailio-restart","start":"2026-12-17T11:59:58Z","struck":"2026-12-17T11:59:59Z"}`
		}, kind: "soak-quarantines", result: "fail", want: "to Quarantined for KamailioDistrusted"},
		{name: "a quarantine before the restart", change: func(f files) {
			f["blockquarantines.json"] = quarantine("KamailioDistrusted")
			f["rounds.jsonl"] = `{"round":1,"fault":"kamailio-restart","start":"2026-12-17T12:10:00Z","struck":"2026-12-17T12:10:01Z"}`
		}, kind: "soak-quarantines", result: "fail", want: "to Quarantined for KamailioDistrusted"},
		{name: "another quarantine after a restart", change: func(f files) {
			f["blockquarantines.json"] = quarantine("ForeignSocket")
			f["rounds.jsonl"] = strings.Replace(f["rounds.jsonl"], "pod-delete", "kamailio-restart", 1)
		}, kind: "soak-quarantines", result: "fail", want: "to Quarantined for ForeignSocket"},
		{name: "a call that lost its callee", change: func(f files) { loseCallee(f); f["blockquarantines.json"] = quarantine("CleaningDeadline") }},
		{name: "a lost callee and another quarantine", change: func(f files) { loseCallee(f); f["blockquarantines.json"] = quarantine("KamailioDistrusted") },
			kind: "soak-quarantines", result: "fail", want: `calls ["001"] lost their callee, and the block of their relay's epoch e-u1 was not quarantined for CleaningDeadline`},
		{name: "a lost callee, and a block of another relay", change: func(f files) {
			loseCallee(f)
			f["blockquarantines.json"] = strings.Replace(quarantine("CleaningDeadline"), "e-u1", "e-u2", 1)
		}, kind: "soak-quarantines", result: "fail", want: `calls ["001"] lost their callee`},
		{name: "a lost callee, and another relay at the deadline", change: func(f files) {
			loseCallee(f)
			lost := quarantine("CleaningDeadline")
			other := strings.NewReplacer("b1", "b2", "e-u1", "e-u2").Replace(lost)
			f["blockquarantines.json"] = strings.TrimSuffix(lost, "]}") + "," + strings.TrimPrefix(other, `{"kind":"List","items":[`)
		}, kind: "soak-quarantines", result: "fail", want: "block b2 of w1 was quarantined for CleaningDeadline"},
		{name: "a cleaning deadline without a lost callee", change: func(f files) { f["blockquarantines.json"] = quarantine("CleaningDeadline") },
			kind: "soak-quarantines", result: "fail", want: "no call of its relay lost its callee"},
		{name: "a lost callee, and no evidence", change: func(f files) {
			loseCallee(f)
			f["epochs-watch.json"] = strings.Replace(f["epochs-watch.json"], unproven(0)+unproven(1), "", 1)
			f["blockquarantines.json"] = quarantine("CleaningDeadline")
		}, kind: "soak-quarantines", result: "void", want: `epoch e-u1, whose calls ["001"] lost their callee, has no evidence`},
		{name: "a lost callee, and a call that did not end", change: func(f files) {
			loseCallee(f)
			f["blockquarantines.json"] = quarantine("CleaningDeadline")
			f["calls/001/call.json"] = strings.Replace(f["calls/001/call.json"], `"exit":0`, `"exit":1`, 1)
		}, kind: "soak-calls", result: "fail", want: "did not end as it should"},
		{name: "no quarantines read", change: remove("blockquarantines.json"), kind: "soak-quarantines soak-leaks", result: "void", want: "blockquarantines.json"},
	} {
		t.Run(tc.name, tc.run)
	}
}

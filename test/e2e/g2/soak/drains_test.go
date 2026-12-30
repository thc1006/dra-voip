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

func TestQuarantines(t *testing.T) {
	quarantine := func(reason string) string {
		return `{"kind":"List","items":[{"spec":{"node":"w1","block":"b1","reason":"` + reason + `","observedAt":"2026-12-17T12:00:09Z","epochs":["e-u1"]}}]}`
	}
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
		{name: "no quarantines read", change: remove("blockquarantines.json"), kind: "soak-quarantines soak-leaks", result: "void", want: "blockquarantines.json"},
	} {
		t.Run(tc.name, tc.run)
	}
}

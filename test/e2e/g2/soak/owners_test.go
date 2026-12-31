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
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
)

// nodeLog is the log of one dra-voip-node process: "SECOND KIND BLOCK
// FROM TO" for a block's move, "SECOND epoch-ready BLOCK CLAIM EPOCH".
func nodeLog(lines ...string) string {
	var b strings.Builder
	for i, l := range lines {
		w := strings.Fields(l)
		var s int
		_, _ = fmt.Sscan(w[0], &s)
		d := blockEvent{Block: w[2], From: w[3], To: w[4]}
		if w[1] == "epoch-ready" {
			d = blockEvent{Block: w[2], Claim: w[3], Epoch: w[4]}
		}
		data, _ := json.Marshal(d)
		at := noon.Add(time.Duration(s) * time.Second).UnixNano()
		e, _ := json.Marshal(events.Event{Seq: uint64(i + 1), Process: "p1", BootID: "b", Boottime: at, Realtime: at, Kind: w[1], Data: data})
		b.WriteString(events.Prefix + string(e) + "\n")
	}
	return b.String()
}

// epochEvent is a watch event of claim u's RelayEpoch on b1, as kubectl
// prints it.
func epochEvent(u, phase, reason string) string {
	return fmt.Sprintf(`{"type":"MODIFIED","object":{"metadata":{"name":"re-%[1]s","creationTimestamp":"2026-12-17T12:00:00Z"},
		"spec":{"node":"w1","block":"b1","claimUID":"%[1]s","epoch":"e-%[1]s"},"status":{"node":{"phase":"%s","endReason":"%s"}}}}`+"\n", u, phase, reason)
}

func claimEvent(kind, u string) string {
	return fmt.Sprintf(`{"type":"%s","object":{"metadata":{"uid":"%s"},"status":{"allocation":{"devices":{"results":[{"pool":"w1","device":"b1"}]}}}}}`+"\n", kind, u)
}

func ownerFiles(_ *testing.T, f files) {
	f["watches-whole"] = ""
	f["claims-watch.json"] = claimEvent("ADDED", "u1") + claimEvent("DELETED", "u1") + claimEvent("ADDED", "u2") + claimEvent("DELETED", "u2")
	f["epochs-watch.json"] = epochEvent("u1", "Registrable", "") + epochEvent("u1", "Draining", "") + epochEvent("u1", "Ended", "PlannedEnd") +
		epochEvent("u2", "Registrable", "") + epochEvent("u2", "Ended", "PlannedEnd")
	f["node-logs/w1.last.log"] = nodeLog("0 block-state b1 Available Prepared", "1 epoch-ready b1 u1 e-u1", "5 block-state b1 Serving Draining",
		"8 block-state b1 Draining Cleaning", "9 block-state b1 Cleaning Cooling", "39 block-state b1 Cooling Available",
		"40 block-state b1 Available Prepared", "41 epoch-ready b1 u2 e-u2", "45 block-state b1 Serving Draining",
		"48 block-state b1 Draining Cleaning", "49 block-state b1 Cleaning Cooling", "50 block-state b2 Cooling Available", "59 block-state b1 Cooling Available")
}

func TestOneOwner(t *testing.T) {
	for _, tc := range []runCase{
		{name: "claim allocated twice", change: func(f files) { f["claims-watch.json"] = claimEvent("ADDED", "u1") + claimEvent("ADDED", "u2") },
			kind: "soak-one-owner", result: "fail", want: "claim u2 was allocated w1/b1 while claim u1 held it"},
		{name: "claim allocated twice in a cut watch", change: func(f files) {
			f["claims-watch.json"] = claimEvent("ADDED", "u1") + claimEvent("ADDED", "u2") + `{"type":`
		}, kind: "soak-one-owner", result: "fail", want: "claim u2 was allocated w1/b1"},
		{name: "two live epochs", change: func(f files) {
			f["epochs-watch.json"] = epochEvent("u1", "Registrable", "") + epochEvent("u2", "Serving", "") +
				epochEvent("u1", "Ended", "PlannedEnd") + epochEvent("u2", "Registrable", "") + epochEvent("u2", "Ended", "PlannedEnd")
		}, kind: "soak-one-owner", result: "fail", want: "RelayEpoch re-u2 was Serving on block b1 while re-u1 had it"},
		{name: "an epoch before the last one's end", change: func(f files) {
			f["epochs-watch.json"] = epochEvent("u1", "Registrable", "") + epochEvent("u1", "DrainComplete", "") + epochEvent("u2", "Registrable", "") +
				epochEvent("u1", "Ended", "PlannedEnd") + epochEvent("u2", "Ended", "PlannedEnd")
		}, kind: "soak-one-owner", result: "fail", want: "RelayEpoch re-u2 was Registrable on block b1 while re-u1 had it"},
		{name: "an epoch beside a quarantined one", change: func(f files) {
			f["epochs-watch.json"] = epochEvent("u1", "Registrable", "") + epochEvent("u1", "Quarantined", "") + epochEvent("u2", "Registrable", "") +
				epochEvent("u1", "Ended", "PlannedEnd") + epochEvent("u2", "Ended", "PlannedEnd")
		}, kind: "soak-one-owner", result: "fail", want: "RelayEpoch re-u2 was Registrable on block b1 while re-u1 had it"},
		{name: "a relay that the record lacks", change: func(f files) { f["epochs-watch.json"] += epochEvent("u3", "Registrable", "") },
			kind: "soak-one-owner soak-drains", result: "void", want: "the record of w1 has no start of epoch e-u3"},
		{name: "a planned end that the watch lacks the start of", change: func(f files) { f["epochs-watch.json"] += epochEvent("u3", "Ended", "PlannedEnd") },
			kind: "soak-one-owner soak-drains", result: "void", want: "the watch does not show RelayEpoch re-u3 ready to register"},
		{name: "a node without a log", change: func(f files) {
			f["epochs-watch.json"] += strings.Replace(epochEvent("u3", "Registrable", ""), `"node":"w1"`, `"node":"w2"`, 1)
		}, kind: "soak-one-owner soak-drains soak-leaks", result: "void", want: "w2"},
		{name: "a drain that the record lacks", change: func(f files) {
			log, cleaning := f["node-logs/w1.last.log"], `"To":"Cleaning"`
			i := strings.LastIndex(log, cleaning)
			f["node-logs/w1.last.log"] = log[:i] + `"To":"x"` + log[i+len(cleaning):]
		}, kind: "soak-one-owner soak-drains", result: "void", want: "the record of w1 has no drain of epoch e-u2"},
		{name: "a record that stops early", change: func(f files) {
			lines := strings.SplitAfter(f["node-logs/w1.last.log"], "\n")
			f["node-logs/w1.last.log"] = strings.Join(lines[:6], "")
		}, kind: "soak-one-owner soak-drains soak-leaks", result: "void", want: "the record of w1 has no"},
		{name: "a record cut at its end", change: func(f files) {
			f["node-logs/w1.last.log"] = strings.TrimSuffix(f["node-logs/w1.last.log"], "\"}}\n")
		}, kind: "soak-one-owner soak-drains soak-leaks", result: "void", want: "w1.last.log"},
		{name: "an event of the node lost", change: replace("node-logs/w1.last.log", `"seq":3,`, `"seq":30,`),
			kind: "soak-one-owner soak-drains soak-leaks", result: "void", want: "the record of w1: process p1 lost the events"},
		{name: "a watch that broke", change: remove("watches-whole"), kind: "soak-one-owner", result: "void", want: "the watches did not run to the end"},
	} {
		t.Run(tc.name, tc.run)
	}
}

// TestGranted judges node records alone: a move that is wrong there is
// wrong for the drain too.
func TestGranted(t *testing.T) {
	for _, tc := range []struct {
		name string
		log  string
		want string // in the first fail; "" for none
	}{
		{name: "one after the other", log: nodeLog("0 block-state b1 Available Prepared", "1 epoch-ready b1 u1 e1",
			"2 block-state b1 Cooling Available", "3 block-state b1 Available Prepared", "4 epoch-ready b1 u2 e2")},
		{name: "granted while Cooling", log: nodeLog("0 block-state b1 Cooling Prepared"), want: "granted b1 when it was Cooling"},
		{name: "ready beside another claim", log: nodeLog("0 epoch-ready b1 u1 e1", "1 epoch-ready b1 u2 e2"),
			want: "made claim u2 ready on b1 while claim u1 had it"},
		{name: "ready again after a restart of the agent", log: nodeLog("0 epoch-ready b1 u1 e1", "1 epoch-ready b1 u1 e1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := files{"node-logs/w1.1.log": tc.log, "node-logs/w1.2.log": tc.log}.write(t)
			var f findings
			for node, record := range nodeRecords(dir, &f) {
				granted(node, record.events, &f)
			}
			if got := strings.Join(f.fails, "\n"); tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
				t.Errorf("fails %q, want %q", got, tc.want)
			}
		})
	}
}

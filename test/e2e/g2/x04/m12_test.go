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

package x04

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
)

// writeRun writes a run directory of M12's driver with the node's event
// log of record, one replayed request and, unless nil, the journal of the
// new relay's gate.
func writeRun(t *testing.T, record []events.Event, ng []journal.Record) string {
	t.Helper()
	dir := t.TempDir()
	var log bytes.Buffer
	log.WriteString("level=INFO msg=\"node started\"\n")
	for _, e := range record {
		b, _ := json.Marshal(e)
		log.WriteString(events.Prefix + string(b) + "\n")
	}
	for name, b := range map[string][]byte{
		"node-worker-a-node-1.log": log.Bytes(),
		"slices.json":              []byte(twoBlocks),
		"handover.json":            []byte(`{"block": "b-1", "new": "c", "call": "call-c", "old": "` + claimA + `", "oldEpoch": "` + epochA + `"}`),
		"claims.json":              []byte(`{"c": "c"}`),
		"replies.jsonl":            []byte(`{"name": "replay-1", "sent": "MSBkN2NvbW1hbmQ0cGluZ2U=", "reply": "MSBkNnJlc3VsdDVlcnJvcmU="}` + "\n"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if ng != nil {
		writeJournal(t, filepath.Join(dir, "journal-worker-a-c.ng.journal"), ng)
	}
	return dir
}

// writeJournal writes a gate journal of records at path.
func writeJournal(t *testing.T, path string, records []journal.Record) {
	t.Helper()
	j, err := journal.Create(path, 1<<16)
	if err == nil {
		err = j.Reserve(len(records))
	}
	for _, r := range records {
		err = errors.Join(err, j.Append(r))
	}
	if err = errors.Join(err, j.Close()); err != nil {
		t.Fatal(err)
	}
}

// callC is the new relay's journal of call c alone.
var callC = []journal.Record{
	{Kind: journal.Request, ID: "r1", CallID: "call-c", FromTag: "f"},
	{Kind: journal.Reply, ID: "r1", CallID: "call-c", Result: "ok"},
}

func TestJudgeM12(t *testing.T) {
	cleaning := ev{"p1", 10, "block-state", map[string]string{"block": "b-1", "to": "Cleaning"}}
	available := ev{"p1", 50, "block-state", map[string]string{"block": "b-1", "to": "Available"}}
	prepared := ev{"p1", 60, "prepare-result", map[string]string{"claim": "c", "cdiID": "dra.voip/endpoint=c"}}
	authorized := ev{"p1", 70, "authorize-result", map[string]string{"claim": "c", "result": "OK"}}
	for _, tc := range []struct {
		name, want, reason string
		record             []events.Event
	}{
		{"handed over", "holds", "", record(cleaning, available, prepared, authorized)},
		{"prepared early", "void", "x04-order: fail", record(cleaning, ev{"p1", 40, "prepare-result", map[string]string{"claim": "c", "cdiID": "dra.voip/endpoint=c"}}, available, authorized)},
		{"not taken over", "void", "x04-order: void [observation-requirement/x04-order: the record has no Prepare of claim c that succeeded " +
			"observation-requirement/x04-order: the record has no AuthorizeStart of claim c that succeeded]", record(cleaning, available)},
		{"node restarted without a stop", "void", "process p1 wrote no stop event", record(cleaning, available,
			ev{"p2", 60, "prepare-result", map[string]string{"claim": "c", "cdiID": "dra.voip/endpoint=c"}},
			ev{"p2", 70, "authorize-result", map[string]string{"claim": "c", "result": "OK"}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs, err := JudgeM12(writeRun(t, tc.record, callC))
			if err != nil || len(obs) != 3 || obs[0].Kind != "m12-precondition" || string(obs[0].Result) != tc.want {
				t.Fatalf("JudgeM12() = %+v, %v; want m12-precondition %s", obs, err, tc.want)
			}
			if got := fmt.Sprint(obs[0].Reasons); !strings.Contains(got, tc.reason) {
				t.Errorf("reasons = %s, want one with %q", got, tc.reason)
			}
		})
	}
}

func TestJudgeM12Topology(t *testing.T) {
	dir := writeRun(t, nil, callC)
	if err := os.WriteFile(filepath.Join(dir, "slices.json"), []byte(`{"items": [`+slice("dra.voip", "worker-a", "10.77.0.11", 4)+`]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	obs, err := JudgeM12(dir)
	if err != nil || len(obs) != 3 || obs[0].Result != "void" || !strings.Contains(fmt.Sprint(obs[0].Reasons), "x04-precondition: void") {
		t.Errorf("JudgeM12() with one block = %+v, %v; want m12-precondition void for x04-precondition", obs, err)
	}
}

func TestJudgeM12BadFiles(t *testing.T) {
	for _, tc := range []struct {
		name, file, content string
	}{
		{"no handover", "handover.json", ""},
		{"no log", "node-worker-a-node-1.log", ""},
		{"no journal", "journal-worker-a-c.ng.journal", ""},
		{"handover not JSON", "handover.json", "{"},
		{"handover without block", "handover.json", `{"new": "c", "call": "call-c"}`},
		{"handover without claim", "handover.json", `{"block": "b-1", "call": "call-c"}`},
		{"handover without call", "handover.json", `{"block": "b-1", "new": "c"}`},
		{"no slices", "slices.json", ""},
		{"slices not JSON", "slices.json", "{"},
		{"event not JSON", "node-worker-a-node-1.log", events.Prefix + "{\n"},
		{"reply not JSON", "replies.jsonl", "{\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, nil, callC)
			path := filepath.Join(dir, tc.file)
			err := os.Remove(path)
			if err == nil && tc.content != "" {
				err = os.WriteFile(path, []byte(tc.content), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			if obs, err := JudgeM12(dir); err == nil || tc.content == "" && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("JudgeM12() = %+v, %v; want an error", obs, err)
			}
		})
	}
}

func TestJudgeM12ReplaySent(t *testing.T) {
	for _, tc := range []struct {
		name, replies, want string
	}{
		{"answered", "", "holds"},
		{"no replies.jsonl", "-", "void"},
		{"write failed", `{"name": "replay-1", "sent": "MSBkN2NvbW1hbmQ0cGluZ2U="}` + "\n", "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, nil, callC)
			path := filepath.Join(dir, "replies.jsonl")
			var err error
			switch tc.replies {
			case "":
			case "-":
				err = os.Remove(path)
			default:
				err = os.WriteFile(path, []byte(tc.replies), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			obs, err := JudgeM12(dir)
			if err != nil || len(obs) != 3 || obs[2].Kind != "m12-replay-sent" || string(obs[2].Result) != tc.want {
				t.Errorf("JudgeM12() = %+v, %v; want m12-replay-sent %s", obs, err, tc.want)
			}
		})
	}
}

func TestJudgeM12Journal(t *testing.T) {
	handedOver := record(
		ev{"p1", 10, "block-state", map[string]string{"block": "b-1", "to": "Cleaning"}},
		ev{"p1", 50, "block-state", map[string]string{"block": "b-1", "to": "Available"}},
		ev{"p1", 60, "prepare-result", map[string]string{"claim": "c", "cdiID": "dra.voip/endpoint=c"}},
		ev{"p1", 70, "authorize-result", map[string]string{"claim": "c", "result": "OK"}},
	)
	for _, tc := range []struct {
		name, want string
		ng         []journal.Record
	}{
		{"call c only", "holds", callC},
		{"call a too", "fail", append(slices.Clone(callC), journal.Record{Kind: journal.Request, ID: "a1", CallID: "call-a", FromTag: "f"})},
		{"no call c", "void", []journal.Record{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs, err := JudgeM12(writeRun(t, handedOver, tc.ng))
			if err != nil || len(obs) != 3 || obs[1].Kind != "m12-journal-clean" || string(obs[1].Result) != tc.want {
				t.Errorf("JudgeM12() = %+v, %v; want m12-journal-clean %s", obs, err, tc.want)
			}
		})
	}
}

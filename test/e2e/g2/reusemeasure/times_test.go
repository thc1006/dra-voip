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

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/events"
)

const relayLog = "[1005.250000] INFO: [core] Version 26 shutting down\ntime=1970-01-01T00:16:45Z msg=ended\n"

// nodeLogs are the logs of dra-voip-node in testSamples' run, one a
// process. It restarts just after block b went to each state in restart.
// Its CLOCK_REALTIME is 1000 s ahead of CLOCK_BOOTTIME.
func nodeLogs(t *testing.T, restart string) []string {
	t.Helper()
	var logs []string
	var log bytes.Buffer
	var now int64
	var r *events.Recorder
	record := func(at int64, kind, data string) {
		now = at
		if err := r.Record(kind, json.RawMessage(data)); err != nil {
			t.Fatal(err)
		}
	}
	start := func(at int64) {
		r = events.New(&log, "boot", 1, func() (int64, int64) { return now, now + 1000*sec })
		record(at, "lock", `{}`)
	}
	start(sec)
	for _, e := range []struct {
		at         int64
		kind, data string
	}{
		{3, "block-state", `{"block":"b","from":"Serving","to":"Draining"}`},
		{6, "block-state", `{"block":"b","from":"Draining","to":"Cleaning"}`},
		{20, "block-state", `{"block":"b","from":"Cleaning","to":"Cooling"}`},
		{30, "block-state", `{"block":"other","from":"Serving","to":"Quarantined"}`},
		{50, "block-state", `{"block":"b","from":"Cooling","to":"Available"}`},
		{51, "block-state", `{"block":"b","from":"Available","to":"Prepared"}`},
		{52, "block-state", `{"block":"b","from":"Prepared","to":"Starting"}`},
		{53, "authorize-result", `{"claim":"next","result":"OK","epoch":"e-next"}`},
		{54, "block-state", `{"block":"b","from":"Starting","to":"Serving"}`},
	} {
		record(e.at*sec, e.kind, e.data)
		for _, to := range strings.Fields(restart) {
			if strings.Contains(e.data, `"block":"b"`) && strings.Contains(e.data, `"to":"`+to+`"`) {
				record(e.at*sec+sec/4, "stop", `{}`)
				logs = append(logs, log.String())
				log.Reset()
				start(e.at*sec + sec/2)
			}
		}
	}
	return append(logs, log.String())
}

// writeRun makes the directory of a run with files.
func writeRun(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// runFiles are the files of a run, with the node's logs as nodeLogs has them.
func runFiles(t *testing.T, restart string) map[string]string {
	t.Helper()
	files := map[string]string{"target.json": `{"node":"n","block":"b"}`, "samples.jsonl": testSamples(t), "relay.log": relayLog}
	logs := nodeLogs(t, restart)
	for i, log := range logs {
		files[fmt.Sprintf("node-%d.log", i)] = log
	}
	if restart != "" {
		lines := strings.SplitAfter(files["samples.jsonl"], "\n")
		files["samples.jsonl"] = lines[0] + strings.ReplaceAll(lines[1]+lines[2], `"c1"`, `"c2"`)
	}
	return files
}

func TestRead(t *testing.T) {
	for restarts, restart := range []string{"", "Cleaning"} {
		dir := filepath.Join(t.TempDir(), "run")
		files := runFiles(t, restart)
		files["node-0.log"] += `dravoip-event {"seq":` // still being written
		writeRun(t, dir, files)
		r, err := read(dir)
		if err != nil {
			t.Errorf("restart %q: %v", restart, err)
			continue
		}
		want := map[string]bounds{"relayEndToAvailable": {44750*sec/1000 - 999, 44750 * sec / 1000}, "relayEndToCleaning": {750*sec/1000 - 999, 750 * sec / 1000}, "cleaningToCooling": known(14 * sec),
			"coolingToAvailable": known(30 * sec), "availableToAuthorized": known(3 * sec), "availableToCandidate": {10 * sec, 21 * sec}}
		if !maps.Equal(r.Intervals, want) || r.OldClaim != "old" || r.NextClaim != "next" || r.ImageID != "img" || r.Restarts != restarts {
			t.Errorf("restart %q: %+v, want intervals %v", restart, r, want)
		}
	}
}

func TestReadRefuses(t *testing.T) {
	for _, c := range []struct {
		name    string
		restart string
		file    string
		old     string // replaced in file, where it is last
		new     string
		err     string
	}{
		{"event lost", "", "node-0.log", `"seq":4`, `"seq":5`, "lost the events before"},
		{"no stop before the restart", "Cooling", "node-0.log", `"kind":"stop"`, `"kind":"x"`, "wrote no stop"},
		{"log of another boot", "", "node-0.log", `"bootID":"boot"`, `"bootID":"x"`, "the record holds boots"},
		{"log from after the first sample", "", "node-0.log", `"boottime":1000000000,`, `"boottime":2500000000,`, "starts after the first sample"},
		{"quarantined", "", "node-0.log", `"to":"Available"`, `"to":"Quarantined"`, `"Quarantined"`},
		{"not authorized", "", "node-0.log", `"result":"OK"`, `"result":"Denied"`, "no authorization"},
		{"another epoch authorized", "", "node-0.log", `"epoch":"e-next"`, `"epoch":"e-x"`, "no authorization"},
		{"restart after Available", "Available", "node-1.log", ``, ``, "outside Cleaning and Cooling"},
		{"restart while draining", "Draining", "node-1.log", ``, ``, "outside Cleaning and Cooling"},
		{"two restarts", "Cleaning Cooling", "node-1.log", ``, ``, "stopped 2 times and started 2 times"},
		{"start before the stop", "Cooling", "node-1.log", `"boottime":20500000000,"realtime":10205`, `"boottime":20100000000,"realtime":10201`, "outside Cleaning and Cooling"},
		{"no relay end", "", "relay.log", "shutting down", "starting", "0 shutdowns"},
		{"relay ended after Cleaning", "", "relay.log", "[1005.", "[1006.", "did not end between"},
		{"clock set during the run", "", "node-0.log", `"realtime":1054000000000`, `"realtime":1060000000000`, "did not end between"},
		{"another image", "", "samples.jsonl", `"img"`, `"img2"`, "sample 3 has dra-voip-node of image"},
		{"container started again", "", "samples.jsonl", `"restartCount":0`, `"restartCount":1`, "sample 3 has dra-voip-node started again 1 times"},
		{"container not in the log", "", "samples.jsonl", `"c1"`, `"c2"`, "2 containers"},
		{"no target", "", "target.json", `{`, ``, "target.json"},
	} {
		files := runFiles(t, c.restart)
		files[c.file] = replaceLast(t, files[c.file], c.old, c.new)
		refused(t, c.name, files, c.err)
	}
	files := runFiles(t, "")
	files["node-0.log"] = strings.ReplaceAll(files["node-0.log"], `"bootID":"boot"`, `"bootID":"x"`)
	refused(t, "whole log of another boot", files, "another boot than the samples")
}

// refused checks that read refuses a run with files for the reason want.
func refused(t *testing.T, name string, files map[string]string, want string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "run")
	writeRun(t, dir, files)
	if err := run([]string{"read", dir}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: %v, want %q", name, err, want)
	}
}

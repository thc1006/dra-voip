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
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/events"
)

// writeRun writes a run directory of M12's driver with the node's event
// log of record.
func writeRun(t *testing.T, record []events.Event) string {
	t.Helper()
	dir := t.TempDir()
	var log bytes.Buffer
	log.WriteString("level=INFO msg=\"node started\"\n")
	for _, e := range record {
		b, _ := json.Marshal(e)
		log.WriteString(events.Prefix + string(b) + "\n")
	}
	for name, b := range map[string][]byte{
		"node-worker-a.log": log.Bytes(),
		"handover.json":     []byte(`{"block": "b-1", "new": "c"}`),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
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
		{"not taken over", "void", "x04-order: the record has no Prepare", record(cleaning, available)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs, err := JudgeM12(writeRun(t, tc.record))
			if err != nil || len(obs) != 1 || obs[0].Kind != "m12-precondition" || string(obs[0].Result) != tc.want {
				t.Fatalf("JudgeM12() = %+v, %v; want m12-precondition %s", obs, err, tc.want)
			}
			if got := fmt.Sprint(obs[0].Reasons); !strings.Contains(got, tc.reason) {
				t.Errorf("reasons = %s, want one with %q", got, tc.reason)
			}
		})
	}
}

func TestJudgeM12BadFiles(t *testing.T) {
	for _, tc := range []struct {
		name, file, content string
	}{
		{"no handover", "handover.json", ""},
		{"no log", "node-worker-a.log", ""},
		{"handover not JSON", "handover.json", "{"},
		{"handover without block", "handover.json", `{"new": "c"}`},
		{"handover without claim", "handover.json", `{"block": "b-1"}`},
		{"event not JSON", "node-worker-a.log", events.Prefix + "{\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, nil)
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

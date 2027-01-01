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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/events"
)

// handedOver is worker-a's record of a handover. Process p1 ended with the
// node's restart, and another claim gave the block up before A had it.
func handedOver() []events.Event {
	p1 := []events.Event{stateAt(1, 1, "Cleaning"), stateAt(2, 2, "Cooling"), stateAt(3, 3, "Available"), stateAt(4, 4, "Prepared"), prepareA(5, 5),
		stateAt(6, 6, "Serving"), event(7, 7, "stop", "{}")}
	p2 := []events.Event{stateAt(1, 8, "Draining"), cleaningAt(2, 10), windowAt(3, 13, epochA), restartAt(4, 18, epochA, "counter"),
		stateAt(5, 30, "Cooling"), stateAt(6, 60, "Available"), stateAt(7, 61, "Prepared"), event(8, 62, "prepare-result", `{"claim": "c", "cdiID": "C"}`),
		stateAt(9, 63, "Starting"), event(10, 64, "authorize-result", `{"claim": "c", "result": "OK"}`), stateAt(11, 65, "Serving"), stateAt(12, 90, "Draining")}
	for i := range p2 {
		p2[i].Process = "p2"
	}
	return append(p1, p2...)
}

func TestReadTimes(t *testing.T) {
	const s = 1e9
	want := Times{Cleaning: 10 * s, FirstWindow: 12 * s, LastWindow: 17 * s, Cooling: 30 * s, Available: 60 * s, Prepared: 61 * s,
		PrepareResult: 62 * s, Starting: 63 * s, AuthorizeResult: 64 * s, Serving: 65 * s}
	got, err := ReadTimes(writeRun(t, handedOver(), nil))
	if err != nil || got != want {
		t.Errorf("ReadTimes() = %+v, %v; want %+v", got, err, want)
	}
	if _, err := ReadTimes(t.TempDir()); err == nil {
		t.Error("ReadTimes() of an empty directory: no error")
	}
	dir := writeRun(t, handedOver(), nil)
	if err := os.WriteFile(filepath.Join(dir, "node-worker-a-node-2.log"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadTimes(dir); err == nil || !strings.Contains(err.Error(), "node-2.log has no event") {
		t.Errorf("ReadTimes() with an empty log = %+v, %v; want an error that names it", got, err)
	}
}

func TestReadTimesRefused(t *testing.T) {
	// The indexes of handedOver's events of p2 start at 7.
	set := func(i int, e events.Event) func([]events.Event) {
		return func(r []events.Event) {
			e.Process = r[i].Process
			r[i] = e
		}
	}
	const missing = "missing or out of order"
	for _, tc := range []struct {
		name string
		edit func([]events.Event)
		want string
	}{
		{"no stop before the restart", set(6, event(7, 7, "heartbeat", "{}")), "wrote no stop"},
		{"an event lost", func(r []events.Event) { r[8].Seq = 20 }, "lost the events"},
		{"another boot", func(r []events.Event) { r[8].BootID = "b2" }, "holds boots"},
		{"quarantined", set(11, stateAt(5, 30, "Quarantined")), "went to Quarantined"},
		{"no window of A's epoch", func(r []events.Event) {
			r[9], r[10] = moved(windowAt(3, 13, "other"), "p2", "b1"), moved(windowAt(4, 18, "other"), "p2", "b1")
		}, missing},
		{"a window after Cooling", set(10, event(4, 18, "quiet-window", `{"block": "b-1", "epoch": "`+epochA+`", "start": 31000000000}`)), missing},
		{"the first window lost", set(9, event(3, 13, "heartbeat", "{}")), "restarted after a counter change"},
		// As when p2 wrote Draining and its log is missing.
		{"a whole log lost", func(r []events.Event) {
			set(7, event(1, 8, "start", "{}"))(r)
			set(8, event(2, 10, "block-state", `{"block": "b-1", "from": "Draining", "to": "Cleaning"}`))(r)
		}, "or a whole log"},
		{"two Cleanings and no Prepare of A", set(4, event(5, 5, "heartbeat", "{}")), "no Prepare of claim"},
		{"C's Prepare failed", set(14, event(8, 62, "prepare-result", `{"claim": "c", "error": "no"}`)), missing},
		{"C's start refused", set(16, event(10, 64, "authorize-result", `{"claim": "c", "result": "Unavailable"}`)), missing},
		{"another claim's start", set(16, event(10, 64, "authorize-result", `{"claim": "b", "result": "OK"}`)), missing},
		{"C never served", set(17, event(11, 65, "heartbeat", "{}")), "went to Draining"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := handedOver()
			tc.edit(r)
			if got, err := ReadTimes(writeRun(t, r, nil)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ReadTimes() = %+v, %v; want an error with %q", got, err, tc.want)
			}
		})
	}
}

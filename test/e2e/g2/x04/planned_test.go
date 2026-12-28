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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
)

// claimA and epochA are A's claim and epoch in writeRun's handover.json.
const (
	claimA = "11111111-2222-3333-4444-555555555555"
	epochA = "0123456789abcdef0123456789abcdef"
)

// writeState writes dir's stateDB, and its SHA-256, with epoch, of claim
// a, ended as end.
func writeState(t *testing.T, dir, epoch, end string) {
	t.Helper()
	writeEpoch(t, filepath.Join(dir, stateDB), epoch, state.Epoch{ClaimUID: claimA, End: end})
	writeSum(t, dir)
}

// writeEpoch writes a state.db at path with epoch as ep.
func writeEpoch(t *testing.T, path, epoch string, ep state.Epoch) {
	t.Helper()
	ep.Block, ep.BootID = "ep-0123456789abcdef01234567", "3f1d2c4b-5a69-4e7f-8a9b-0c1d2e3f4a5b"
	id, err := ids.ParseEpochID(epoch)
	if err != nil {
		t.Fatal(err)
	}
	node := t.TempDir()
	if err := state.CreateDB(node, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"); err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenDB(filepath.Join(node, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	err = state.Update(db, func(tx *state.LocalTx) error {
		const r = "lab.10.77.0.11"
		if err := tx.CreateRecord(r, state.Gen{Incarnation: 1}); err != nil {
			return err
		}
		return tx.AddEpoch(r, id, ep)
	})
	if err := errors.Join(err, db.Close(), os.MkdirAll(filepath.Dir(path), 0o755),
		os.Rename(filepath.Join(node, state.DBName), path)); err != nil {
		t.Fatal(err)
	}
}

// writeSum writes the SHA-256 of dir's stateDB beside it.
func writeSum(t *testing.T, dir string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, stateDB))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateDB+".sha256"), fmt.Appendf(nil, "%x\n", sha256.Sum256(b)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeSteps writes a steps.txt into dir whose row 20 began at.
func writeSteps(t *testing.T, dir string, at int64) {
	t.Helper()
	const layout = "2006-01-02T15:04:05.000000000Z07:00"
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "steps.txt"): time.Unix(0, 1).UTC().Format(layout) + " row 19\n" +
		time.Unix(0, at).UTC().Format(layout) + " row 20\n" + time.Unix(0, 1000).UTC().Format(layout) + " done\n"})
}

func TestPlannedEnd(t *testing.T) {
	bq := func(name, block, from, reason string) string {
		return fmt.Sprintf(`{"type": "ADDED", "object": {"metadata": {"name": %q}, "spec": {"block": %q, "blockState": %q, "reason": %q}}}`+"\n",
			name, block, from, reason)
	}
	conflict := bq("bq-1", "b-1", "Cleaning", "CleaningEvidenceConflict")
	quarantined := func(from string) ev {
		return ev{"p1", 30, "block-state", map[string]string{"block": "b-1", "from": from, "to": "Quarantined"}}
	}
	for _, tc := range []struct {
		name, variant, epoch, end, bqs string
		record                         []ev
		want                           string
	}{
		{"planned end", "main", epochA, "PlannedEnd", "", []ev{{"p1", 20, "block-state", map[string]string{"block": "b-1", "from": "Draining", "to": "Cleaning"}}}, "holds"},
		{"another block quarantined", "main", epochA, "PlannedEnd", bq("bq-2", "b-2", "Cleaning", "CleaningEvidenceConflict"),
			[]ev{{"p1", 30, "block-state", map[string]string{"block": "b-2", "from": "Cleaning", "to": "Quarantined"}}}, "holds"},
		{"unplanned end", "main", epochA, "UnplannedEnd", "", nil, "fail"},
		{"epoch not in state.db", "main", "fedcba9876543210fedcba9876543210", "PlannedEnd", "", nil, "void"},
		{"no state.db", "main", "", "", "", nil, "void"},
		{"quarantined in the record", "main", epochA, "PlannedEnd", "", []ev{quarantined("Cleaning")}, "fail"},
		{"a BlockQuarantine", "main", epochA, "PlannedEnd", conflict + conflict, nil, "fail"},
		{"stale sender quarantined", "stale-sender", epochA, "PlannedEnd", conflict, []ev{quarantined("Cleaning")}, "holds"},
		{"stale sender, unplanned end", "stale-sender", epochA, "RelayEnded", conflict, []ev{quarantined("Cleaning")}, "fail"},
		{"stale sender, another reason", "stale-sender", epochA, "PlannedEnd", bq("bq-1", "b-1", "Cleaning", "PlannedEnd"), nil, "fail"},
		{"stale sender, from Cooling", "stale-sender", epochA, "PlannedEnd", bq("bq-1", "b-1", "Cooling", "CleaningEvidenceConflict"), nil, "fail"},
		{"stale sender, Cooling in the record", "stale-sender", epochA, "PlannedEnd", conflict, []ev{quarantined("Cooling")}, "fail"},
		{"stale sender, no BlockQuarantine", "stale-sender", epochA, "PlannedEnd", "", []ev{quarantined("Cleaning")}, "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, record(append(tc.record, ev{"p1", 50, "heartbeat", nil})...), nil)
			writeSteps(t, dir, 40)
			if tc.epoch != "" {
				writeState(t, dir, tc.epoch, tc.end)
			}
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "watch-blockquarantines.json"): tc.bqs, filepath.Join(dir, "watch-blockquarantines.whole"): ""})
			o, err := PlannedEnd(dir, tc.variant)
			if err != nil || string(o.Result) != tc.want {
				t.Errorf("PlannedEnd(%s) = %+v, %v; want %s", tc.variant, o, err, tc.want)
			}
		})
	}
	// An epoch still open fails only once row 12 is over.
	for steps, want := range map[string]string{"3": "void", "12": "void", "13": "fail"} {
		dir := writeRun(t, record(ev{"p1", 10, "start", nil}, ev{"p1", 50, "heartbeat", nil}), nil)
		writeState(t, dir, epochA, "")
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "watch-blockquarantines.json"): "", filepath.Join(dir, "watch-blockquarantines.whole"): "",
			filepath.Join(dir, "steps.txt"): "1970-01-01T00:00:00.000000040Z row " + steps + "\n"})
		if o, err := PlannedEnd(dir, "main"); err != nil || string(o.Result) != want {
			t.Errorf("PlannedEnd() of an open epoch in a run that stopped in row %s = %+v, %v; want %s", steps, o, err, want)
		}
	}
	// A lost event voids it, and a quarantine that is there still fails.
	for want, last := range map[string]ev{"void": {"p1", 30, "block-state", nil}, "fail": quarantined("Cleaning")} {
		evs := slices.Delete(record(ev{"p1", 10, "start", nil}, ev{"p1", 20, "block-state", nil}, last), 1, 2)
		dir := writeRun(t, evs, nil)
		writeSteps(t, dir, 25)
		writeState(t, dir, epochA, "PlannedEnd")
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "watch-blockquarantines.json"): "", filepath.Join(dir, "watch-blockquarantines.whole"): ""})
		if o, err := PlannedEnd(dir, "main"); err != nil || string(o.Result) != want {
			t.Errorf("PlannedEnd() with a lost event = %+v, %v; want %s", o, err, want)
		}
	}
	// The record must go on past row 20's start, or past the last step.
	quarantine := quarantined("Cleaning")
	for _, tc := range []struct {
		name  string
		logs  [][]ev // one a Pod; an event of kind "" is a broken line
		steps string
		want  string
	}{
		{"past row 20", [][]ev{{{"p1", 20, "start", nil}, {"p1", 50, "heartbeat", nil}}}, "", "holds"},
		{"the last line broken", [][]ev{{{"p1", 20, "start", nil}, {"p1", 30, "", nil}}}, "", "void"},
		{"a process whose lines are all broken", [][]ev{{{"p1", 10, "start", nil}, {"p1", 15, "stop", nil}}, {{"p2", 30, "", nil}}, {{"p3", 35, "start", nil}, {"p3", 50, "heartbeat", nil}}}, "", "void"},
		{"an empty log", [][]ev{{{"p1", 20, "start", nil}, {"p1", 50, "heartbeat", nil}}, nil}, "", "void"},
		{"a quarantine beside broken lines", [][]ev{{{"p1", 20, "start", nil}, quarantine}, {{"p2", 40, "", nil}}}, "", "fail"},
		{"no row 20, past the last step", [][]ev{{{"p1", 20, "start", nil}, {"p1", 50, "heartbeat", nil}}}, "1970-01-01T00:00:00.000000040Z row 12\n", "holds"},
		{"no row 20, not past the last step", [][]ev{{{"p1", 20, "start", nil}, {"p1", 50, "heartbeat", nil}}}, "1970-01-01T00:00:00.000000060Z row 12\n", "void"},
		{"a broken steps.txt", [][]ev{{{"p1", 20, "start", nil}, {"p1", 50, "heartbeat", nil}}}, "row 20\n", "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, nil, nil)
			writeSteps(t, dir, 40)
			writeState(t, dir, epochA, "PlannedEnd")
			files := map[string]string{filepath.Join(dir, "watch-blockquarantines.json"): "", filepath.Join(dir, "watch-blockquarantines.whole"): ""}
			if tc.steps != "" {
				files[filepath.Join(dir, "steps.txt")] = tc.steps
			}
			for i, l := range tc.logs {
				var b strings.Builder
				for _, e := range record(l...) {
					j, _ := json.Marshal(e)
					if e.Kind == "" {
						j = j[:20]
					}
					b.WriteString(events.Prefix + string(j) + "\n")
				}
				files[filepath.Join(dir, fmt.Sprintf("node-worker-a-node-%d.log", i+1))] = b.String()
			}
			labfake.WriteFiles(t, files)
			if o, err := PlannedEnd(dir, "main"); err != nil || string(o.Result) != tc.want {
				t.Errorf("PlannedEnd() = %+v, %v; want %s", o, err, tc.want)
			}
		})
	}
	// A watch cut short still shows a quarantine of A's block.
	for _, tc := range []struct {
		name, bqs string
		whole     bool
	}{
		{"no end marker", conflict, false},
		{"a torn last line", conflict + `{"type": "ADD`, true},
	} {
		dir := writeRun(t, nil, nil)
		writeState(t, dir, epochA, "PlannedEnd")
		files := map[string]string{filepath.Join(dir, "watch-blockquarantines.json"): tc.bqs}
		if tc.whole {
			files[filepath.Join(dir, "watch-blockquarantines.whole")] = ""
		}
		labfake.WriteFiles(t, files)
		if o, err := PlannedEnd(dir, "main"); err != nil || o.Result != "fail" {
			t.Errorf("PlannedEnd() with a BlockQuarantine and %s = %+v, %v; want fail", tc.name, o, err)
		}
	}
	for _, tc := range []struct {
		name, remove string // a file of the run to remove
		cut, resum   bool   // state.db cut to 8192 bytes, then its sum written again
		sum          string // when set, the .sha256 of state.db
		old          string // A's claim in handover.json
	}{
		{"no watch-blockquarantines.json", "watch-blockquarantines.json", false, false, "", claimA},
		{"a watch cut short", "watch-blockquarantines.whole", false, false, "", claimA},
		{"no sum of state.db", stateDB + ".sha256", false, false, "", claimA},
		{"the sum of another file", "", false, false, fmt.Sprintf("%x\n", sha256.Sum256([]byte("other"))), claimA},
		{"state.db changed after its sum", "", true, false, "", claimA},
		{"state.db cut short", "", true, true, "", claimA},
		{"the epoch of another claim", "", false, false, "", "c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, nil, nil)
			writeState(t, dir, epochA, "PlannedEnd")
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "watch-blockquarantines.json"): "", filepath.Join(dir, "watch-blockquarantines.whole"): "",
				filepath.Join(dir, "handover.json"): `{"block": "b-1", "old": "` + tc.old + `", "oldEpoch": "` + epochA + `"}`})
			if tc.remove != "" {
				if err := os.Remove(filepath.Join(dir, tc.remove)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.cut {
				if err := os.Truncate(filepath.Join(dir, stateDB), 8192); err != nil {
					t.Fatal(err)
				}
			}
			if tc.resum {
				writeSum(t, dir)
			}
			if tc.sum != "" {
				labfake.WriteFiles(t, map[string]string{filepath.Join(dir, stateDB+".sha256"): tc.sum})
			}
			if o, err := PlannedEnd(dir, "main"); err != nil || o.Result != "void" {
				t.Errorf("PlannedEnd() = %+v, %v; want void", o, err)
			}
		})
	}
	dir := writeRun(t, nil, nil)
	if err := os.WriteFile(filepath.Join(dir, "handover.json"), []byte(`{"block": "b-1", "old": "`+claimA+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if o, err := PlannedEnd(dir, "main"); err == nil {
		t.Errorf("PlannedEnd() with no epoch of A in handover.json = %+v, nil; want an error", o)
	}
}

// Without a BlockQuarantine in stale-sender, x04-a-planned-end fails only
// if the run shows that a forged packet reached the block.
func TestPlannedEndForged(t *testing.T) {
	end := event(3, 510, "heartbeat", `{}`) // row 20 begins at 500
	window := []events.Event{cleaningAt(1, 100), windowAt(2, 110, epochA), end}
	packet := []capture.UDP{forgedAt(112, "10.77.0.22:4000", "10.77.0.11:20000", 7)}
	for _, tc := range []struct {
		name   string
		record []events.Event
		udps   []capture.UDP
		lack   string  // a file that is removed
		row20  float64 // when it began, or 0 for 500
		forge  string  // forge.txt after its first line
		want   string
	}{
		{"a forged packet", window, packet, "", 0, "", "fail no BlockQuarantine of b-1, which 1 forged packets reached"},
		{"no forged packet", window, nil, "", 0, "", "void no BlockQuarantine of b-1"},
		{"no quiet window", []events.Event{window[0], event(2, 510, "heartbeat", `{}`)}, packet, "", 0, "", "void no BlockQuarantine of b-1"},
		{"no quiet window before the block left Cleaning", []events.Event{window[0], event(2, 130, "block-state", `{"block": "b-1", "to": "Cooling"}`), end}, packet, "", 0, "", "void no BlockQuarantine of b-1"},
		{"another epoch's quiet window", []events.Event{window[0], windowAt(2, 110, "e-b"), end}, packet, "", 0, "", "void no BlockQuarantine of b-1"},
		{"a packet after the block left Cleaning", append(slices.Clone(window[:2]), event(3, 111, "block-state", `{"block": "b-1", "to": "Available"}`), event(4, 510, "heartbeat", `{}`)), packet, "", 0, "", "void no BlockQuarantine of b-1"},
		{"an event lost", append(slices.Clone(window[:2]), event(4, 510, "heartbeat", `{}`)), packet, "", 0, "", "void the record of b-1 may lack an event: process p1 lost"},
		{"no forge.txt", window, packet, "forge.txt", 0, "", "void the forged packets are not all judged"},
		{"forge.txt cut in its last line", window, packet, "", 0, "sent 8 12", "fail no BlockQuarantine of b-1, which 1 forged packets reached"},
		{"a record that ends 1 s after the packet", append(slices.Clone(window[:2]), event(3, 113, "heartbeat", `{}`)), packet, "", 0, "", "void the record of b-1 may lack an event: it has no event later"},
		{"row 20 right after the packet", window, packet, "", 113, "", "void no BlockQuarantine of b-1, but the driver"},
		{"row 20 150 s after the window", window, packet, "", 260, "", "fail no BlockQuarantine of b-1"},
		{"no steps.txt", window, packet, "steps.txt", 0, "", "void open"},
		{"a log that cannot be read", window, packet, "", 0, "", "void node-worker-a-node-2.log has no event"},
		{"a watch cut short", window, packet, "watch-blockquarantines.whole", 0, "", "void the BlockQuarantine watch is not whole"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := isolationRun(t, tc.record, tc.udps)
			writeState(t, dir, epochA, "PlannedEnd")
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "forge.txt"): "sent 7 1120 2\n" + tc.forge,
				filepath.Join(dir, "watch-blockquarantines.json"): "", filepath.Join(dir, "watch-blockquarantines.whole"): ""})
			if tc.name == "a log that cannot be read" {
				labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "node-worker-a-node-2.log"): events.Prefix + "{\n"})
			}
			if tc.row20 != 0 {
				labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "steps.txt"): at(tc.row20).Format(time.RFC3339Nano) + " row 20\n"})
			}
			if tc.lack != "" {
				if err := os.Remove(filepath.Join(dir, tc.lack)); err != nil {
					t.Fatal(err)
				}
			}
			if o, err := PlannedEnd(dir, "stale-sender"); err != nil || !first(o, "x04-a-planned-end", tc.want) {
				t.Errorf("PlannedEnd() = %+v, %v; want %q", o, err, tc.want)
			}
		})
	}
}

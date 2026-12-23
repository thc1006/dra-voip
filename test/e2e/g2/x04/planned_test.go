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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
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
		return tx.AddEpoch(r, id, state.Epoch{Block: "ep-0123456789abcdef01234567", ClaimUID: claimA, BootID: "3f1d2c4b-5a69-4e7f-8a9b-0c1d2e3f4a5b", End: end})
	})
	if err := errors.Join(err, db.Close(), os.MkdirAll(filepath.Dir(filepath.Join(dir, stateDB)), 0o755),
		os.Rename(filepath.Join(node, state.DBName), filepath.Join(dir, stateDB))); err != nil {
		t.Fatal(err)
	}
	writeSum(t, dir)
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
			dir := writeRun(t, record(tc.record...), nil)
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

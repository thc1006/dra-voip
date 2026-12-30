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
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// Another process cleaned A's block for a claim before A's. The one that
// cleaned it after A's turn is the one whose record must outlast C's wait.
func TestTurnCleaner(t *testing.T) {
	goes := func(p string, at int64, from, to string) ev {
		return ev{p, at, "block-state", map[string]string{"block": "b-1", "from": from, "to": to}}
	}
	rec := record(goes("p0", 1, "Draining", "Cleaning"), goes("p0", 2, "Cooling", "Available"), ev{"p0", 3, "stop", nil},
		ev{"p1", 5, "prepare-result", map[string]string{"claim": claimA, "cdiID": "dra.voip/endpoint=a"}},
		goes("p1", 10, "Draining", "Cleaning"), goes("p1", 20, "Cleaning", "Quarantined"), ev{"p1", 60, "heartbeat", nil})
	if o := Order(Handover{Record: rec, Block: "b-1", Old: claimA, New: "c", Waits: true, Until: time.Unix(0, 50)}); o.Result != "holds" {
		t.Errorf("Order() = %+v, want holds", o)
	}
	dir := writeRun(t, rec, nil)
	writeWatch(t, dir, claimEvent(claimA, "b-1")+claimEvent(claimA, "")+
		`{"type": "MODIFIED", "object": {"metadata": {"namespace": "voip-ns2", "uid": "c", "ownerReferences": [{"kind": "Pod", "name": "relay-c"}]}}}`+"\n", true)
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "steps.txt"): time.Unix(0, 50).UTC().Format(time.RFC3339Nano) + " row 20\n"})
	if o, err := RefuseLayers(dir, "stale-sender"); err != nil || o.Result != "holds" {
		t.Errorf("RefuseLayers() = %+v, %v; want holds", o, err)
	}
}

// Every step planned after row 12 shows that the wait of row 12 is over.
func TestPlannedEndOpen(t *testing.T) {
	for _, row := range []string{"14", "20"} {
		dir := writeRun(t, record(ev{"p1", 10, "start", nil}, ev{"p1", 50, "heartbeat", nil}), nil)
		writeState(t, dir, epochA, "")
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "watch-blockquarantines.json"): "", filepath.Join(dir, "watch-blockquarantines.whole"): "",
			filepath.Join(dir, "steps.txt"): time.Unix(0, 40).UTC().Format(time.RFC3339Nano) + " row " + row + "\n"})
		if o, err := PlannedEnd(dir, "main"); err != nil || o.Result != "fail" {
			t.Errorf("PlannedEnd() of an open epoch in a run with row %s = %+v, %v; want fail", row, o, err)
		}
	}
}

// Only a grant intent gives C the block: an intent of another kind that
// names C does not.
func TestHoldsIntentKind(t *testing.T) {
	const claimC = "22222222-3333-4444-5555-666666666666"
	dir := t.TempDir()
	writeSample(t, dir, "0", "{}", claimA, "")
	path := filepath.Join(dir, "refused/0.db")
	db, err := state.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	err = state.Update(db, func(tx *state.LocalTx) error {
		return tx.WriteIntent("lab.10.77.0.11", ids.TxnID{1}, state.Intent{Kind: state.IntentAuthorize, State: state.IntentWritten,
			Body: state.IntentBody{Block: refusedBlock, ToState: "Starting", ClaimUID: claimC}})
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	if held, granted, err := holds(path, refusedBlock, claimC); held || granted || err != nil {
		t.Errorf("holds() = %t, %t, %v; want no hold and no grant of claim C", held, granted, err)
	}
}

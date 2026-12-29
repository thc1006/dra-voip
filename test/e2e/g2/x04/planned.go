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
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// stateDB is worker-a's state.db as hack/lab/g3.sh record copies it, with
// the node stopped, after the driver.
const stateDB = "record/g2/state-worker-a.db"

// PlannedEnd judges x04-a-planned-end: relay A's epoch, which
// handover.json names, ended PlannedEnd in worker-a's stateDB, and A's
// block was never Quarantined, in worker-a's record or as a
// BlockQuarantine. In stale-sender the block goes from Cleaning to
// Quarantined for CleaningEvidenceConflict instead, and a whole watch
// without that BlockQuarantine fails if a forged packet reached the block
// in A's quiet window and the driver watched for staleWatch from its
// start. No such packet or a shorter watch voids it, as does a record
// that is missing, lost an event or does not go on past the start of row
// 20, or of the last step without one, a steps.txt that cannot be read, a
// state.db that does not match its .sha256 or lacks the epoch of A's
// claim, an epoch still open in a run that stopped by row 12, where the
// driver waits for its end, or a BlockQuarantine watch that did not run
// to the end; a fail that the others show stands.
func PlannedEnd(dir, variant string) (g1.Observation, error) {
	var h struct{ Block, Old, OldEpoch string }
	if err := g2.ReadJSON(dir, "handover.json", &h); err != nil {
		return g1.Observation{}, err
	}
	if h.Block == "" || h.Old == "" || h.OldEpoch == "" {
		return g1.Observation{}, fmt.Errorf("handover.json names no block, or no claim or epoch of A")
	}
	var fails, voids []string
	record, errR := workerRecord(dir)
	if errR != nil {
		voids = append(voids, g0a.MaskText(dir, errR.Error()))
	}
	plan, err := Steps(variant)
	if err != nil {
		return g1.Observation{}, err
	}
	steps, at, errSteps := stepTimes(dir)
	past12 := slices.ContainsFunc(plan[slices.Index(plan, "12")+1:], func(r string) bool { return slices.Contains(steps, "row "+r) })
	ep, err := stateEpoch(filepath.Join(dir, stateDB), h.OldEpoch)
	switch {
	case err != nil:
		voids = append(voids, fmt.Sprintf("A's epoch's end is not judged: %v", g0a.MaskText(dir, err.Error())))
	case ep.ClaimUID != h.Old:
		voids = append(voids, fmt.Sprintf("epoch %s is of claim %s, not of A's %s", h.OldEpoch, ep.ClaimUID, h.Old))
	case ep.End == "" && !past12:
		voids = append(voids, "A's epoch did not end, but the run stopped before it had to, in row 12")
	case ep.End != "PlannedEnd":
		fails = append(fails, fmt.Sprintf("A's epoch %s ended %q, not PlannedEnd", h.OldEpoch, ep.End))
	}
	stale := variant == "stale-sender"
	for _, e := range record {
		var d struct{ Block, From, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != h.Block || d.To != "Quarantined" {
			continue
		}
		if !stale || d.From != "Cleaning" {
			fails = append(fails, fmt.Sprintf("%s went from %q to Quarantined in event %d of process %s", h.Block, d.From, e.Seq, e.Process))
		}
	}
	_, lost := g1.Whole(record)
	if lost != "" {
		voids = append(voids, fmt.Sprintf("the record of %s may lack an event: %s", h.Block, lost))
	}
	if errSteps != nil {
		voids = append(voids, g0a.MaskText(dir, errSteps.Error()))
	}
	row20 := slices.Index(steps, "row 20")
	if row20 >= 0 {
		at = at[:row20+1]
	}
	n := len(at)
	short := n > 0 && endedBefore(record, at[n-1])
	if short {
		voids = append(voids, fmt.Sprintf("the record of %s may lack an event: it has no event later than the step %q", h.Block, steps[n-1]))
	}
	bqs, err := g1.Watched[v1alpha1.BlockQuarantine](filepath.Join(dir, "watch-blockquarantines.json"))
	if err == nil {
		_, err = os.Stat(filepath.Join(dir, "watch-blockquarantines.whole"))
	}
	// A watch cut short voids, but a quarantine it shows still fails.
	unwatched := err != nil
	if unwatched {
		voids = append(voids, fmt.Sprintf("the BlockQuarantine watch is not whole: %v", g0a.MaskText(dir, err.Error())))
	}
	seen := map[string]bool{}
	for _, q := range bqs {
		if q.Spec.Block != h.Block || seen[q.Name] {
			continue
		}
		seen[q.Name] = true
		if !stale || q.Spec.Reason != "CleaningEvidenceConflict" || q.Spec.BlockState != "Cleaning" {
			fails = append(fails, fmt.Sprintf("BlockQuarantine %s holds %s in %s for %s", q.Name, h.Block, q.Spec.BlockState, q.Spec.Reason))
		}
	}
	if stale && len(seen) == 0 {
		from, to := quietWindow(record, h.Block, h.OldEpoch)
		n, err := forged(dir, h.Block, from, to)
		if err != nil {
			voids = append(voids, fmt.Sprintf("the forged packets are not all judged: %v", g0a.MaskText(dir, err.Error())))
		}
		switch {
		case n == 0 || from.IsZero():
			voids = append(voids, fmt.Sprintf("no BlockQuarantine of %s, and no forged packet is shown to have reached it in A's quiet window", h.Block))
		case row20 < 0 || at[row20].Sub(from) < staleWatch:
			voids = append(voids, fmt.Sprintf("no BlockQuarantine of %s, but the driver is not shown to have watched for %s from the start of A's quiet window", h.Block, staleWatch))
		case errR == nil && lost == "" && !short && !unwatched: // each is void above
			fails = append(fails, fmt.Sprintf("no BlockQuarantine of %s, which %d forged packets reached in A's quiet window", h.Block, n))
		}
	}
	return g1.NewObservation("x04-a-planned-end", fails, voids), nil
}

// stateEpoch returns epoch, in hex, from the state.db at path, which
// must match the SHA-256 that its VM read after the copy, in
// path.sha256.
func stateEpoch(path, epoch string) (state.Epoch, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return state.Epoch{}, err
	}
	sum, err := os.ReadFile(path + ".sha256")
	if err != nil {
		return state.Epoch{}, err
	}
	if strings.TrimSpace(string(sum)) != fmt.Sprintf("%x", sha256.Sum256(b)) {
		return state.Epoch{}, fmt.Errorf("%s differs from its .sha256", filepath.Base(path))
	}
	return readEpoch(path, epoch)
}

// readEpoch returns epoch, in hex, from the state.db at path.
func readEpoch(path, epoch string) (state.Epoch, error) {
	id, err := ids.ParseEpochID(epoch)
	if err != nil {
		return state.Epoch{}, err
	}
	var ep state.Epoch
	found := false
	err = viewRecords(path, func(tx *state.LocalTx, r string) error {
		e, ok, err := tx.Epoch(r, id)
		if ok && !found {
			ep, found = e, true
		}
		return err
	})
	if err == nil && !found {
		err = fmt.Errorf("no epoch %s in %s", epoch, filepath.Base(path))
	}
	return ep, err
}

// viewRecords calls view for each record of the state.db at path. A
// fault on a page bbolt maps, as in a file cut short, is an error.
func viewRecords(path string, view func(tx *state.LocalTx, record string) error) (err error) {
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%s: %v", filepath.Base(path), p)
		}
	}()
	db, err := bolt.Open(path, 0, &bolt.Options{ReadOnly: true, Timeout: time.Second})
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return state.View(db, func(tx *state.LocalTx) error {
		for _, r := range tx.Records() {
			if err := view(tx, r); err != nil {
				return err
			}
		}
		return nil
	})
}

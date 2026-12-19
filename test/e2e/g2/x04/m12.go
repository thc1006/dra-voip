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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// JudgeM12 judges the run of M12 in dir. handover.json names the block of
// the handover, the Claim UID of the relay that took it and that relay's
// call; node-worker-a.log is the log of dra-voip-node on worker-a,
// journal-worker-a-CLAIM.ng.journal the new relay's journal, and
// replies.jsonl ngsend's record of the replay. A handover that did not
// happen as X04's order asks leaves M12 nothing to judge: its
// precondition is void.
func JudgeM12(dir string) ([]g1.Observation, error) {
	b, err := os.ReadFile(filepath.Join(dir, "handover.json"))
	if err != nil {
		return nil, err
	}
	var h struct {
		Handover
		Call string `json:"call"`
	}
	if err := json.Unmarshal(b, &h); err != nil {
		return nil, fmt.Errorf("handover.json: %w", err)
	}
	if h.Block == "" || h.New == "" || h.Call == "" {
		return nil, fmt.Errorf("handover.json names no block, claim or call: %s", b)
	}
	f, err := os.Open(filepath.Join(dir, "node-worker-a.log"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only
	if h.Record, err = g1.ReadEvents(f); err != nil {
		return nil, fmt.Errorf("node-worker-a.log: %w", err)
	}
	records, err := journal.Records(filepath.Join(dir, "journal-worker-a-"+h.New+".ng.journal"))
	if err != nil {
		return nil, err
	}
	sent, err := replaySent(filepath.Join(dir, "replies.jsonl"))
	if err != nil {
		return nil, err
	}
	var voids []string
	if o := Order(h.Handover); o.Result != "holds" {
		voids = append(voids, fmt.Sprintf("x04-order: %s %v", o.Result, o.Reasons))
	}
	return []g1.Observation{g1.NewObservation("m12-precondition", nil, voids), journalClean(records, h.Call), sent}, nil
}

// replaySent judges m12-replay-sent from ngsend's record at path: void
// unless a request has a reply, as ngsend records a request also when its
// write failed, and without a reply the gate was not shown tried.
func replaySent(path string) (g1.Observation, error) {
	var voids []string
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		voids = append(voids, "no replies.jsonl: nothing was replayed")
		return g1.NewObservation("m12-replay-sent", nil, voids), nil
	}
	if err != nil {
		return g1.Observation{}, err
	}
	defer func() { _ = f.Close() }() // read-only
	var sent int
	for d := json.NewDecoder(f); d.More(); {
		var r struct{ Reply []byte }
		if err := d.Decode(&r); err != nil {
			return g1.Observation{}, fmt.Errorf("replies.jsonl: %w", err)
		}
		if len(r.Reply) > 0 {
			sent++
		}
	}
	if sent == 0 {
		voids = append(voids, "replies.jsonl records no request with a reply")
	}
	return g1.NewObservation("m12-replay-sent", nil, voids), nil
}

// journalClean judges m12-journal-clean: the new relay's gate journaled
// its own call and no other, so none of the old relay's requests got in.
func journalClean(records []journal.Record, call string) g1.Observation {
	var fails, voids []string
	if !slices.ContainsFunc(records, func(r journal.Record) bool { return r.CallID == call }) {
		voids = append(voids, fmt.Sprintf("the journal has no record of call %s", call))
	}
	if err := g2.Only(records, call); err != nil {
		fails = append(fails, err.Error())
	}
	return g1.NewObservation("m12-journal-clean", fails, voids)
}

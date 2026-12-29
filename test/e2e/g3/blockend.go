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

package g3

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// blockEnd reads what became of relay-1's block, which file block
// names, once the driver deleted relay-1's Pod. It fails when the
// node's log has the block Available after it was Quarantined, which v1
// never does, Available at the delete, when relay-1 still had it, or
// Available after the delete while the BYE to ua-b was lost, as
// cutLacks says: the call then has no evidence of its end, whether ua-b
// still sent or not. An Available without that proof is void. So is a
// log that does not start before the delete, is cut, lacks an event or
// has no Quarantined of the block, whose time end is, and a
// BlockQuarantine that is missing or has a reason that is not in
// reasons.
func blockEnd(dir string, at map[string]time.Time, reasons ...string) (fails, voids []string, end time.Time, err error) {
	b, err := os.ReadFile(filepath.Join(dir, "block"))
	if err != nil {
		return nil, nil, end, err
	}
	block := strings.TrimSpace(string(b))
	record, lacks := wholeEvents(filepath.Join(dir, "node-worker-a.log"))
	for _, m := range []string{"deleted", "gone", "read"} {
		if _, ok := at[m]; !ok {
			voids = append(voids, "the driver did not get to "+m)
		}
	}
	if lacks != "" {
		voids = append(voids, lacks)
	}
	// The log is of the running container only, so one that started after
	// the delete may have missed the end.
	if len(record) == 0 || !time.Unix(0, record[0].Realtime).Before(at["deleted"]) {
		voids = append(voids, "the node's log does not start before relay-1's delete")
	}
	quarantined, freed := false, ""
	for _, e := range record {
		var d struct{ Block, From, To string }
		if json.Unmarshal(e.Data, &d) != nil || e.Kind != "block-state" || d.Block != block || d.From == "" {
			continue
		}
		t := time.Unix(0, e.Realtime)
		deleted := !at["deleted"].IsZero() && !t.Before(at["deleted"])
		available := fmt.Sprintf("%s was Available at %s", block, t.UTC())
		if !deleted {
			freed = ""
		}
		switch {
		case d.To == "Quarantined":
			quarantined = true
			if deleted && end.IsZero() {
				end = t
			}
		case d.To != "Available":
		case quarantined || d.From == "Quarantined":
			fails = append(fails, available+", after it was Quarantined")
		case deleted:
			if lacks := cutLacks(filepath.Join(dir, "call"), "ua-b", t); len(lacks) > 0 {
				voids = append(voids, available+", but "+strings.Join(lacks, ", and "))
			} else {
				fails = append(fails, available+", though the BYE to ua-b was lost")
			}
		default:
			freed = available
		}
	}
	// A lost line may have given the block to relay-1 after that.
	if freed != "" && lacks == "" && !at["deleted"].IsZero() {
		fails = append(fails, freed+", before relay-1's delete")
	}
	if end.IsZero() {
		return fails, append(voids, "the log shows no Quarantined "+block), end, nil
	}
	var quarantines v1alpha1.BlockQuarantineList
	if err := readJSON(filepath.Join(dir, "blockquarantines.json"), &quarantines); err != nil {
		voids = append(voids, err.Error())
	}
	var got []string
	for _, q := range quarantines.Items {
		if q.Spec.Block == block {
			got = append(got, q.Spec.Reason)
		}
	}
	if len(got) != 1 || !slices.Contains(reasons, got[0]) {
		voids = append(voids, fmt.Sprintf("the BlockQuarantines of %s have the reasons %q, want one of %q", block, got, reasons))
	}
	return fails, voids, end, nil
}

// wholeEvents reads the events of dra-voip-node in file, and says when
// they are not all those of one process from its start.
func wholeEvents(file string) (record []events.Event, lacks string) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err.Error()
	}
	// The lines around a bad one still count.
	lines := b[:bytes.LastIndexByte(b, '\n')+1]
	for l := range bytes.Lines(lines) {
		e, err := g1.ReadEvents(bytes.NewReader(l))
		if err != nil {
			lacks = err.Error()
		}
		record = append(record, e...)
	}
	if lacks != "" {
		return record, lacks
	}
	for i, e := range record {
		if e.Seq != uint64(i+1) || e.Process != record[0].Process {
			return record, fmt.Sprintf("%s has event %d of process %q in place %d", filepath.Base(file), e.Seq, e.Process, i+1)
		}
	}
	if len(lines) < len(b) {
		return record, filepath.Base(file) + " ends in a cut line"
	}
	return record, ""
}

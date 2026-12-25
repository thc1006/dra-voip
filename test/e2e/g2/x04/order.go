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
	"fmt"
	"math"
	"slices"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Handover is what worker-a's dra-voip-node recorded of a handover of
// Block to the relay of claim New, in each of its processes of one boot.
// When Waits is set, New must still wait for Block at the record's end.
type Handover struct {
	Record []events.Event `json:"-"`
	Block  string         `json:"block"`
	New    string         `json:"new"`
	Waits  bool           `json:"-"`
}

// whole returns the boottime up to which no process of record lost an
// event, and why: a gap in a process's sequence numbers, or a process,
// not the last, that wrote no stop. A record of two boots is whole
// nowhere.
func whole(record []events.Event) (int64, string) {
	complete, lost := int64(math.MaxInt64), ""
	seq, last, stopped := map[string]uint64{}, map[string]int64{}, map[string]bool{}
	var procs []string
	for _, e := range record {
		if e.BootID != record[0].BootID {
			return math.MinInt64, fmt.Sprintf("the record holds boots %s and %s", record[0].BootID, e.BootID)
		}
		if e.Seq != seq[e.Process]+1 && last[e.Process] < complete {
			complete, lost = last[e.Process], fmt.Sprintf("process %s lost the events before its event %d", e.Process, e.Seq)
		}
		if seq[e.Process] == 0 {
			procs = append(procs, e.Process)
		}
		seq[e.Process], last[e.Process] = e.Seq, e.Boottime
		stopped[e.Process] = stopped[e.Process] || e.Kind == "stop"
	}
	// The log of a process that wrote no stop may have ended before the
	// process did; the last process still runs.
	for i, p := range procs[:max(len(procs)-1, 0)] {
		if !stopped[p] && last[p] < complete {
			complete, lost = last[p], fmt.Sprintf("process %s wrote no stop event before process %s", p, procs[i+1])
		}
	}
	return complete, lost
}

// Order judges x04-order: New's first successful Prepare and its first
// AuthorizeStart OK each come after Block was first Available again
// after its first Cleaning. All are worker-a's CLOCK_BOOTTIME, so no
// clock offset enters. Each step is judged alone, on the part of the
// record that runs from each process's first event without a lost one,
// and up to the last event of a process that wrote no stop before the
// next; a step after that part, or not in the record, voids it. A record
// of two boots voids it. When New must still wait, only a lost event
// voids a step that is not in the record.
func Order(h Handover) g1.Observation {
	var fails, voids []string
	var cleanings, availables []int64
	var prepared, authorized int64
	for _, e := range h.Record {
		if e.BootID != h.Record[0].BootID {
			voids = append(voids, fmt.Sprintf("event %d of process %s is of boot %s, not %s", e.Seq, e.Process, e.BootID, h.Record[0].BootID))
			return g1.NewObservation("x04-order", nil, voids)
		}
		var d struct{ Block, To, Claim, CDIID, Result string }
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "block-state" && d.Block == h.Block && d.To == "Cleaning":
			cleanings = append(cleanings, e.Boottime)
		case e.Kind == "block-state" && d.Block == h.Block && d.To == "Available":
			availables = append(availables, e.Boottime)
		case e.Kind == "prepare-result" && d.Claim == h.New && d.CDIID != "" && prepared == 0:
			prepared = e.Boottime
		case e.Kind == "authorize-result" && d.Claim == h.New && d.Result == "OK" && authorized == 0:
			authorized = e.Boottime
		}
	}
	complete, lost := whole(h.Record)
	var available int64
	if len(cleanings) > 0 {
		if i := slices.IndexFunc(availables, func(at int64) bool { return at > cleanings[0] }); i >= 0 {
			available = availables[i]
		}
	}
	for _, step := range []struct {
		name string
		at   int64
	}{{"Prepare", prepared}, {"AuthorizeStart", authorized}} {
		switch {
		case step.at == 0 && h.Waits && lost == "":
		case step.at == 0 && h.Waits:
			voids = append(voids, fmt.Sprintf("the record may lack a %s of claim %s: %s", step.name, h.New, lost))
		case step.at == 0:
			voids = append(voids, fmt.Sprintf("the record has no %s of claim %s that succeeded", step.name, h.New))
		case step.at > complete:
			voids = append(voids, fmt.Sprintf("%s of claim %s came after %s", step.name, h.New, lost))
		case available == 0:
			fails = append(fails, fmt.Sprintf("%s of claim %s succeeded, and %s was never Available again", step.name, h.New, h.Block))
		case step.at <= available:
			fails = append(fails, fmt.Sprintf("%s of claim %s succeeded at boottime %d, before %s was Available again at %d", step.name, h.New, step.at, h.Block, available))
		}
	}
	return g1.NewObservation("x04-order", fails, voids)
}

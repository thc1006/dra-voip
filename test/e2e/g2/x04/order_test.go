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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
)

// ev is one event of a record in boot "b1", by process and boottime.
type ev struct {
	process  string
	boottime int64
	kind     string
	data     map[string]string
}

// record numbers evs from 1 in each process, as a node writes them, with
// a realtime clock that began at the boot.
func record(evs ...ev) []events.Event {
	seq := map[string]uint64{}
	var out []events.Event
	for _, e := range evs {
		seq[e.process]++
		d, _ := json.Marshal(e.data)
		out = append(out, events.Event{Seq: seq[e.process], Process: e.process, BootID: "b1", Boottime: e.boottime, Realtime: e.boottime, Kind: e.kind, Data: d})
	}
	return out
}

func TestOrder(t *testing.T) {
	state := func(p string, at int64, block, to string) ev {
		return ev{p, at, "block-state", map[string]string{"block": block, "to": to}}
	}
	prepare := func(p string, at int64, claim string) ev {
		return ev{p, at, "prepare-result", map[string]string{"claim": claim, "cdiID": "dra.voip/endpoint=" + claim}}
	}
	authorize := func(p string, at int64, claim, result string) ev {
		return ev{p, at, "authorize-result", map[string]string{"claim": claim, "result": result}}
	}
	refused := ev{"p2", 40, "prepare-result", map[string]string{"claim": "c", "error": "block b-1 is Cooling"}}
	// A holds b-1 from its first Available; C takes it over at the second.
	// p1 is the node process that ran until a restart.
	unstopped := []ev{state("p1", 5, "b-2", "Cleaning"), state("p1", 7, "b-1", "Available"), prepare("p1", 8, "a"), authorize("p1", 9, "a", "OK"), state("p1", 10, "b-1", "Cleaning")}
	before := append(slices.Clone(unstopped), ev{"p1", 11, "stop", nil})
	after := []ev{refused, authorize("p2", 45, "c", "Unavailable"), state("p2", 50, "b-1", "Available"), prepare("p2", 60, "c"), authorize("p2", 70, "c", "OK"),
		prepare("p2", 75, "c"), state("p2", 85, "b-1", "Cleaning"), state("p2", 90, "b-1", "Available")}
	otherBoot := record(slices.Concat(before, after)...)
	otherBoot[0].BootID = "b0"
	// lose drops the event at index i, as a failed write loses it.
	lose := func(r []events.Event, i int) []events.Event { return slices.Delete(r, i, i+1) }
	rotated := record(slices.Concat(before, after)...)
	for i := range rotated {
		rotated[i].Seq += 40
	}
	// p1 lost its first 40 events and wrote no stop before p2; its own
	// last event must not undo the loss.
	headless := record(state("p1", 10, "b-1", "Cleaning"), state("p1", 50, "b-1", "Available"), prepare("p1", 60, "c"), authorize("p1", 70, "c", "OK"),
		state("p1", 80, "b-2", "Cleaning"), state("p2", 90, "b-2", "Available"))
	for i := range 5 {
		headless[i].Seq += 40
	}
	earlyBoot := record(slices.Concat(before, []ev{prepare("p2", 45, "c"), state("p2", 50, "b-1", "Available"), authorize("p2", 70, "c", "OK")})...)
	earlyBoot[len(earlyBoot)-1].BootID = "b2"
	for _, tc := range []struct {
		name   string
		record []events.Event
		want   string
	}{
		{"handed over", record(slices.Concat(before, after)...), "holds"},
		{"prepared at available", record(slices.Concat(before, []ev{state("p2", 50, "b-1", "Available"), prepare("p2", 50, "c"), authorize("p2", 70, "c", "OK")})...), "fail"},
		{"prepared before and after", record(slices.Concat(before, []ev{prepare("p2", 45, "c"), state("p2", 50, "b-1", "Available"), prepare("p2", 60, "c"), authorize("p2", 70, "c", "OK")})...), "fail"},
		{"authorized before and after", record(slices.Concat(before, []ev{authorize("p2", 45, "c", "OK"), state("p2", 50, "b-1", "Available"), prepare("p2", 60, "c"), authorize("p2", 70, "c", "OK")})...), "fail"},
		{"authorized early, never prepared", record(state("p1", 10, "b-1", "Cleaning"), authorize("p1", 45, "c", "OK"), state("p1", 50, "b-1", "Available")), "fail"},
		{"never available again", record(slices.Concat(before, []ev{prepare("p2", 60, "c"), authorize("p2", 70, "c", "OK")})...), "fail"},
		{"another block cleaned", record(state("p1", 5, "b-2", "Cleaning"), state("p1", 7, "b-1", "Available"), prepare("p1", 60, "c"), authorize("p1", 70, "c", "OK")), "fail"},
		{"another block available", record(slices.Concat(before, []ev{state("p2", 50, "b-2", "Available"), prepare("p2", 60, "c"), authorize("p2", 70, "c", "OK")})...), "fail"},
		{"never prepared", record(slices.Concat(before, []ev{refused, state("p2", 50, "b-1", "Available"), authorize("p2", 70, "c", "OK")})...), "void"},
		{"never authorized", record(slices.Concat(before, []ev{state("p2", 50, "b-1", "Available"), prepare("p2", 60, "c")})...), "void"},
		{"no stop before the next process", record(slices.Concat(unstopped, after)...), "void"},
		{"no stop, authorized early before its last event", record(slices.Concat(unstopped, []ev{authorize("p1", 45, "c", "OK"), state("p1", 50, "b-1", "Available"),
			prepare("p2", 60, "c"), authorize("p2", 70, "c", "OK")})...), "fail"},
		{"other boot", otherBoot, "void"},
		{"boot change after an early Prepare", earlyBoot, "void"},
		{"early Prepare lost", lose(record(slices.Concat(before, []ev{refused, prepare("p2", 45, "c"), state("p2", 50, "b-1", "Available"), prepare("p2", 60, "c"), authorize("p2", 70, "c", "OK")})...), 7), "void"},
		{"head lost", rotated, "void"},
		{"head lost, no stop, a next process", headless, "void"},
		{"lost twice", lose(lose(record(slices.Concat(before, []ev{refused, prepare("p2", 45, "c"), state("p2", 50, "b-1", "Available"), prepare("p2", 60, "c"), authorize("p2", 70, "c", "OK"),
			state("p2", 85, "b-1", "Cleaning"), state("p2", 87, "b-2", "Available"), state("p2", 90, "b-1", "Available")})...), 12), 7), "void"},
		{"Available lost", lose(record(slices.Concat(before, []ev{refused, state("p2", 50, "b-1", "Available"), prepare("p2", 60, "c"), authorize("p2", 70, "c", "OK"), state("p2", 85, "b-1", "Cleaning"), state("p2", 90, "b-1", "Available")})...), 7), "void"},
		{"lost after AuthorizeStart", lose(record(slices.Concat(before, after)...), 11), "holds"},
		{"early, lost after AuthorizeStart", lose(record(slices.Concat(before, []ev{prepare("p2", 45, "c"), state("p2", 50, "b-1", "Available"), authorize("p2", 70, "c", "OK"), state("p2", 85, "b-1", "Cleaning"), state("p2", 90, "b-1", "Available")})...), 9), "fail"},
		{"early, lost before AuthorizeStart", lose(record(slices.Concat(before, []ev{prepare("p2", 45, "c"), state("p2", 50, "b-1", "Available"), state("p2", 55, "b-2", "Cleaning"), authorize("p2", 70, "c", "OK")})...), 8), "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := Order(Handover{Record: tc.record, Block: "b-1", New: "c"})
			if o.Kind != "x04-order" || string(o.Result) != tc.want {
				t.Errorf("Order() = %s %s %q, want x04-order %s", o.Kind, o.Result, o.Reasons, tc.want)
			}
		})
	}
	// C still waits at the end, as in stale-sender.
	quarantined := append(slices.Clone(before), state("p2", 30, "b-1", "Quarantined"), state("p2", 40, "b-2", "Cleaning"), state("p2", 55, "b-2", "Cooling"))
	unquarantined := slices.Clone(quarantined)
	unquarantined[len(before)] = state("p2", 30, "b-2", "Quarantined")
	first := slices.Clone(quarantined)
	first[0] = state("p1", 5, "b-1", "Quarantined")
	first[len(before)] = state("p2", 30, "b-1", "Cooling")
	for _, tc := range []struct {
		name   string
		record []events.Event
		want   string
	}{
		{"never prepared", record(quarantined...), "holds"},
		{"prepared", record(append(quarantined, prepare("p2", 60, "c"))...), "fail"},
		{"authorized", record(append(quarantined, authorize("p2", 60, "c", "OK"))...), "fail"},
		{"Available and prepared after the quarantine", record(append(quarantined, state("p2", 58, "b-1", "Available"), prepare("p2", 60, "c"))...), "fail"},
		{"prepared after a lost event", lose(record(append(quarantined, prepare("p2", 60, "c"))...), len(before)+1), "fail"},
		// The block came back, C had it, and it was quarantined after C.
		{"quarantined after C", record(slices.Concat(before, []ev{state("p2", 20, "b-1", "Available"), prepare("p2", 25, "c"), state("p2", 28, "b-1", "Cleaning")}, quarantined[len(before):])...), "void"},
		{"what came after Cleaning lost", lose(record(slices.Concat(before, []ev{state("p2", 20, "b-1", "Available")}, quarantined[len(before):])...), len(before)), "void"},
		{"what came after Cleaning lost, and prepared", lose(record(slices.Concat(before, []ev{state("p2", 20, "b-1", "Available")}, quarantined[len(before):], []ev{prepare("p2", 60, "c")})...), len(before)), "void"},
		{"an event lost", lose(record(quarantined...), len(before)+1), "void"},
		{"no event at all", nil, "void"},
		{"the block never quarantined", record(unquarantined...), "void"},
		{"the block quarantined before its Cleaning only", record(first...), "void"},
		{"the record ended before the wait", record(quarantined[:len(quarantined)-1]...), "void"},
	} {
		if o := Order(Handover{Record: tc.record, Block: "b-1", New: "c", Waits: true, Until: time.Unix(0, 50)}); string(o.Result) != tc.want {
			t.Errorf("Order() with C waiting, %s = %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
	if o := Order(Handover{Record: record(quarantined...), Block: "b-1", New: "c", Waits: true, Until: time.Unix(0, 50), Holes: []string{"no C"}}); o.Result != "void" {
		t.Errorf("Order() with C waiting and a hole = %s %q, want void", o.Result, o.Reasons)
	}
}

// TestOrderUnread has a record that may lack a process. A step is too
// early only if that process cannot have made the block Available.
func TestOrderUnread(t *testing.T) {
	cleaning := ev{"p1", 10, "block-state", map[string]string{"block": "b-1", "to": "Cleaning"}}
	available := ev{"p1", 20, "block-state", map[string]string{"block": "b-1", "to": "Available"}}
	taken := func(p string, at int64) []ev {
		return []ev{{p, at, "prepare-result", map[string]string{"claim": "c", "cdiID": "x"}}, {p, at + 1, "authorize-result", map[string]string{"claim": "c", "result": "OK"}}}
	}
	for _, tc := range []struct {
		name, want string
		record     []ev
	}{
		{"in Cleaning", "fail", append([]ev{cleaning}, taken("p1", 15)...)},
		{"in Cleaning, by the next process", "void", append([]ev{cleaning, {"p1", 12, "stop", nil}}, taken("p2", 15)...)},
		{"no Cleaning", "void", taken("p1", 15)},
		{"in another block's Cleaning", "void", append([]ev{{"p1", 10, "block-state", map[string]string{"block": "b-2", "to": "Cleaning"}}}, taken("p1", 15)...)},
		{"before a Cleaning", "void", append(taken("p1", 5), cleaning)},
		{"handed over", "void", append([]ev{cleaning, available}, taken("p1", 25)...)},
	} {
		o := Order(Handover{Record: record(tc.record...), Unread: "a log has no event", Block: "b-1", New: "c"})
		if string(o.Result) != tc.want || !strings.Contains(fmt.Sprint(o.Reasons), "a log has no event") {
			t.Errorf("Order() of a step %s = %+v; want %s beside the unread log", tc.name, o, tc.want)
		}
	}
	// A missing process may have made the block Available before a quarantine
	// too. If one process logged the Cleaning and the quarantine, C fails if it
	// takes the block after that Cleaning, whatever came between.
	quarantined := func(p string) ev {
		return ev{p, 12, "block-state", map[string]string{"block": "b-1", "to": "Quarantined"}}
	}
	for _, tc := range []struct {
		name, want string
		record     []ev
	}{
		{"after the quarantine", "fail", append([]ev{cleaning, quarantined("p1"), available}, taken("p1", 25)...)},
		{"after another process's quarantine", "void", append([]ev{cleaning, {"p1", 11, "stop", nil}, quarantined("p2")}, taken("p2", 25)...)},
		{"before the Cleaning", "void", append(taken("p1", 5), cleaning, quarantined("p1"))},
	} {
		if o := Order(Handover{Record: record(tc.record...), Unread: "a log has no event", Block: "b-1", New: "c", Waits: true, Until: time.Unix(0, 10)}); string(o.Result) != tc.want {
			t.Errorf("Order() with C waiting, of a step %s = %+v; want %s", tc.name, o, tc.want)
		}
	}
}

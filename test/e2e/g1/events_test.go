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

package g1

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// processBefore is the record of a process that a restart ended.
func processBefore() []events.Event {
	r := record("start", `{}`, "register", `{}`)
	for i := range r {
		r[i].Realtime = -1
	}
	return r
}

// A restart of dra-voip-node before the events that a judge reads changes
// neither a run that holds nor one that fails.
func TestRestartBefore(t *testing.T) {
	for name, judge := range map[string]func(earlier []events.Event, bad bool) Observation{
		"DelOrder": func(earlier []events.Event, bad bool) Observation {
			r := round()
			if bad {
				r[20], r[21] = "publish-resources", noTaint
			}
			return DelOrder(append(earlier, record(r...)...), "b0", "c3")
		},
		"NoInherit": func(earlier []events.Event, bad bool) Observation {
			r := renamed()
			if bad {
				unprepareOldFails(&r)
			}
			r.Record = append(earlier, r.Record...)
			return NoInherit(r)
		},
		"RejectUntilAvailable": func(earlier []events.Event, bad bool) Observation {
			f := forced()
			if bad {
				f.Record[3].Data = f.Record[5].Data
			}
			f.Record = append(earlier, f.Record...)
			return RejectUntilAvailable(f)
		},
		"FilesFirst": func(earlier []events.Event, bad bool) Observation {
			f := faulted()
			if bad {
				f.Record[0].Data = f.Record[1].Data
			}
			f.Record = append(earlier, f.Record...)
			return FilesFirst(f)[0]
		},
		"OwnEffects": func(earlier []events.Event, bad bool) Observation {
			u := unprepared1()
			if bad {
				unprepareFails(&u)
			}
			u.Record = append(earlier, u.Record...)
			return OwnEffects(u)
		},
		"AdminPrepare": func(earlier []events.Event, bad bool) Observation {
			a := admin()
			if bad {
				a.Record[2].Data = json.RawMessage(`{"claim":"c2","cdiID":"dra.voip/endpoint=claim-c2"}`)
			}
			a.Record = append(earlier, a.Record...)
			return AdminPrepare(a)
		},
	} {
		if o := judge(processBefore(), false); o.Result != "holds" {
			t.Errorf("%s, a run that holds: got %s %q", name, o.Result, o.Reasons)
		}
		if o := judge(processBefore(), true); o.Result != "fail" {
			t.Errorf("%s, a run that fails: got %s %q", name, o.Result, o.Reasons)
		}
	}
}

// The events of a process that a restart began follow those before them,
// whatever their sequence numbers.
func TestRestartBetween(t *testing.T) {
	const refused, prepared = `{"claim":"c3","error":"BlockNotAvailable: block b0 is Cooling"}`, `{"claim":"c3","cdiID":"dra.voip/endpoint=claim-c3"}`
	freed := record("start", `{}`, "register", `{}`, "block-state", `{"block":"b0","from":"Starting","to":"Cleaning"}`)
	unprepared := record("start", `{}`, "prepare-result", refused, "unprepare-result", `{"claim":"c1"}`)
	early := round()
	early[20], early[21] = "publish-resources", noTaint
	for _, tc := range []struct {
		name string
		got  Observation
		want runjson.JudgmentResult
	}{
		{"refused after the restart", SecondLayer(append(freed, record("prepare-result", refused, "block-state", cooled)...), "b0", "c3"), "holds"},
		{"prepared after the restart, before Available", SecondLayer(append(freed, record("prepare-result", prepared, "block-state", cooled)...), "b0", "c3"), "fail"},
		{"released, then prepared after the restart", StaleHolder(append(unprepared, record("prepare-result", prepared)...), "b0", "c1", "c3", 1), "holds"},
		{"published without a taint, then Available after the restart", DelOrder(append(record(early[:22]...), record(early[22:]...)...), "b0", "c3"), "fail"},
	} {
		if tc.got.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, tc.got.Result, tc.got.Reasons, tc.want)
		}
	}
}

func TestReadEvents(t *testing.T) {
	log := `time=x level=INFO msg="self check"
dravoip-event {"seq":1,"bootID":"b","boottime":5,"realtime":6,"kind":"register","data":{"node":"w"}}
dravoip-event {"seq":2,"bootID":"b","boottime":7,"realtime":8,"kind":"block-state","data":{"block":"b0"}}
`
	got, err := ReadEvents(strings.NewReader(log))
	if err != nil || len(got) != 2 || got[0].Kind != "register" || got[1].Seq != 2 || string(got[1].Data) != `{"block":"b0"}` {
		t.Fatalf("ReadEvents: got %+v, %v", got, err)
	}
	if _, err := ReadEvents(strings.NewReader("dravoip-event {\"seq\":\n")); err == nil {
		t.Error("ReadEvents read a cut event line")
	}
	for _, tc := range []struct {
		name, log string
		events    int
	}{
		{"kubelet's error", `failed to open log file "0.log"`, 0},
		{"kubelet's error after two events", log + `failed to open log file "0.log"`, 2},
		{"killed while it wrote an event", log + `dravoip-event {"seq":3,"bootID":"b","ki`, 2},
		{"killed before it wrote the newline", log + `dravoip-event {"seq":3,"bootID":"b","kind":"stop"}`, 2},
	} {
		if got, err := ReadEvents(strings.NewReader(tc.log)); err == nil || len(got) != tc.events {
			t.Errorf("%s: ReadEvents: %d events, %v, want %d and an error", tc.name, len(got), err, tc.events)
		}
	}
	// The observer's record after a hard reset of worker-a, as the lab
	// left it on 2026-12-10.
	reset := "dravoip-event {\"seq\":9,\"bootID\":\"old\",\"kind\":\"inotify\",\"data\":{}}\n" + strings.Repeat("\x00", 1325) +
		"dravoip-event {\"seq\":1,\"bootID\":\"new\",\"kind\":\"start\",\"data\":{}}\n"
	if got, err := ReadEvents(strings.NewReader(reset)); err != nil || len(got) != 2 || got[1].BootID != "new" || got[1].Seq != 1 {
		t.Errorf("ReadEvents after zeros: got %+v, %v", got, err)
	}
}

func TestWhole(t *testing.T) {
	ev := func(boot, process string, seq uint64, boottime int64, kind string) events.Event {
		return events.Event{BootID: boot, Process: process, Seq: seq, Boottime: boottime, Kind: kind}
	}
	for _, tc := range []struct {
		name   string
		record []events.Event
		until  int64
		why    string
	}{
		{"one process", []events.Event{ev("b", "p", 1, 10, "register"), ev("b", "p", 2, 20, "socket-set")}, math.MaxInt64, ""},
		{"stopped, then another", []events.Event{ev("b", "p", 1, 10, "stop"), ev("b", "q", 1, 20, "register")}, math.MaxInt64, ""},
		{"no events", nil, math.MinInt64, "no events"},
		{"first event lost", []events.Event{ev("b", "p", 2, 20, "socket-set")}, 0, "before its event 2"},
		{"event 2 lost", []events.Event{ev("b", "p", 1, 10, "register"), ev("b", "p", 3, 30, "socket-set")}, 10, "before its event 3"},
		{"no stop, then another", []events.Event{ev("b", "p", 1, 10, "register"), ev("b", "q", 1, 20, "register")}, 10, "no stop event"},
		{"two losses", []events.Event{ev("b", "p", 1, 10, "register"), ev("b", "p", 3, 30, "socket-set"), ev("b", "p", 5, 50, "stop")}, 10, "before its event 3"},
		{"newest process first", []events.Event{ev("b", "q", 1, 20, "register"), ev("b", "p", 1, 10, "stop")}, math.MaxInt64, ""},
		{"newest process first, the old one cut", []events.Event{ev("b", "q", 1, 20, "register"), ev("b", "p", 1, 10, "register")}, 10, "no stop event"},
		{"two boots", []events.Event{ev("b", "p", 1, 10, "stop"), ev("c", "q", 1, 5, "register")}, math.MinInt64, "boots b and c"},
	} {
		if until, why := Whole(tc.record); until != tc.until || !strings.Contains(why, tc.why) || (why == "") != (tc.why == "") {
			t.Errorf("%s: Whole = %d, %q; want %d and %q", tc.name, until, why, tc.until, tc.why)
		}
	}
}

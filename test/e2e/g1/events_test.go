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
	"math"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/events"
)

func TestReadEvents(t *testing.T) {
	log := `time=x level=INFO msg="self check"
dravoip-event {"seq":1,"bootID":"b","boottime":5,"realtime":6,"kind":"register","data":{"node":"w"}}
dravoip-event {"seq":2,"bootID":"b","boottime":7,"realtime":8,"kind":"block-state","data":{"block":"b0"}}
`
	got, err := ReadEvents(strings.NewReader(log))
	if err != nil || len(got) != 2 || got[0].Kind != "register" || got[1].Seq != 2 || string(got[1].Data) != `{"block":"b0"}` {
		t.Fatalf("ReadEvents: got %+v, %v", got, err)
	}
	if got, err := ReadEvents(strings.NewReader(log + "dravoip-event {\"seq\":\n")); err == nil || len(got) != 2 {
		t.Errorf("ReadEvents of a cut event line: %d events, %v, want the 2 before it and an error", len(got), err)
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

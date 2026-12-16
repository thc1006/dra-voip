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

package g0b

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The test records are written here in the format of virsh event --loop
// --timestamp of libvirt v11.3.0 under LC_ALL=C, not copied from a lab.
const ua2 = "dravoip-lab-ua-2"

func ev(ts, rest string) string {
	return "2026-12-07 09:00:" + ts + "+0000: event " + rest + "\n"
}

func TestParseDomainEventLines(t *testing.T) {
	in := ev("01.250", "'lifecycle' for domain '"+ua2+"': Suspended Paused") +
		ev("02.000", "'lifecycle' for domain '"+ua2+"': Resumed Unpaused") +
		ev("03.000", "'rtc-change' for domain '"+ua2+"': 3600") +
		ev("04.000", "'lifecycle' for domain '"+ua2+"': Suspended I/O Error") +
		ev("05.000", "'reboot' for domain '"+ua2+"'")
	l, err := ParseDomainEvents(strings.NewReader(in), ua2, MonitorURI)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Events) != 5 {
		t.Fatalf("events %+v", l.Events)
	}
	want := DomainEvent{At: time.Date(2026, 12, 7, 9, 0, 1, 250e6, time.UTC), Domain: ua2, Kind: "lifecycle", Event: "Suspended", Detail: "Paused"}
	if e := l.Events[0]; !e.At.Equal(want.At) || e.Domain != want.Domain || e.Kind != want.Kind || e.Event != want.Event || e.Detail != want.Detail {
		t.Errorf("first event %+v, want %+v", e, want)
	}
	if e := l.Events[3]; e.Event != "Suspended" || e.Detail != "I/O Error" {
		t.Errorf("a detail with a space: %+v", e)
	}
	if e := l.Events[2]; e.Kind != "rtc-change" || e.Detail != "3600" {
		t.Errorf("rtc-change: %+v", e)
	}
	if e := l.Events[4]; e.Kind != "reboot" || e.Event != "" || e.Detail != "" {
		t.Errorf("an event with no detail: %+v", e)
	}
}

func TestClockRelevant(t *testing.T) {
	lc := func(event, detail string) DomainEvent {
		return DomainEvent{Domain: ua2, Kind: "lifecycle", Event: event, Detail: detail}
	}
	for _, tc := range []struct {
		name string
		ev   []DomainEvent
		want int
	}{
		{"pause and resume", []DomainEvent{lc("Suspended", "Paused"), lc("Resumed", "Unpaused")}, 2},
		{"rtc-change only", []DomainEvent{{Domain: ua2, Kind: "rtc-change", Detail: "3600"}}, 0},
		{"start and stop", []DomainEvent{lc("Started", "Booted"), lc("Stopped", "Shutdown"), lc("Shutdown", "Finished")}, 0},
		{"PM suspend", []DomainEvent{lc("PMSuspended", "Memory")}, 1},
		// Migration is counted from libvirt's source only; no lab run has
		// made one yet, so its form is still to be checked on the lab.
		{"migrated", []DomainEvent{lc("Started", "Migrated"), lc("Stopped", "Migrated"), lc("Suspended", "Migrated")}, 3},
		{"not lifecycle", []DomainEvent{{Domain: ua2, Kind: "job-completed", Detail: "Migrated"}}, 0},
		// Back from saved memory or a snapshot: the guest clock goes back,
		// the boot ID stays.
		{"started restored", []DomainEvent{lc("Started", "Restored")}, 1},
		{"started from snapshot", []DomainEvent{lc("Started", "Snapshot")}, 1},
		{"started on wakeup", []DomainEvent{lc("Started", "Event wakeup")}, 1},
		{"stopped saved", []DomainEvent{lc("Stopped", "Saved")}, 1},
		{"stopped for snapshot", []DomainEvent{lc("Stopped", "Snapshot")}, 1},
		{"resumed from snapshot", []DomainEvent{lc("Resumed", "Snapshot")}, 1},
		{"defined from snapshot", []DomainEvent{lc("Defined", "Snapshot")}, 0},
		// What the parser does not know cannot be ruled out.
		{"unknown lifecycle type", []DomainEvent{lc("Frozen", "Booted")}, 1},
		{"unknown detail", []DomainEvent{lc("Started", "Teleported")}, 1},
		{"detail virsh calls unknown", []DomainEvent{lc("Stopped", "unknown")}, 1},
		{"unknown kind", []DomainEvent{{Domain: ua2, Kind: "time-warp"}}, 1},
		{"PM wakeup", []DomainEvent{{Domain: ua2, Kind: "pm-wakeup"}}, 1},
		{"known kinds", []DomainEvent{{Domain: ua2, Kind: "reboot"}, {Domain: ua2, Kind: "balloon-change", Detail: "1024KiB"}}, 0},
		{"none", nil, 0},
	} {
		if got := ClockRelevant(tc.ev); got != tc.want {
			t.Errorf("%s: ClockRelevant = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestParseDomainEventsRefuses(t *testing.T) {
	for name, in := range map[string]string{
		"other domain":            ev("01.000", "'lifecycle' for domain 'dravoip-lab-ua-1': Suspended Paused"),
		"domain prefix only":      ev("01.000", "'lifecycle' for domain '"+ua2+"x': Suspended Paused"),
		"no timestamp":            "event 'lifecycle' for domain '" + ua2 + "': Suspended Paused\n",
		"bad timestamp":           "2026-12-07T09:00:01Z: event 'lifecycle' for domain '" + ua2 + "': Suspended Paused\n",
		"unknown line":            "error: Disconnected from qemu:///system due to end of file\n",
		"lifecycle, no detail":    ev("01.000", "'lifecycle' for domain '"+ua2+"': Suspended"),
		"lifecycle, empty detail": ev("01.000", "'lifecycle' for domain '"+ua2+"': Suspended "),
		"text after the domain":   ev("01.000", "'reboot' for domain '"+ua2+"' now"),
		"blank line":              "\n",
		"no newline at end":       strings.TrimSuffix(ev("01.000", "'lifecycle' for domain '"+ua2+"': Suspended Paused"), "\n"),
	} {
		if l, err := ParseDomainEvents(strings.NewReader(in), ua2, MonitorURI); err == nil {
			t.Errorf("%s: parsed %+v", name, l)
		}
	}
}

func TestParseDomainEventsEveryDomain(t *testing.T) {
	in := mark("00.500") + ev("01.000", "'lifecycle' for domain 'dravoip-lab-worker-a': Stopped Destroyed") +
		endMark("02.000") + "event loop interrupted\nevents received: 3\n\n"
	l, err := ParseDomainEvents(strings.NewReader(in), "", MonitorURI)
	if err != nil || len(l.Events) != 1 || l.Events[0].Domain != "dravoip-lab-worker-a" || l.Covered() != nil {
		t.Errorf("a record of every domain: %+v, %v", l, err)
	}
}

func mark(ts string) string {
	return ev(ts, "'metadata-change' for domain '"+ua2+"': type element, uri "+MonitorURI)
}

func endMark(ts string) string {
	return ev(ts, "'metadata-change' for domain '"+ua2+"': type element, uri "+MonitorURI+"/end")
}

func trailer(n int) string {
	return "event loop interrupted\nevents received: " + strconv.Itoa(n) + "\n"
}

func TestEventLogOutcomes(t *testing.T) {
	pause := ev("05.000", "'lifecycle' for domain '"+ua2+"': Suspended Paused") +
		ev("06.000", "'lifecycle' for domain '"+ua2+"': Resumed Unpaused")
	for _, tc := range []struct {
		name     string
		in       string
		markers  int
		relevant int
		covered  string // "" when Covered passes, else part of its error
	}{
		{"quiet, one start mark", mark("01.000") + endMark("09.000") + trailer(2), 2, 0, ""},
		// virsh 11.3.0 on the lab ends its record with a blank line.
		{"quiet, blank line after the count", mark("01.000") + endMark("09.000") + trailer(2) + "\n", 2, 0, ""},
		{"quiet, two start marks", mark("01.000") + mark("01.250") + endMark("09.000") + trailer(3), 3, 0, ""},
		{"quiet, three start marks", mark("01.000") + mark("01.250") + mark("01.500") + endMark("09.000") + trailer(4), 4, 0, ""},
		{"paused and resumed", mark("01.000") + pause + endMark("09.000") + trailer(4), 2, 2, ""},
		{"two start marks, end lost", mark("01.000") + mark("01.250") + trailer(2), 2, 0, "end"},
		{"events after the end mark", mark("01.000") + endMark("08.000") + pause + trailer(4), 2, 2, "end"},
		{"end mark twice", mark("01.000") + endMark("08.000") + endMark("09.000") + trailer(3), 3, 0, "end"},
		{"end mark first", endMark("01.000") + endMark("09.000") + trailer(2), 2, 0, "before"},
		{"no closing lines", mark("01.000") + endMark("09.000"), 2, 0, "closing"},
		{"closed with nothing", trailer(0), 0, 0, "no mark"},
		{"one mark only", mark("01.000") + trailer(1), 1, 0, "end"},
		{"lost after two marks", mark("01.000") + mark("01.250") + pause + trailer(4), 2, 2, "end"},
		{"empty", "", 0, 0, "closing"},
		{"lost before the end mark", mark("01.000") + pause + trailer(3), 1, 2, "end"},
		{"events before the first mark", pause + endMark("09.000") + trailer(3), 1, 2, "before"},
		{"timed out", mark("01.000") + endMark("09.000") + "event loop timed out\nevents received: 2\n", 2, 0, "timed out"},
	} {
		l, err := ParseDomainEvents(strings.NewReader(tc.in), ua2, MonitorURI)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		err = l.Covered()
		if l.Markers != tc.markers || ClockRelevant(l.Events) != tc.relevant ||
			(tc.covered == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.covered) {
			t.Errorf("%s: %d marks, %d relevant, Covered %v; want %d, %d, %q", tc.name, l.Markers, ClockRelevant(l.Events), err, tc.markers, tc.relevant, tc.covered)
		}
	}
}

func TestEventLogTrailer(t *testing.T) {
	l, err := ParseDomainEvents(strings.NewReader(mark("01.000")+ev("02.000", "'rtc-change' for domain '"+ua2+"': 1")+endMark("09.000")+trailer(3)), ua2, MonitorURI)
	if err != nil || !l.FirstIsMarker || !l.LastIsMarker || !l.Interrupted || !l.HasTrailer || l.Received != 3 || len(l.Events) != 1 {
		t.Errorf("ParseDomainEvents = %+v, %v", l, err)
	}
	other := ev("01.000", "'metadata-change' for domain '"+ua2+"': type element, uri https://example.com/other")
	if l, err := ParseDomainEvents(strings.NewReader(other+trailer(1)), ua2, MonitorURI); err != nil || l.Markers != 0 || len(l.Events) != 1 {
		t.Errorf("metadata of another namespace: %+v, %v; want an event, not a mark", l, err)
	}
	for name, in := range map[string]string{
		"tab line after a mark": ev("01.000", "'tunable' for domain '"+ua2+"':") + mark("02.000") + "\tx: 1\n" + trailer(2),
		"count too high":        mark("01.000") + endMark("09.000") + trailer(3),
		"count too low":         mark("01.000") + endMark("09.000") + trailer(1),
		"event after the end":   mark("01.000") + trailer(1) + endMark("09.000"),
		"count with no loop":    mark("01.000") + "events received: 1\n",
		"loop line twice":       mark("01.000") + "event loop interrupted\n" + trailer(1),
		"count twice":           mark("01.000") + trailer(1) + "events received: 1\n",
		"event inside closing":  mark("01.000") + "event loop interrupted\n" + endMark("09.000") + "events received: 2\n",
		"bad count":             mark("01.000") + "event loop interrupted\nevents received: one\n",
	} {
		if l, err := ParseDomainEvents(strings.NewReader(in), ua2, MonitorURI); err == nil {
			t.Errorf("%s: parsed %+v", name, l)
		}
	}
	// Cut after the loop line: parsed, but it proves nothing.
	l, err = ParseDomainEvents(strings.NewReader(mark("01.000")+"event loop interrupted\n"), ua2, MonitorURI)
	if err != nil || l.Covered() == nil {
		t.Errorf("cut after the loop line: %+v, %v; want it parsed and not covered", l, err)
	}
}

// TestParseDomainEventsOtherKinds reads the libvirt v11.3.0 events that are
// not one line of "<kind>: <detail>": none of them is clock-relevant, and
// none may break the record.
func TestParseDomainEventsOtherKinds(t *testing.T) {
	in := ev("01.000", "'tunable' for domain '"+ua2+"':") + "\tcputune.vcpu_period: 100000\n\tcputune.vcpu_quota: -1\n" +
		ev("02.000", "'job-completed' for domain '"+ua2+"':") + "\toperation: 1\n" +
		ev("03.000", "'graphics' for domain '"+ua2+"': connect local[ipv4 10.78.0.1 5900] remote[ipv4 10.78.0.9 4000] none") + "\tx509dname=CN=a\n" +
		"2026-12-07 09:00:04.000+0000: event 'disk-change' for domain '" + ua2 + "' disk vda: /a -> /b: dropped\n" +
		ev("05.000", "'memory-failure' for domain '"+ua2+"':") + "recipient: guest\naction: ignore\n" +
		"2026-12-07 09:00:06.000+0000: event 'tray-change' for domain '" + ua2 + "' disk sda: opened\n" +
		ev("07.000", "'memory-device-size-change' for domain '"+ua2+"':") + "alias: dimm0\nsize: 1048576\n" +
		ev("08.000", "'nic-mac-change' for domain '"+ua2+"':") + "alias: net0\noldMAC: 52:54:00:4d:00:16\nnewMAC: 52:54:00:4d:00:17\n"
	l, err := ParseDomainEvents(strings.NewReader(in), ua2, MonitorURI)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, e := range l.Events {
		kinds = append(kinds, e.Kind)
	}
	if want := []string{"tunable", "job-completed", "graphics", "disk-change", "memory-failure", "tray-change", "memory-device-size-change", "nic-mac-change"}; !slices.Equal(kinds, want) || ClockRelevant(l.Events) != 0 {
		t.Errorf("kinds %q, ClockRelevant %d; want %q and 0", kinds, ClockRelevant(l.Events), want)
	}
	if d := l.Events[0].Detail; d != "\n\tcputune.vcpu_period: 100000\n\tcputune.vcpu_quota: -1" {
		t.Errorf("tunable detail %q", d)
	}
	if d := l.Events[3].Detail; d != "disk vda: /a -> /b: dropped" {
		t.Errorf("disk-change detail %q", d)
	}
	for name, bad := range map[string]string{
		"tab line first":            "\tcputune.vcpu_period: 1\n",
		"tab line after lifecycle":  ev("01.000", "'lifecycle' for domain '"+ua2+"': Suspended Paused") + "\tx: 1\n",
		"colon only on graphics":    ev("01.000", "'graphics' for domain '"+ua2+"':"),
		"size after nic-mac-change": ev("01.000", "'nic-mac-change' for domain '"+ua2+"':") + "size: 1\n",
		"recipient after tunable":   ev("01.000", "'tunable' for domain '"+ua2+"':") + "recipient: guest\n",
		"colon only on reboot":      ev("01.000", "'reboot' for domain '"+ua2+"':"),
		"colon only on lifecycle":   ev("01.000", "'lifecycle' for domain '"+ua2+"':"),
	} {
		if l, err := ParseDomainEvents(strings.NewReader(bad), ua2, MonitorURI); err == nil {
			t.Errorf("%s: parsed %+v", name, l)
		}
	}
}

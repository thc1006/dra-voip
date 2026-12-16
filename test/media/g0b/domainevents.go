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
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// MonitorURI is the metadata namespace of the marks a run sets on a lab
// domain to prove its event subscription. It is not the namespace that
// holds the domain's build.
const MonitorURI = lab.MetadataNS + "/monitor"

// eventTime is the timestamp virsh event --timestamp puts before an event.
const eventTime = "2006-01-02 15:04:05.000-0700"

// DomainEvent is one event line of virsh event. For a lifecycle event,
// Event is its type and Detail the rest, which may hold spaces; for other
// kinds Detail is what follows the domain name.
type DomainEvent struct {
	At                          time.Time
	Domain, Event, Kind, Detail string
}

// EventLog is a parsed virsh event record of one lab domain. The run's
// marks are metadata-change events: start marks in markerURI, the end mark
// in markerURI/end, as virsh prints only a mark's namespace. They are
// counted in Markers, the end marks also in EndMarks, and left out of
// Events. FirstIsMarker tells whether the first event line is a start
// mark, LastIsMarker whether the last is the end mark. virsh closes the
// record with a loop line, Interrupted when SIGINT ended it, and the
// count of event lines, Received with HasTrailer.
type EventLog struct {
	Events                      []DomainEvent
	Markers, EndMarks           int
	FirstIsMarker, LastIsMarker bool
	Interrupted                 bool
	Received                    int
	HasTrailer                  bool
}

// ParseDomainEvents parses the record virsh event --loop --timestamp wrote
// for domain under LC_ALL=C, or for every domain if domain is "". Any line
// it does not know, an event of another domain, a record cut in a line, a
// line after the closing count and a count other than the number of event
// lines are errors, never skipped.
func ParseDomainEvents(r io.Reader, domain, markerURI string) (EventLog, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return EventLog{}, err
	}
	var l EventLog
	lines := strings.Split(string(b), "\n")
	if last := lines[len(lines)-1]; last != "" {
		return EventLog{}, fmt.Errorf("event record of %s ends in a part line %q", domain, last)
	}
	n, loopEnded := 0, false
	end := markerURI + "/end"
	var prev *DomainEvent // the event the line before belongs to
	for i, line := range lines[:len(lines)-1] {
		if prev != nil && continues(prev.Kind, line) {
			prev.Detail += "\n" + line
			continue
		}
		prev = nil
		fail := func(err error) (EventLog, error) {
			return EventLog{}, fmt.Errorf("event record of %s, line %d: %w", domain, i+1, err)
		}
		count, isCount := strings.CutPrefix(line, "events received: ")
		switch {
		case l.HasTrailer && line == "":
			// virsh 11.3.0 ends its record with a blank line.
		case l.HasTrailer:
			return fail(fmt.Errorf("%q after the closing count", line))
		case line == "event loop interrupted", line == "event loop timed out":
			if loopEnded {
				return fail(errors.New("a second loop line"))
			}
			loopEnded, l.Interrupted = true, line == "event loop interrupted"
		case isCount:
			var err error
			if l.Received, err = strconv.Atoi(count); err != nil || !loopEnded {
				return fail(fmt.Errorf("bad closing count %q", line))
			}
			l.HasTrailer = true
		case loopEnded:
			return fail(fmt.Errorf("%q after the loop ended", line))
		default:
			e, err := parseEvent(line, domain)
			if err != nil {
				return fail(err)
			}
			mark := e.Kind == "metadata-change" && e.Detail == "type element, uri "+markerURI
			endMark := e.Kind == "metadata-change" && e.Detail == "type element, uri "+end
			if n == 0 {
				l.FirstIsMarker = mark
			}
			n, l.LastIsMarker = n+1, endMark
			switch {
			case endMark:
				l.Markers++
				l.EndMarks++
			case mark:
				l.Markers++
			default:
				l.Events = append(l.Events, e)
				prev = &l.Events[len(l.Events)-1]
			}
		}
	}
	if l.HasTrailer && l.Received != n {
		return EventLog{}, fmt.Errorf("event record of %s: virsh counted %d events, the record has %d", domain, l.Received, n)
	}
	return l, nil
}

// Covered fails unless the record proves the subscription over the whole
// run: closed by an interrupt, with a start mark first and the one end
// mark last. An empty record, or one that lost its end, says nothing of
// the events.
func (l EventLog) Covered() error {
	switch {
	case !l.HasTrailer:
		return errors.New("no closing lines: virsh ended early or the record was lost")
	case !l.Interrupted:
		return errors.New("the event loop timed out instead of being interrupted")
	case l.Markers == 0:
		return errors.New("no mark: the subscription is not proven")
	case !l.FirstIsMarker:
		return errors.New("events came before the first mark")
	case !l.LastIsMarker || l.EndMarks != 1:
		return errors.New("the record does not end with the one end mark")
	}
	return nil
}

// followLines are the starts of the further lines libvirt v11.3.0's virsh
// prints after the first line of these events (tools/virsh-domain-event.c
// L421 to L432, L598 to L603, L666 to L671, L757, L779, L797).
var followLines = map[string][]string{
	"tunable": {"\t"}, "job-completed": {"\t"}, "graphics": {"\t"},
	"memory-failure":            {"recipient: ", "action: "},
	"memory-device-size-change": {"alias: ", "size: "},
	"nic-mac-change":            {"alias: ", "oldMAC: ", "newMAC: "},
}

// continues reports whether line is a further line of an event of kind.
func continues(kind, line string) bool {
	return slices.ContainsFunc(followLines[kind], func(p string) bool { return strings.HasPrefix(line, p) })
}

// parseEvent reads "<time>: event '<kind>' for domain '<domain>'[: <rest>]".
func parseEvent(line, domain string) (DomainEvent, error) {
	ts, rest, ok := strings.Cut(line, ": event '")
	if !ok {
		return DomainEvent{}, fmt.Errorf("not an event line: %q", line)
	}
	at, err := time.Parse(eventTime, ts)
	if err != nil {
		return DomainEvent{}, fmt.Errorf("bad event time in %q: %w", line, err)
	}
	kind, rest, ok := strings.Cut(rest, "' for domain '")
	if !ok {
		return DomainEvent{}, fmt.Errorf("not an event line: %q", line)
	}
	name, rest, _ := strings.Cut(rest, "'")
	if domain != "" && name != domain {
		return DomainEvent{}, fmt.Errorf("an event of domain %q in the record of %s", name, domain)
	}
	e := DomainEvent{At: at, Domain: name, Kind: kind}
	switch {
	case rest == "":
	case rest == ":" && kind != "graphics" && followLines[kind] != nil:
		// The detail is on the lines that follow.
	case (kind == "disk-change" || kind == "tray-change") && strings.HasPrefix(rest, " disk "):
		e.Detail = rest[1:]
	default:
		if e.Detail, ok = strings.CutPrefix(rest, ": "); !ok {
			return DomainEvent{}, fmt.Errorf("bad event line %q", line)
		}
	}
	if kind == "lifecycle" {
		if e.Event, e.Detail, ok = strings.Cut(e.Detail, " "); !ok || e.Detail == "" {
			return DomainEvent{}, fmt.Errorf("lifecycle event without a type and detail: %q", line)
		}
	}
	return e, nil
}

// lifecycleDetails are the lifecycle types and details virsh of libvirt
// v11.3.0 prints (tools/virsh-domain-event.c L35 to L125).
var lifecycleDetails = map[string][]string{
	"Defined":     {"Added", "Updated", "Renamed", "Snapshot"},
	"Undefined":   {"Removed", "Renamed"},
	"Started":     {"Booted", "Migrated", "Restored", "Snapshot", "Event wakeup"},
	"Suspended":   {"Paused", "Migrated", "I/O Error", "Watchdog", "Restored", "Snapshot", "API error", "Post-copy", "Post-copy Error"},
	"Resumed":     {"Unpaused", "Migrated", "Snapshot", "Post-copy", "Post-copy Error"},
	"Stopped":     {"Shutdown", "Destroyed", "Crashed", "Migrated", "Saved", "Failed", "Snapshot"},
	"Shutdown":    {"Finished", "Finished after guest request", "Finished after host request"},
	"PMSuspended": {"Memory", "Disk"},
	"Crashed":     {"Panicked", "Crashloaded"},
}

// restoredDetails bring a guest back from saved memory or a snapshot, its
// clock behind and its boot ID the same.
var restoredDetails = map[string][]string{
	"Started": {"Restored", "Snapshot", "Event wakeup"},
	"Stopped": {"Saved", "Snapshot"},
}

// eventKinds are the events virsh of libvirt v11.3.0 knows
// (tools/virsh-domain-event.c L805 to L857).
var eventKinds = []string{"lifecycle", "reboot", "rtc-change", "watchdog", "io-error", "graphics",
	"io-error-reason", "control-error", "block-job", "disk-change", "tray-change", "pm-wakeup",
	"pm-suspend", "balloon-change", "pm-suspend-disk", "device-removed", "block-job-2", "tunable",
	"agent-lifecycle", "device-added", "migration-iteration", "job-completed", "device-removal-failed",
	"metadata-change", "block-threshold", "memory-failure", "memory-device-size-change", "nic-mac-change"}

// ClockRelevant counts the events after which the run's clock assumptions
// fail: a lifecycle event that suspends, resumes or PM-suspends the domain,
// one whose detail is Migrated, one that brings it back from saved memory
// or a snapshot, and the PM suspend and wakeup events. An event kind,
// lifecycle type or detail it does not know counts too, as it cannot be
// ruled out. Migration is counted from libvirt's source alone; no lab run
// has made one. rtc-change and the run's own metadata marks do not count.
func ClockRelevant(ev []DomainEvent) int {
	n := 0
	for _, e := range ev {
		details, known := lifecycleDetails[e.Event]
		switch {
		case !slices.Contains(eventKinds, e.Kind),
			e.Kind == "pm-wakeup", e.Kind == "pm-suspend", e.Kind == "pm-suspend-disk":
			n++
		case e.Kind != "lifecycle":
		case !known, !slices.Contains(details, e.Detail),
			e.Event == "Suspended", e.Event == "Resumed", e.Event == "PMSuspended",
			e.Detail == "Migrated", slices.Contains(restoredDetails[e.Event], e.Detail):
			n++
		}
	}
	return n
}
